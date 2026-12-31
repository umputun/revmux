package web

import (
	"context"
	"errors"
	"html"
	"net"
	"net/http"
	"net/http/httptest"
	"net/url"
	"regexp"
	"strings"
	"sync"
	"testing"
	"testing/synctest"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/umputun/revmux/app/archive"
	"github.com/umputun/revmux/app/finding"
	"github.com/umputun/revmux/app/pipeline"
	"github.com/umputun/revmux/app/ui"
	"github.com/umputun/revmux/app/web/mocks"
)

func TestServer_protection(t *testing.T) {
	s, _ := serverOver(t, &roundScript{state: archive.RoundActive})

	t.Run("a wrong key is not found and does not count as use", func(t *testing.T) {
		for _, path := range []string{"/", "/wrong/", "/wrong/poll", "/wrong/static/app.css", strings.TrimSuffix(s.Path(), "/") + "x/"} {
			assert.Equal(t, http.StatusNotFound, get(s, path).Code, path)
		}
		assert.Zero(t, s.used)
	})

	t.Run("only reads are served", func(t *testing.T) {
		for _, method := range []string{http.MethodPost, http.MethodPut, http.MethodDelete} {
			rec := httptest.NewRecorder()
			s.routes().ServeHTTP(rec, httptest.NewRequest(method, s.Path(), http.NoBody))
			assert.Equal(t, http.StatusMethodNotAllowed, rec.Code, method)
		}
	})

	t.Run("every answer carries the headers", func(t *testing.T) {
		for _, path := range []string{s.Path(), s.Path() + "poll", s.Path() + "static/app.js", "/wrong/"} {
			h := get(s, path).Header()
			assert.Equal(t, "default-src 'none'; script-src 'self'; style-src 'self'; style-src-elem 'self' 'unsafe-inline'; "+
				"connect-src 'self'; base-uri 'none'; form-action 'none'; frame-ancestors 'none'", h.Get("Content-Security-Policy"), path)
			assert.Equal(t, "no-referrer", h.Get("Referrer-Policy"), path)
			assert.Equal(t, "nosniff", h.Get("X-Content-Type-Options"), path)
			assert.Equal(t, "no-store", h.Get("Cache-Control"), path)
		}
	})

	t.Run("the files a page asks for are there", func(t *testing.T) {
		body := get(s, s.Path()).Body.String()
		refs := regexp.MustCompile(`(?:src|href)="([^"]+/static/[^"]+)"`).FindAllStringSubmatch(body, -1)
		require.Len(t, refs, 3)
		for _, ref := range refs {
			assert.Equal(t, http.StatusOK, get(s, ref[1]).Code, ref[1])
		}
	})

	t.Run("two viewers do not share a key", func(t *testing.T) {
		other, _ := serverOver(t, &roundScript{})
		assert.NotEqual(t, s.Path(), other.Path())
		assert.GreaterOrEqual(t, len(s.Path()), 28)
	})
}

func TestServer_escapesEverythingShown(t *testing.T) {
	const bad = `<script>alert("x")</script>`
	rd := &roundScript{state: archive.RoundReported,
		report: finding.Report{Findings: []finding.Finding{{Title: bad, Body: bad, Fix: bad, Reason: bad, File: bad,
			Severity: finding.Severity(bad), Sources: []string{bad}, Verdict: finding.Verdict(bad)}},
			Sources: finding.SourceStatus{DegradedSources: []string{bad}}},
	}
	rd.add(t, pipeline.Event{Kind: pipeline.EventResolved, At: start, Launch: &pipeline.Launch{Task: bad, Run: bad,
		Profile: pipeline.LaunchPrompt{Name: bad}, Agents: []pipeline.LaunchAgent{{Name: bad, Runner: bad, Color: "#fff}</style>" + bad}}}},
		pipeline.Event{Kind: pipeline.EventStage, Stage: bad, At: start},
		pipeline.Event{Kind: pipeline.EventAgentActivity, Agent: bad, Text: bad, At: start})
	s, cfg := serverOver(t, rd)
	cfg.docs = []ui.InputDocument{
		{Name: "scope", Label: bad, Path: bad, Content: bad, Notice: bad, Markdown: true},
		{Name: "input/context/a", Label: bad, Path: bad, Content: bad, Notice: bad},
	}
	s.cfg.Task, s.cfg.Run = bad, bad

	for _, q := range []string{"", "poll", "poll?log=0&list=" + url.QueryEscape(bad) + "&docs=" + url.QueryEscape(bad)} {
		rec := get(s, s.Path()+q)
		require.Equal(t, http.StatusOK, rec.Code, q)
		assert.NotContains(t, rec.Body.String(), "<script>", q)
		assert.NotContains(t, rec.Body.String(), "<style", q)
		assert.Contains(t, rec.Body.String(), "&lt;script&gt;", q)
	}
}

func TestServer_escapesWhatTheAgentsDo(t *testing.T) {
	const bad = `<script>alert("x")</script>`
	rd := &roundScript{state: archive.RoundActive}
	f := finding.Finding{ID: "a", Title: "title " + bad, Body: "body " + bad, File: "file " + bad, Severity: finding.Major}
	rd.add(t, launch(pipeline.LaunchAgent{Name: "bugs"}, pipeline.LaunchAgent{Name: "docs"}), entered(0, "find"),
		happened(1, pipeline.EventAgentActivity, "docs", "said "+bad), happened(2, pipeline.EventAgentProgress, "docs", "Bash call "+bad),
		happened(3, pipeline.EventFindings, "bugs", "", f), entered(4, "verify"),
		happened(5, pipeline.EventAgentStarted, "verify a", "scope "+bad, f))
	s, _ := serverOver(t, rd)
	for _, q := range []string{"", "poll"} {
		body := get(s, s.Path()+q).Body.String()
		assert.NotContains(t, body, "<script>", q)
		for _, text := range []string{"said ", "call ", "title ", "body ", "file ", "scope "} {
			assert.Contains(t, body, text+"&lt;script&gt;", q)
		}
	}
}

func TestServer_profileColor(t *testing.T) {
	rd := &roundScript{state: archive.RoundActive}
	rd.add(t, launch(pipeline.LaunchAgent{Name: "bugs", Color: "#ff8800"}))
	s, _ := serverOver(t, rd)
	assert.Contains(t, get(s, s.Path()).Body.String(), "<style>.c-ff8800{color:#ff8800}</style>")
}

func TestServer_lastEventComesWithTheFinalState(t *testing.T) {
	rd := &roundScript{state: archive.RoundActive}
	rd.add(t, launch(pipeline.LaunchAgent{Name: "bugs"}))
	round := rd.mock()
	finished := false
	round.StateFunc = func() (archive.RoundState, error) {
		if !finished {
			finished = true
			rd.add(t, pipeline.Event{Kind: pipeline.EventAgentActivity, Agent: "bugs", Text: "the last line", At: start})
		}
		return archive.RoundReported, nil
	}
	s, _ := serverOver(t, rd)
	s.cfg.Round = round
	assert.Contains(t, get(s, s.Path()).Body.String(), "the last line")
}

func TestServer_page(t *testing.T) {
	doc := ui.InputDocument{Name: "scope", Label: "scope", Path: "input/scope.md", Content: "# what changed", Markdown: true}

	t.Run("waiting", func(t *testing.T) {
		s, cfg := serverOver(t, &roundScript{state: archive.RoundPending})
		cfg.docs = []ui.InputDocument{doc}
		body := get(s, s.Path()).Body.String()
		assert.Contains(t, body, `<p class="state pending">Waiting</p>`)
		assert.Contains(t, body, "No review has started in this round yet")
		assert.NotContains(t, body, "<h2>No findings")
		assert.Contains(t, body, "<h1>what changed</h1>")
	})

	t.Run("reviewing", func(t *testing.T) {
		rd := &roundScript{state: archive.RoundActive}
		rd.add(t, launch(pipeline.LaunchAgent{Name: "bugs+impl", Color: "6"}), entered(0, "find"),
			happened(1, pipeline.EventAgentActivity, "bugs+impl", "reading `a.go`"),
			happened(2, pipeline.EventAgentProgress, "bugs+impl", "Bash cd /repo; rg -g **/foo/** `pwd`"),
			happened(3, pipeline.EventFindings, "bugs+impl", "", finding.Finding{ID: "bugs+impl-1", Title: "small", Severity: finding.Minor},
				finding.Finding{ID: "bugs+impl-2", Title: "bad", Body: "first line\nsecond line", Severity: finding.Major, File: "a.go", Line: 7,
					Sources: []string{"bugs+impl"}}))
		s, _ := serverOver(t, rd)
		body := get(s, s.Path()).Body.String()
		assert.Contains(t, body, "Reviewing for ")
		assert.Contains(t, body, "Step 1 of 1, looking for problems.")
		assert.Contains(t, body, `<b><i class="dot c-6"></i>bugs&#43;impl</b><div><p>reading <code>a.go</code></p><code title="rg -g **/foo/** `+"`pwd`"+`">rg -g **/foo/** `+"`pwd`"+`</code>`)
		assert.Contains(t, body, `<code title="Bash cd /repo; rg -g **/foo/** `+"`pwd`"+`">rg -g **/foo/** `+"`pwd`"+`</code>`, "the log keeps the whole command")
		assert.Less(t, strings.Index(body, "<h3>bad</h3>"), strings.Index(body, "<h3>small</h3>"))
		assert.Contains(t, body, `<p class="preview">first line</p>`)
		assert.Equal(t, 1, strings.Count(body, "data-copy="), "a finding without a file has no path to copy")
		assert.Contains(t, body, `<details id="f-bugs&#43;impl-2" class="item">`)
		assert.Contains(t, body, `<code>a.go:7</code> <span><i class="dot c-6"></i>bugs&#43;impl</span>`)
	})

	t.Run("merged findings keep who raised them", func(t *testing.T) {
		rd := &roundScript{state: archive.RoundActive}
		rd.add(t, launch(pipeline.LaunchAgent{Name: "bugs", Color: "6"}, pipeline.LaunchAgent{Name: "docs", Color: "5"}),
			entered(0, "find"), entered(1, "synthesis"), happened(2, pipeline.EventFindings, "synthesis", "",
				finding.Finding{Title: "one", Severity: finding.Major, Sources: []string{"bugs", "docs"}}))
		s, _ := serverOver(t, rd)
		assert.Contains(t, get(s, s.Path()).Body.String(), `<span><i class="dot c-6"></i>bugs</span> <span><i class="dot c-5"></i>docs</span>`)
	})

	t.Run("a failed agent and a cancel stay in the header", func(t *testing.T) {
		rd := &roundScript{state: archive.RoundIncomplete}
		rd.add(t, entered(0, "find"), happened(1, pipeline.EventAgentDegraded, "bugs", "stalled"),
			pipeline.Event{Kind: pipeline.EventRunCanceled, Stage: "find", Text: "interrupt", At: start})
		s, _ := serverOver(t, rd)
		body := get(s, s.Path()).Body.String()
		assert.Contains(t, body, "Ended after ")
		assert.Contains(t, body, "This review ended without a report.")
		assert.Contains(t, body, `<p class="error">bugs failed, so this review is missing its findings</p>`)
		assert.Contains(t, body, `<p class="error">canceled during find: interrupt</p>`)
	})

	t.Run("finished", func(t *testing.T) {
		rd := &roundScript{state: archive.RoundReported, report: finding.Report{
			Findings: []finding.Finding{{Title: "bad", Severity: finding.Critical, Verdict: finding.Confirmed, Fix: "close it", Reason: "traced it", File: "a.go"}},
			Rejected: []finding.Finding{{Title: "not so", Reason: "guarded"}},
			Sources:  finding.SourceStatus{DegradedSources: []string{"impl"}},
		}}
		rd.add(t, launch(pipeline.LaunchAgent{Name: "bugs"}), entered(0, "find"))
		s, _ := serverOver(t, rd)
		body := get(s, s.Path()).Body.String()
		assert.Contains(t, body, `<p class="state reported">Finished in 0:00</p>`)
		assert.Contains(t, body, "1 finding, 1 critical. 1 more set aside.")
		assert.Contains(t, body, "impl failed, so this review is missing its findings")
		assert.Contains(t, body, `<em class="result holds">Confirmed</em>`)
		assert.Contains(t, body, `<h4>Suggested fix</h4><div class="prose"><p>close it</p>`)
		assert.Contains(t, body, `<h4>What the check found</h4><div class="prose"><p>traced it</p>`)
		assert.Contains(t, body, `data-copy="a.go"`)
		assert.Contains(t, body, "<h2>1 set aside ")
		assert.NotContains(t, body, "<details open")
	})

	t.Run("finished with nothing found", func(t *testing.T) {
		s, _ := serverOver(t, &roundScript{state: archive.RoundReported})
		body := get(s, s.Path()).Body.String()
		assert.Contains(t, body, `<p class="headline">No findings.</p>`)
		assert.NotContains(t, body, "set aside")
	})

	t.Run("inputs", func(t *testing.T) {
		s, cfg := serverOver(t, &roundScript{state: archive.RoundActive})
		cfg.docs = []ui.InputDocument{doc,
			{Name: "goal", Label: "goal", Path: "input/goal.md", Markdown: true},
			{Name: "input/context/goal", Label: "goal", Path: "input/context/goal", Content: "plain *text*"},
			{Name: "input/context/x", Label: "x", Path: "input/context/x", Notice: "cannot read: gone"}}
		body := get(s, s.Path()).Body.String()
		assert.Contains(t, body, `<button type="button" popovertarget="doc-scope">Scope</button> <button type="button" popovertarget="doc-goal">Goal</button>`)
		assert.Contains(t, body, `<article id="doc-input/context/goal" popover class="document">`)
		assert.Contains(t, body, "the file is empty")
		assert.Contains(t, body, "<pre>plain *text*</pre>")
		assert.Contains(t, body, "cannot read: gone")
	})
}

func TestServer_poll(t *testing.T) {
	t.Run("only what changed", func(t *testing.T) {
		rd := &roundScript{state: archive.RoundActive}
		rd.add(t, launch(pipeline.LaunchAgent{Name: "bugs+impl"}, pipeline.LaunchAgent{Name: "docs"}), entered(0, "find"),
			happened(1, pipeline.EventAgentActivity, "docs", "first"))
		s, cfg := serverOver(t, rd)
		cfg.docs = []ui.InputDocument{{Name: "scope", Label: "scope", Content: "x"}}
		next, every := poller(t, get(s, s.Path()))
		assert.Equal(t, "every 1000ms", every)

		body := get(s, next).Body.String()
		assert.Contains(t, body, `<header id="top" class="top" hx-swap-oob="true">`)
		assert.Contains(t, body, `<div id="row-1" class="row running" hx-swap-oob="true">`)
		for _, part := range []string{"afterbegin:#log", `id="list"`, `id="docs"`, `id="links"`} {
			assert.NotContains(t, body, part)
		}

		rd.add(t, happened(2, pipeline.EventAgentActivity, "docs", "second"), happened(3, pipeline.EventAgentActivity, "docs", "third"))
		rec := get(s, next)
		body = rec.Body.String()
		assert.Regexp(t, `(?s)<ol hx-swap-oob="afterbegin:#log"><li.*third.*second.*</ol>`, body)
		assert.NotContains(t, body, "first")
		assert.NotContains(t, body, `id="list"`, "words alone do not draw the findings again")

		rd.add(t, happened(4, pipeline.EventFindings, "docs", "", judged("a", "")))
		next, _ = poller(t, rec)
		rec = get(s, next)
		assert.Contains(t, rec.Body.String(), `<div id="list" hx-swap-oob="true">`)
		next, _ = poller(t, rec)
		assert.NotContains(t, get(s, next).Body.String(), `id="list"`)
	})

	t.Run("a running check stays live", func(t *testing.T) {
		rd := &roundScript{state: archive.RoundActive}
		rd.add(t, launch(pipeline.LaunchAgent{Name: "bugs"}), entered(0, "find"), happened(1, pipeline.EventFindings, "bugs", "", judged("a", "")),
			entered(2, "verify"), happened(3, pipeline.EventAgentStarted, "verify store", "app/store", judged("a", "")))
		s, _ := serverOver(t, rd)
		next, _ := poller(t, get(s, s.Path()))
		rd.add(t, happened(4, pipeline.EventAgentActivity, "verify store", "tracing the lock"))
		body := get(s, next).Body.String()
		assert.Regexp(t, `(?s)<div id="row-1" class="row running" hx-swap-oob="true">.*app/store</b><div><p>tracing the lock`, body)
		assert.NotContains(t, body, `id="list"`)
	})

	t.Run("a page follows the review from its start to the report", func(t *testing.T) {
		rd := &roundScript{state: archive.RoundPending}
		s, cfg := serverOver(t, rd)
		next, _ := poller(t, get(s, s.Path()))

		cfg.docs = []ui.InputDocument{{Name: "profile", Label: "profile", Content: "calm"}}
		rd.state = archive.RoundActive
		rd.add(t, launch(pipeline.LaunchAgent{Name: "bugs", Color: "#ff8800"}))
		rec := get(s, next)
		assert.Contains(t, rec.Body.String(), "<style>.c-ff8800{color:#ff8800}</style>")
		assert.Contains(t, rec.Body.String(), `<nav id="links" aria-label="What the review was given" hx-swap-oob="true">`)
		next, _ = poller(t, rec)

		rd.state, rd.report = archive.RoundReported, finding.Report{Findings: []finding.Finding{{Title: "bad"}}}
		rec = get(s, next)
		assert.Contains(t, rec.Body.String(), "<h3>bad</h3>")
		next, every := poller(t, rec)
		assert.Equal(t, "every 60000ms", every)
		assert.NotContains(t, get(s, next).Body.String(), `id="list"`)
	})

	t.Run("a short idle limit polls faster than it", func(t *testing.T) {
		s, _ := serverOver(t, &roundScript{state: archive.RoundIncomplete})
		s.cfg.Idle = 30 * time.Second
		_, every := poller(t, get(s, s.Path()))
		assert.Equal(t, "every 10000ms", every)
	})
}

func TestServer_errors(t *testing.T) {
	t.Run("an unreadable round keeps what was known", func(t *testing.T) {
		rd := &roundScript{state: archive.RoundActive}
		rd.add(t, launch(pipeline.LaunchAgent{Name: "bugs"}))
		s, _ := serverOver(t, rd)
		get(s, s.Path())
		rd.err = errors.New("round is gone")
		body := get(s, s.Path()).Body.String()
		assert.Contains(t, body, `<p class="error">round is gone</p>`)
		assert.Contains(t, body, "Reviewing for ")
		assert.Contains(t, body, "</i>bugs</b>")
		rd.err = nil
		assert.NotContains(t, get(s, s.Path()).Body.String(), "round is gone")
	})

	t.Run("an undecodable report is still a finished review", func(t *testing.T) {
		rd := &roundScript{state: archive.RoundReported, reportErr: errors.New("decode findings.json: bad")}
		rd.add(t, pipeline.Event{Kind: pipeline.EventFindings, Agent: "bugs", At: start, Findings: []finding.Finding{{Severity: finding.Major}}})
		s, _ := serverOver(t, rd)
		body := get(s, s.Path()).Body.String()
		assert.Contains(t, body, "Finished in ")
		assert.Contains(t, body, `<p class="error">decode findings.json: bad</p>`)
		assert.Contains(t, body, "its report cannot be shown")
		assert.Contains(t, body, "<h2>1 finding ")
		assert.NotContains(t, body, "No findings")
	})

	t.Run("unreadable inputs are asked for again", func(t *testing.T) {
		s, cfg := serverOver(t, &roundScript{state: archive.RoundActive})
		cfg.err = errors.New("no input here")
		assert.Contains(t, get(s, s.Path()).Body.String(), "no input here")
		cfg.err, cfg.docs = nil, []ui.InputDocument{{Name: "scope", Label: "scope"}}
		body := get(s, s.Path()).Body.String()
		assert.NotContains(t, body, "no input here")
		assert.Contains(t, body, ">Scope</button>")
	})
}

func TestServer_watch(t *testing.T) {
	tests := []struct {
		name string
		from archive.RoundState
		act  func(s *Server, rd *roundScript)
		want time.Duration
	}{
		{name: "a review that never starts", from: archive.RoundPending, act: func(*Server, *roundScript) {}, want: 10 * time.Minute},
		{name: "a finished round nobody opens", from: archive.RoundReported, act: func(*Server, *roundScript) {}, want: 5*time.Minute + 10*time.Second},
		{name: "a review starting late and running long", from: archive.RoundPending, act: func(_ *Server, rd *roundScript) {
			time.Sleep(9 * time.Minute)
			rd.set(archive.RoundActive, nil)
			time.Sleep(51*time.Minute + 5*time.Second)
			rd.set(archive.RoundReported, nil)
		}, want: 65*time.Minute + 10*time.Second},
		{name: "a round that can no longer be read", from: archive.RoundActive, act: func(_ *Server, rd *roundScript) {
			time.Sleep(time.Hour + 5*time.Second)
			rd.set(archive.RoundActive, errors.New("gone"))
		}, want: 65 * time.Minute},
		{name: "a request after the end", from: archive.RoundReported, act: func(s *Server, _ *roundScript) {
			time.Sleep(4 * time.Minute)
			get(s, s.Path()+"static/app.css")
		}, want: 9 * time.Minute},
		{name: "a wrong key after the end", from: archive.RoundReported, act: func(s *Server, _ *roundScript) {
			time.Sleep(4 * time.Minute)
			get(s, "/wrong/")
		}, want: 5*time.Minute + 10*time.Second},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			synctest.Test(t, func(t *testing.T) {
				rd := &roundScript{state: tt.from}
				s, _ := serverOver(t, rd)
				began := time.Now()
				go tt.act(s, rd)
				s.watch(t.Context())
				assert.Equal(t, tt.want, time.Since(began))
			})
		})
	}
}

func TestServer_Run(t *testing.T) {
	s, _ := serverOver(t, &roundScript{state: archive.RoundActive})
	ln, err := (&net.ListenConfig{}).Listen(t.Context(), "tcp", "127.0.0.1:0")
	require.NoError(t, err)
	ctx, cancel := context.WithCancel(t.Context())
	done := make(chan error, 1)
	go func() { done <- s.Run(ctx, ln) }()

	req, err := http.NewRequestWithContext(t.Context(), http.MethodGet, "http://"+ln.Addr().String()+s.Path(), http.NoBody)
	require.NoError(t, err)
	resp, err := http.DefaultClient.Do(req)
	require.NoError(t, err)
	require.NoError(t, resp.Body.Close())
	assert.Equal(t, http.StatusOK, resp.StatusCode)

	cancel()
	require.NoError(t, <-done)

	require.ErrorContains(t, s.Run(t.Context(), ln), "serve: ", "a listener already closed")
}

type roundScript struct {
	mu        sync.Mutex
	state     archive.RoundState
	err       error
	pending   []byte
	report    finding.Report
	reportErr error
}

type inputsScript struct {
	docs []ui.InputDocument
	err  error
}

func (rs *roundScript) add(t *testing.T, evs ...pipeline.Event) {
	t.Helper()
	rs.pending = append(rs.pending, lines(t, evs...)...)
}

func (rs *roundScript) set(state archive.RoundState, err error) {
	rs.mu.Lock()
	defer rs.mu.Unlock()
	rs.state, rs.err = state, err
}

func (rs *roundScript) mock() *mocks.RoundMock {
	return &mocks.RoundMock{
		StateFunc: func() (archive.RoundState, error) {
			rs.mu.Lock()
			defer rs.mu.Unlock()
			return rs.state, rs.err
		},
		NextFunc: func() ([]byte, error) {
			out := rs.pending
			rs.pending = nil
			return out, nil
		},
		ReportFunc: func() (finding.Report, error) { return rs.report, rs.reportErr },
	}
}

func serverOver(t *testing.T, rs *roundScript) (*Server, *inputsScript) {
	t.Helper()
	in := &inputsScript{}
	s, err := New(Config{Round: rs.mock(), Task: "pr-1", Run: "01-initial", Idle: 5 * time.Minute,
		Inputs: func() ([]ui.InputDocument, error) { return in.docs, in.err }})
	require.NoError(t, err)
	return s, in
}

func get(s *Server, path string) *httptest.ResponseRecorder {
	rec := httptest.NewRecorder()
	s.routes().ServeHTTP(rec, httptest.NewRequest(http.MethodGet, path, http.NoBody))
	return rec
}

func poller(t *testing.T, rec *httptest.ResponseRecorder) (address, trigger string) {
	t.Helper()
	m := regexp.MustCompile(`id="poller" hx-get="([^"]+)" hx-trigger="([^"]+)"`).FindStringSubmatch(rec.Body.String())
	require.Len(t, m, 3, rec.Body.String())
	return html.UnescapeString(m[1]), m[2]
}

func launch(agents ...pipeline.LaunchAgent) pipeline.Event {
	return pipeline.Event{Kind: pipeline.EventResolved, At: start,
		Launch: &pipeline.Launch{Task: "pr-1", Run: "01-initial", Profile: pipeline.LaunchPrompt{Name: "focused"}, Agents: agents}}
}
