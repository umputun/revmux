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
	"path"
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
	tabAgents   = "agents"
	tabRaised   = "raised" // what the agents raised so far, which the findings replace
	tabLog      = "log"
)

//go:embed templates
var templates embed.FS

//go:embed static
var static embed.FS

var errUnknown = errors.New("no such tab or stage")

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
	Severities                  []severityCount
	Errors                      []string

	Base   string
	Styles template.CSS
	Swap   bool // the parts replace those of a page already open

	Steps []step
	Tabs  []tab
	Tab   string // the tab shown, which the query may leave to the round's state

	Lanes     []lane
	Drawn     int // how many of the lanes the page has
	Raised    []raisedItem
	Ahead     string // what is still to happen to the raised findings
	Entries   []entry
	Items     []findingItem
	ReportErr string
	Degraded  []string
	Doc       document

	Poll  string
	Every int64
}

type raisedItem struct {
	finding.Finding
	Sources []source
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

type findingItem struct {
	finding.Finding
	ID      string
	Place   string // the location without its directory
	Body    template.HTML
	Fix     template.HTML
	Reason  template.HTML
	Sources []source
	Votes   []source // every roster agent, in the roster's order
}

type source struct {
	Name, Class string
	Raised      bool
}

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
	s.state, s.run.over, s.run.broken = state, state.Final(), state == archive.RoundIncomplete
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

	q := r.URL.Query()
	was, picked := archive.RoundState(q.Get("state")), q.Get("tab")
	started := was == archive.RoundPending && v.State != archive.RoundPending
	ended := v.State.Final() && !was.Final() && (picked == "" || picked == tabRaised)
	// columns the reader did not pick follow the review from stage to stage
	moved := v.Tab == tabAgents && q.Get("stage") == "" && q.Get("drawn") != v.stage()
	if started || ended || moved {
		w.Header().Set("HX-Refresh", "true")
		return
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
	case tabAgents, tabRaised, tabLog:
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
	now := time.Now()
	v := view{Task: s.cfg.Task, Run: s.cfg.Run, State: s.state, Base: s.path, Tab: s.tab(q.Get("tab")),
		Elapsed: clock(s.run.elapsed(now)), Styles: s.run.styles(), Severities: s.severities()}
	if s.run.launch != nil {
		v.Profile = s.run.launch.Profile.Name
	}
	v.Tabs = s.tabs(v.Tab)
	if !slices.ContainsFunc(v.Tabs, func(t tab) bool { return t.Current }) {
		return view{}, errUnknown
	}
	if err := s.steps(&v, q.Get("stage"), now); err != nil {
		return view{}, err
	}
	if s.reportErr != nil {
		v.ReportErr = s.reportErr.Error()
	}
	for _, err := range []error{s.readErr, s.inputsErr} {
		if err != nil {
			v.Errors = append(v.Errors, err.Error())
		}
	}
	if s.run.canceled != "" {
		v.Errors = append(v.Errors, s.run.canceled)
	}

	// a page sends no counts, which is everything
	after, _ := strconv.Atoi(q.Get("after"))
	after = max(after, 0)
	switch v.Tab {
	case tabAgents:
		v.Drawn, _ = strconv.Atoi(q.Get("lanes"))
		stage := slices.IndexFunc(v.Steps, func(sp step) bool { return sp.Current })
		v.Lanes = s.run.lanes(max(stage, 0), drawn{lanes: v.Drawn, notes: after}, now)
	case tabRaised:
		s.raised(&v)
	case tabLog:
		v.Entries = s.run.log(after)
	}
	s.next(&v, q)
	return v, nil
}

// tab resolves what the query asks for. The findings take the place of the ones raised so far, so an
// address that names those keeps working once the report is in.
func (s *Server) tab(picked string) string {
	reported := s.state == archive.RoundReported
	switch {
	case reported && (picked == "" || picked == tabRaised):
		return tabFindings
	case picked == "":
		return tabAgents
	}
	return picked
}

// steps fills in the header's stages and marks the one whose columns are shown: the one asked for, else the
// newest.
func (s *Server) steps(v *view, picked string, now time.Time) error {
	v.Steps = s.run.steps(now)
	started := len(s.run.stages)
	if s.report != nil && started > 0 {
		v.Steps[started-1].Figure = strconv.Itoa(len(s.report.Findings)) + " reported"
	}
	shown := started - 1
	if picked != "" {
		if shown = slices.IndexFunc(s.run.stages, func(st stage) bool { return st.name == picked }); shown < 0 {
			return errUnknown
		}
	}
	for i := range v.Steps[:started] {
		v.Steps[i].URL = s.address(url.Values{"tab": {tabAgents}, "stage": {v.Steps[i].Name}})
		v.Steps[i].Current = v.Tab == tabAgents && i == shown
	}
	return nil
}

// stage names the stage whose columns are shown.
func (v *view) stage() string {
	for _, sp := range v.Steps {
		if sp.Current {
			return sp.Name
		}
	}
	return ""
}

// raised lists what is known before the report, worst first. It promises only the stages this review has.
func (s *Server) raised(v *view) {
	merged := slices.ContainsFunc(s.run.agents, func(a *agent) bool { return !a.rostered && a.found != nil })
	ahead := func(stage string) bool {
		return slices.ContainsFunc(v.Steps, func(sp step) bool {
			return sp.Name == stage && (sp.State == stepWaiting || sp.State == stepRunning)
		})
	}
	merge, check := ahead(stageSynthesis) && !merged, ahead(stageVerify)
	switch {
	case s.state.Final():
		v.Ahead = "The review ended before these made it into a report."
	case merge && check:
		v.Ahead = "Duplicates are merged and each one is checked before it becomes a finding."
	case merge:
		v.Ahead = "Duplicates are merged before the report."
	case check:
		v.Ahead = "Each one is checked before it becomes a finding."
	}
	switch {
	case len(s.run.found) == 0 && merged:
		v.Ahead = "Nothing is left after merging."
	case len(s.run.found) == 0 && s.state.Final():
		v.Ahead = "Nothing was raised."
	case len(s.run.found) == 0:
		v.Ahead = "Nothing raised yet. An agent hands over what it found when it is done."
	case merged:
		v.Ahead = strings.TrimSpace("Duplicates are merged. " + v.Ahead)
	default:
		v.Ahead = strings.TrimSpace("These come straight from the agents. " + v.Ahead)
	}
	for _, sev := range v.Severities {
		for _, f := range s.run.found {
			if f.Severity != sev.Name {
				continue
			}
			from := f.Sources // a merge names the finders its findings came from
			if f.agent.rostered {
				from = []string{f.agent.name}
			}
			v.Raised = append(v.Raised, raisedItem{Finding: f.Finding, Sources: s.sources(from)})
		}
	}
}

// tabs lists what the round has to show. An id stays with its tab across swaps, which is how htmx gives the
// keyboard focus back.
func (s *Server) tabs(current string) []tab {
	out := make([]tab, 0, 3+len(s.inputs))
	add := func(name, label string, count int) {
		out = append(out, tab{ID: "tab-" + name, Label: label, URL: s.address(url.Values{"tab": {name}}),
			Count: count, Counted: count >= 0, Current: current == name})
	}
	switch {
	case s.report != nil:
		add(tabFindings, "Findings", len(s.report.Findings))
	case s.state == archive.RoundReported:
		add(tabFindings, "Findings", -1)
	}
	add(tabAgents, "Agents", -1)
	if s.state == archive.RoundReported && len(s.run.stages) > 0 {
		// the finders are who a reader of the findings asks about
		out[len(out)-1].URL = s.address(url.Values{"tab": {tabAgents}, "stage": {s.run.stages[0].name}})
	}
	if s.state != archive.RoundReported && s.state != archive.RoundPending {
		add(tabRaised, "Raised so far", len(s.run.found))
	}
	add(tabLog, "Log", -1)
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
		for i, f := range s.report.Findings {
			if f.Severity != sev.Name {
				continue
			}
			item := findingItem{Finding: f, ID: "f-" + strconv.Itoa(i), Place: path.Base(f.Location())}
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
			item.Sources = s.sources(f.Sources)
			for _, a := range s.run.agents {
				if a.rostered {
					item.Votes = append(item.Votes, source{Name: a.name, Class: a.class, Raised: slices.Contains(f.Sources, a.name)})
				}
			}
			v.Items = append(v.Items, item)
		}
	}
	return nil
}

func (s *Server) sources(names []string) []source {
	out := make([]source, 0, len(names))
	for _, name := range names {
		src := source{Name: name}
		if a := s.run.find(name, true); a != nil {
			src.Class = a.class
		}
		out = append(out, src)
	}
	return out
}

// severities counts the report's findings, or those raised so far while there is none, worst first. A
// severity the model made up comes last under its own name.
func (s *Server) severities() []severityCount {
	out := []severityCount{{Name: finding.Critical}, {Name: finding.Major}, {Name: finding.Minor}}
	count := func(sev finding.Severity) {
		i := slices.IndexFunc(out, func(c severityCount) bool { return c.Name == sev })
		if i < 0 {
			i = len(out)
			out = append(out, severityCount{Name: sev})
		}
		out[i].Count++
	}
	if s.report != nil {
		for _, f := range s.report.Findings {
			count(f.Severity)
		}
	} else {
		for _, f := range s.run.found {
			count(f.Severity)
		}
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
func (s *Server) next(v *view, asked url.Values) {
	q := url.Values{"state": {string(s.state)}}
	for _, name := range []string{"tab", "stage"} {
		if asked.Get(name) != "" {
			q.Set(name, asked.Get(name))
		}
	}
	switch v.Tab {
	case tabAgents:
		q.Set("after", strconv.Itoa(len(s.run.past)))
		q.Set("lanes", strconv.Itoa(len(v.Lanes)))
		q.Set("drawn", v.stage())
	case tabLog:
		q.Set("after", strconv.Itoa(len(s.run.entries)))
	}
	v.Poll = s.path + "poll?" + q.Encode()
	every := livePoll
	if s.state.Final() {
		every = min(finalPoll, s.cfg.Idle/3)
	}
	v.Every = max(every.Milliseconds(), 1)
}

func (s *Server) address(q url.Values) string { return s.path + "?" + q.Encode() }
