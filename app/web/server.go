// Package web serves one review round as a page in the browser: the agents and the log while the review
// runs, the findings once it is done. It only reads, and everything it shows it gets from its Config.
package web

import (
	"bytes"
	"cmp"
	"context"
	"crypto/rand"
	"embed"
	"errors"
	"fmt"
	"html/template"
	"net"
	"net/http"
	"net/url"
	"slices"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/umputun/revmux/app/archive"
	"github.com/umputun/revmux/app/finding"
	"github.com/umputun/revmux/app/ui"
)

//go:generate moq -out mocks/round.go -pkg mocks -skip-ensure -fmt goimports . round:RoundMock

const (
	checkInterval = 10 * time.Second
	pendingLimit  = 10 * time.Minute // how long to wait for a review that never starts
	livePoll      = time.Second
	finalPoll     = time.Minute

	// style blocks are allowed for the theme agterm adds to the page, style attributes are not
	contentPolicy = "default-src 'none'; script-src 'self'; style-src 'self'; style-src-elem 'self' 'unsafe-inline'; " +
		"connect-src 'self'; base-uri 'none'; form-action 'none'; frame-ancestors 'none'"

	tabFindings = "findings"
	tabLog      = "log"
)

//go:embed templates
var templates embed.FS

//go:embed static
var static embed.FS

var errUnknown = errors.New("no such tab or agent")

// round is the review being shown. State is asked before Next, so a final state comes with every event.
type round interface {
	Next() ([]byte, error)
	State() (archive.RoundState, error)
	Report() (finding.Report, error)
}

// Config is what the viewer shows and how long it stays up.
type Config struct {
	Round  round
	Task   string
	Run    string
	Roots  ui.DisplayRoots                    // shortens the paths in the launch block
	Inputs func() ([]ui.InputDocument, error) // read again whenever the round changes state
	Idle   time.Duration                      // how long to stay up once the review ended and nobody is looking
}

// Server shows one round. Every route sits under a random key, so only someone given the address
// can read it.
type Server struct {
	cfg  Config
	path string
	tmpl *template.Template
	md   *mdRenderer

	mu        sync.Mutex
	run       *run
	state     archive.RoundState
	report    *finding.Report
	inputs    []ui.InputDocument
	inputsFor archive.RoundState // the state inputs were read in
	readErr   error              // the last refresh failed, what is shown is older
	reportErr error
	inputsErr error
	anchor    time.Time // see expired
	used      time.Time // the last request under the key
}

type view struct {
	Task, Run, Profile, Elapsed string
	State                       archive.RoundState
	Stage                       string // the latest one to start
	Severities                  []severityCount
	Errors                      []string

	Base   string
	Styles template.CSS
	Swap   bool // the parts replace those of a page already open

	Board board
	Tabs  []tab
	Tab   string // the tab shown, which the query may leave to the round's state
	Agent string

	Entries   []entry
	Groups    []findingGroup
	ReportErr string
	Degraded  []string
	Doc       document

	Poll  string
	Every int64
}

type severityCount struct {
	Name  finding.Severity
	Count int
}

type tab struct {
	ID, Label, URL string
	Count          int
	Counted        bool
	Current        bool
}

type findingGroup struct {
	Severity finding.Severity
	Items    []findingItem
}

type findingItem struct {
	finding.Finding
	ID      string
	Body    template.HTML
	Fix     template.HTML
	Reason  template.HTML
	Sources []source
}

type source struct{ Name, Class string }

type document struct {
	Path, Notice, Text string
	HTML               template.HTML
}

// New builds the viewer. Nothing is read until Run or the first request.
func New(cfg Config) (*Server, error) {
	s := &Server{cfg: cfg, path: "/" + rand.Text() + "/", md: newMDRenderer(),
		run: &run{roots: cfg.Roots}, state: archive.RoundPending, anchor: time.Now()}
	funcs := template.FuncMap{
		"inline": s.md.inline,
		"stamp":  func(t time.Time) string { return t.Format(time.TimeOnly) },
	}
	tmpl, err := template.New("web").Funcs(funcs).ParseFS(templates, "templates/*.html")
	if err != nil {
		return nil, fmt.Errorf("parse templates: %w", err)
	}
	s.tmpl = tmpl
	return s, nil
}

// Path is where the page is served, key included.
func (s *Server) Path() string { return s.path }

// Run serves on ln until ctx is canceled or nobody needs the page any more, and both return nil.
func (s *Server) Run(ctx context.Context, ln net.Listener) error {
	srv := &http.Server{Handler: s.routes(), ReadHeaderTimeout: 5 * time.Second}
	ctx, cancel := context.WithCancel(ctx)
	defer cancel()
	served := make(chan error, 1)
	go func() {
		served <- srv.Serve(ln)
		cancel()
	}()

	s.watch(ctx)
	closeErr := srv.Close()
	if err := <-served; !errors.Is(err, http.ErrServerClosed) {
		return fmt.Errorf("serve: %w", err)
	}
	if closeErr != nil {
		return fmt.Errorf("close server: %w", closeErr)
	}
	return nil
}

// watch keeps the round current with no page open, and returns once the viewer has outlived its use.
func (s *Server) watch(ctx context.Context) {
	tick := time.NewTicker(checkInterval)
	defer tick.Stop()
	for {
		select {
		case <-ctx.Done():
			return
		case <-tick.C:
			s.mu.Lock()
			s.refresh()
			done := s.expired(time.Now())
			s.mu.Unlock()
			if done {
				return
			}
		}
	}
}

// expired counts from the last request or from the anchor, whichever is later. The anchor is the
// viewer's start while the round is pending, the last good read while it is active, and the moment the
// round was first seen final after that.
func (s *Server) expired(now time.Time) bool {
	limit := s.cfg.Idle
	if s.state == archive.RoundPending {
		limit = pendingLimit
	}
	since := s.anchor
	if s.used.After(since) {
		since = s.used
	}
	return now.Sub(since) >= limit
}

// refresh reads what the round has added. A failed read keeps what was known and is shown on the page.
// The caller holds the mutex.
func (s *Server) refresh() {
	state, err := s.cfg.Round.State()
	if err == nil {
		var lines []byte
		if lines, err = s.cfg.Round.Next(); err == nil {
			s.run.feed(lines)
		}
	}
	s.readErr = err
	if err != nil {
		return
	}

	if state == archive.RoundActive || state != s.state {
		s.anchor = time.Now()
	}
	s.state, s.run.over = state, state.Final()
	if state == archive.RoundReported && s.report == nil {
		rep, repErr := s.cfg.Round.Report()
		if s.reportErr = repErr; repErr == nil {
			s.report = &rep
		}
	}
	if s.inputsFor != state {
		docs, docErr := s.cfg.Inputs()
		if s.inputsErr = docErr; docErr == nil {
			s.inputs, s.inputsFor = docs, state
		}
	}
}

func (s *Server) routes() http.Handler {
	mux := http.NewServeMux()
	mux.HandleFunc("GET "+s.path+"{$}", s.page)
	mux.HandleFunc("GET "+s.path+"poll", s.poll)
	mux.Handle("GET "+s.path+"static/", http.StripPrefix(s.path, http.FileServerFS(static)))
	return s.secure(mux)
}

// secure sets the headers every answer carries, and counts a request under the key as use.
func (s *Server) secure(next http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Security-Policy", contentPolicy)
		w.Header().Set("Referrer-Policy", "no-referrer")
		w.Header().Set("X-Content-Type-Options", "nosniff")
		w.Header().Set("Cache-Control", "no-store")
		if strings.HasPrefix(r.URL.Path, s.path) {
			s.mu.Lock()
			s.used = time.Now()
			s.mu.Unlock()
		}
		next.ServeHTTP(w, r)
	})
}

func (s *Server) page(w http.ResponseWriter, r *http.Request) {
	v, err := s.current(r, s.pageView)
	if err != nil {
		s.fail(w, err)
		return
	}
	s.render(w, "page.html", v)
}

// poll answers an open page with what changed since it was drawn, or tells it to load again when the
// round moved past what a swap can show.
func (s *Server) poll(w http.ResponseWriter, r *http.Request) {
	v, err := s.current(r, s.view)
	if err != nil {
		s.fail(w, err)
		return
	}

	drawn := archive.RoundState(r.URL.Query().Get("state"))
	started := drawn == archive.RoundPending && v.State != archive.RoundPending
	ended := v.State.Final() && !drawn.Final() && r.URL.Query().Get("tab") == ""
	if started || ended {
		w.Header().Set("HX-Refresh", "true")
		return
	}
	if drawn == v.State {
		v.Tabs = nil
	}
	v.Swap = true
	s.render(w, "poll.html", v)
}

func (s *Server) fail(w http.ResponseWriter, err error) {
	if errors.Is(err, errUnknown) {
		http.Error(w, err.Error(), http.StatusNotFound)
		return
	}
	http.Error(w, err.Error(), http.StatusInternalServerError)
}

func (s *Server) render(w http.ResponseWriter, name string, v view) {
	var buf bytes.Buffer
	if err := s.tmpl.ExecuteTemplate(&buf, name, v); err != nil {
		s.fail(w, fmt.Errorf("render %s: %w", name, err))
		return
	}
	w.Header().Set("Content-Type", "text/html; charset=utf-8")
	_, _ = buf.WriteTo(w) // the reader went away, and there is nobody to tell
}

// current reads what is new and builds the answer from it. Nothing in the result changes after the
// mutex is released.
func (s *Server) current(r *http.Request, build func(*http.Request) (view, error)) (view, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.refresh()
	return build(r)
}

// pageView adds the report or the input the tab shows, which a poll never swaps. The caller holds the
// mutex.
func (s *Server) pageView(r *http.Request) (view, error) {
	v, err := s.view(r)
	if err != nil {
		return view{}, err
	}
	switch v.Tab {
	case tabLog:
	case tabFindings:
		err = s.findings(&v)
	default:
		err = s.document(&v)
	}
	return v, err
}

// view builds what a page and a poll share. The caller holds the mutex.
func (s *Server) view(r *http.Request) (view, error) {
	q := r.URL.Query()
	picked, agentName := q.Get("tab"), q.Get("agent")
	after, _ := strconv.Atoi(q.Get("after")) // a page sends none, which is every entry
	if agentName != "" && s.run.find(agentName) == nil {
		return view{}, errUnknown
	}
	tabName := picked
	if tabName == "" {
		tabName = tabLog
		if s.state == archive.RoundReported {
			tabName = tabFindings
		}
	}

	now := time.Now()
	v := view{Task: s.cfg.Task, Run: s.cfg.Run, State: s.state, Base: s.path,
		Elapsed: clock(s.run.elapsed(now)), Styles: s.run.styles(), Board: s.run.board(now),
		Tabs: s.tabs(tabName, agentName), Tab: tabName, Agent: agentName, Severities: s.severities()}
	if !slices.ContainsFunc(v.Tabs, func(t tab) bool { return t.Current }) {
		return view{}, errUnknown
	}
	if s.run.launch != nil {
		v.Profile = s.run.launch.Profile.Name
	}
	if n := len(s.run.stages); n > 0 {
		v.Stage = s.run.stages[n-1].name
	}
	if s.reportErr != nil {
		v.ReportErr = s.reportErr.Error()
	}
	for _, err := range []error{s.readErr, s.inputsErr} {
		if err != nil {
			v.Errors = append(v.Errors, err.Error())
		}
	}
	for i := range v.Board.Rows {
		row := &v.Board.Rows[i]
		row.URL = s.address(url.Values{"tab": {tabLog}, "agent": {row.Name}})
		row.Current = row.Name == agentName
	}

	if tabName == tabLog {
		v.Entries = s.run.log(agentName, max(after, 0))
	}
	s.next(&v, picked)
	return v, nil
}

// tabs lists the findings once there are any to show, the log, and one tab per input. An id stays with
// its tab across swaps, which is how htmx gives the keyboard focus back.
func (s *Server) tabs(current, agent string) []tab {
	out := make([]tab, 0, 2+len(s.inputs))
	if s.state == archive.RoundReported {
		t := tab{ID: "tab-findings", Label: "Findings", URL: s.address(url.Values{"tab": {tabFindings}}), Current: current == tabFindings}
		if s.report != nil {
			t.Counted, t.Count = true, len(s.report.Findings)
		}
		out = append(out, t)
	}
	everyone := s.address(url.Values{"tab": {tabLog}})
	if current == tabLog && agent != "" {
		out = append(out,
			tab{ID: "tab-log", Label: "Log: " + agent, URL: s.address(url.Values{"tab": {tabLog}, "agent": {agent}}), Current: true},
			tab{ID: "tab-all", Label: "All agents", URL: everyone})
	} else {
		out = append(out, tab{ID: "tab-log", Label: "Log", URL: everyone, Current: current == tabLog})
	}
	titles := map[string]string{"scope": "Scope", "goal": "Goal", "profile": "Profile"}
	for i, doc := range s.inputs {
		out = append(out, tab{ID: "tab-" + strconv.Itoa(i), Label: cmp.Or(titles[doc.Name], doc.Label),
			URL: s.address(url.Values{"tab": {doc.Name}}), Current: current == doc.Name})
	}
	return out
}

// findings fills in the report, worst severity first, in the order the report has within one. The other
// lists of the report are left out, as in the TUI.
func (s *Server) findings(v *view) error {
	if s.report == nil {
		return nil
	}
	v.Degraded = s.report.Sources.DegradedNames()
	for _, sev := range s.severities() {
		group := findingGroup{Severity: sev.Name}
		for i, f := range s.report.Findings {
			if f.Severity != sev.Name {
				continue
			}
			item := findingItem{Finding: f, ID: "f-" + strconv.Itoa(i)}
			for _, part := range []struct {
				src string
				dst *template.HTML
			}{{f.Body, &item.Body}, {f.Fix, &item.Fix}, {f.Reason, &item.Reason}} {
				doc, err := s.md.document(part.src)
				if err != nil {
					return err
				}
				*part.dst = doc
			}
			for _, name := range f.Sources {
				src := source{Name: name}
				if a := s.run.find(name); a != nil {
					src.Class = a.class
				}
				item.Sources = append(item.Sources, src)
			}
			group.Items = append(group.Items, item)
		}
		v.Groups = append(v.Groups, group)
	}
	return nil
}

// severities counts the report's findings, or those raised so far while there is none, worst first. A
// severity the model made up comes last under its own name.
func (s *Server) severities() []severityCount {
	out := []severityCount{{Name: finding.Critical}, {Name: finding.Major}, {Name: finding.Minor}}
	found := s.run.found
	if s.report != nil {
		found = s.report.Findings
	}
	for _, f := range found {
		i := slices.IndexFunc(out, func(c severityCount) bool { return c.Name == f.Severity })
		if i < 0 {
			i = len(out)
			out = append(out, severityCount{Name: f.Severity})
		}
		out[i].Count++
	}
	return slices.DeleteFunc(out, func(c severityCount) bool { return c.Count == 0 })
}

func (s *Server) document(v *view) error {
	i := slices.IndexFunc(s.inputs, func(d ui.InputDocument) bool { return d.Name == v.Tab })
	doc := s.inputs[i]
	v.Doc = document{Path: doc.Path, Notice: doc.Notice, Text: doc.Content}
	if doc.Markdown {
		html, err := s.md.document(doc.Content)
		if err != nil {
			return err
		}
		v.Doc.HTML = html
	}
	if doc.Content == "" && doc.Notice == "" {
		v.Doc.Notice = "the file is empty"
	}
	return nil
}

// next sets the address the page asks next and how often, in milliseconds: htmx reads Go's "1m0s" as
// one second. A page that asked less often than the idle limit would not keep the viewer up.
func (s *Server) next(v *view, picked string) {
	q := url.Values{"state": {string(s.state)}, "after": {strconv.Itoa(len(s.run.entries))}}
	if picked != "" {
		q.Set("tab", picked)
	}
	if v.Agent != "" {
		q.Set("agent", v.Agent)
	}
	v.Poll = s.path + "poll?" + q.Encode()
	every := livePoll
	if s.state.Final() {
		every = min(finalPoll, s.cfg.Idle/3)
	}
	v.Every = max(every.Milliseconds(), 1)
}

func (s *Server) address(q url.Values) string { return s.path + "?" + q.Encode() }
