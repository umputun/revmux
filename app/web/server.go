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
)

//go:embed templates
var templates embed.FS

//go:embed static
var static embed.FS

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
	docs      []document
	docsHash  string
	docsFor   archive.RoundState // the state the inputs were read in
	readErr   error              // the last refresh failed, what is shown is older
	reportErr error
	docsErr   error
	anchor    time.Time // see expired
	used      time.Time // the last request under the key
}

// New builds the viewer. Nothing is read until Run or the first request.
func New(cfg Config) (*Server, error) {
	s := &Server{cfg: cfg, path: "/" + rand.Text() + "/", md: newMDRenderer(),
		run: &run{roots: cfg.Roots}, state: archive.RoundPending, anchor: time.Now()}
	tmpl, err := template.New("web").Funcs(template.FuncMap{"inline": s.md.inline}).ParseFS(templates, "templates/*.html")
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
	if s.docsFor != state {
		docs, docErr := s.documents()
		if s.docsErr = docErr; docErr == nil {
			s.docs, s.docsHash, s.docsFor = docs, fingerprint(docs), state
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

func (s *Server) page(w http.ResponseWriter, _ *http.Request) {
	s.answer(w, "page.html", url.Values{})
}

func (s *Server) poll(w http.ResponseWriter, r *http.Request) {
	s.answer(w, "poll.html", r.URL.Query())
}

// answer reads what is new and renders it. Nothing in the view changes after the mutex is released.
func (s *Server) answer(w http.ResponseWriter, name string, has url.Values) {
	s.mu.Lock()
	s.refresh()
	v, err := s.view(has, time.Now())
	s.mu.Unlock()
	if err != nil {
		http.Error(w, err.Error(), http.StatusInternalServerError)
		return
	}

	var buf bytes.Buffer
	v.Swap = name == "poll.html"
	if err := s.tmpl.ExecuteTemplate(&buf, name, v); err != nil {
		http.Error(w, fmt.Sprintf("render %s: %s", name, err), http.StatusInternalServerError)
		return
	}
	w.Header().Set("Content-Type", "text/html; charset=utf-8")
	_, _ = buf.WriteTo(w) // the reader went away, and there is nobody to tell
}

// view builds the answer for a page that has what the query says: so many log entries, and the list and the
// documents with those fingerprints. The caller holds the mutex.
func (s *Server) view(has url.Values, now time.Time) (view, error) {
	v := view{Task: s.cfg.Task, Run: s.cfg.Run, State: s.state, Base: s.path, Headline: s.headline(), Status: s.status(now)}
	for _, err := range []error{s.readErr, s.docsErr, s.reportErr} {
		if err != nil {
			v.Errors = append(v.Errors, err.Error())
		}
	}
	if s.run.canceled != "" {
		v.Errors = append(v.Errors, s.run.canceled)
	}
	for _, name := range s.missing() {
		v.Errors = append(v.Errors, name+" failed, so this review is missing its findings")
	}

	build := s.list
	if s.report != nil {
		build = s.reported
	}
	ls, err := build(now)
	if err != nil {
		return view{}, err
	}
	next := url.Values{"log": {strconv.Itoa(len(s.run.entries))}, "list": {fingerprint(ls)}, "docs": {s.docsHash}}
	if has.Get("list") == next.Get("list") {
		v.Live = ls.live()
	} else {
		v.List = ls
	}
	if has.Get("docs") != next.Get("docs") {
		v.Docs = s.docs
	}
	after, _ := strconv.Atoi(has.Get("log")) // a page has none yet
	v.Entries = s.run.log(after)

	// milliseconds, since htmx reads Go's "1m0s" as one second. A page that asked less often than the idle
	// limit would not keep the viewer up.
	every := livePoll
	if s.state.Final() {
		every = min(finalPoll, s.cfg.Idle/3)
	}
	v.Poll, v.Every = s.path+"poll?"+next.Encode(), max(every.Milliseconds(), 1)
	return v, nil
}

func (s *Server) status(now time.Time) string {
	took := clock(s.run.elapsed(now))
	switch s.state {
	case archive.RoundActive:
		return "Reviewing for " + took
	case archive.RoundReported:
		return "Finished in " + took
	case archive.RoundIncomplete:
		return "Ended after " + took
	default:
		return "Waiting"
	}
}

func (s *Server) documents() ([]document, error) {
	inputs, err := s.cfg.Inputs()
	if err != nil {
		return nil, err
	}
	titles := map[string]string{"scope": "Scope", "goal": "Goal", "profile": "Profile"}
	out := make([]document, 0, len(inputs))
	for i, in := range inputs {
		doc := document{ID: "doc-" + strconv.Itoa(i), Label: cmp.Or(titles[in.Name], in.Label), Path: in.Path,
			Notice: in.Notice, Text: in.Content}
		if in.Markdown {
			html, err := s.md.document(in.Content)
			if err != nil {
				return nil, err
			}
			doc.HTML = html
		}
		if in.Content == "" && in.Notice == "" {
			doc.Notice = "the file is empty"
		}
		out = append(out, doc)
	}
	return out, nil
}
