package web

import (
	"context"
	"errors"
	"html"
	"net"
	"net/http"
	"net/http/httptest"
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
		for _, path := range []string{"/", "/wrong/", "/wrong/poll?after=0&state=active", "/wrong/static/app.css", strings.TrimSuffix(s.Path(), "/") + "x/"} {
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
		for _, path := range []string{s.Path(), s.Path() + "poll?after=0&state=active", s.Path() + "static/app.js", "/wrong/"} {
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

	for _, q := range []string{"", "?tab=log", "?tab=scope", "?tab=input%2Fcontext%2Fa", "poll?after=0&state=reported&tab=log"} {
		rec := get(s, s.Path()+q)
		require.Equal(t, http.StatusOK, rec.Code, q)
		assert.NotContains(t, rec.Body.String(), "<script>", q)
		assert.NotContains(t, rec.Body.String(), "<style", q)
		assert.Contains(t, rec.Body.String(), "&lt;script&gt;", q)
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
	assert.Contains(t, get(s, s.Path()+"?tab=log").Body.String(), "the last line")
}

func TestServer_page(t *testing.T) {
	doc := ui.InputDocument{Name: "scope", Label: "scope", Path: "input/scope.md", Content: "# what changed", Markdown: true}

	t.Run("waiting", func(t *testing.T) {
		s, cfg := serverOver(t, &roundScript{state: archive.RoundPending})
		cfg.docs = []ui.InputDocument{doc}
		body := get(s, s.Path()).Body.String()
		assert.Contains(t, body, "<span>Waiting</span>")
		assert.Contains(t, body, "No review has started in this round yet")
		assert.NotContains(t, body, "Elapsed")
		assert.NotContains(t, body, "tab-findings")
		assert.Contains(t, get(s, s.Path()+"?tab=scope").Body.String(), "<h1>what changed</h1>")
	})

	t.Run("reviewing", func(t *testing.T) {
		rd := &roundScript{state: archive.RoundActive}
		rd.add(t, launch(pipeline.LaunchAgent{Name: "bugs"}),
			pipeline.Event{Kind: pipeline.EventFindings, Agent: "bugs", At: start,
				Findings: []finding.Finding{{Severity: finding.Minor}, {Severity: finding.Major}, {Severity: finding.Major}}})
		s, _ := serverOver(t, rd)
		body := get(s, s.Path()).Body.String()
		assert.Contains(t, body, "<span>Reviewing</span>")
		assert.Contains(t, body, `<em class="sev major">2 major</em> <em class="sev minor">1 minor</em> so far</dd>`)
		assert.Contains(t, body, "<dd>focused</dd>")
		assert.NotContains(t, body, "tab-findings")
	})

	t.Run("the stage is named while the review runs", func(t *testing.T) {
		rd := &roundScript{state: archive.RoundActive}
		rd.add(t, pipeline.Event{Kind: pipeline.EventStage, Stage: "find", At: start},
			pipeline.Event{Kind: pipeline.EventStage, Stage: "synthesis", At: start})
		s, _ := serverOver(t, rd)
		assert.Contains(t, get(s, s.Path()).Body.String(), "<span>Reviewing: synthesis</span>")
		assert.Contains(t, get(s, s.Path()+"poll?after=0&state=active").Body.String(), "<span>Reviewing: synthesis</span>")
		rd.set(archive.RoundIncomplete, nil)
		assert.Contains(t, get(s, s.Path()).Body.String(), "<span>Ended without a report</span>")
	})

	t.Run("findings of a review that ended without a report", func(t *testing.T) {
		rd := &roundScript{state: archive.RoundIncomplete}
		rd.add(t, pipeline.Event{Kind: pipeline.EventFindings, Agent: "bugs", At: start, Findings: []finding.Finding{{Severity: finding.Critical}}})
		s, _ := serverOver(t, rd)
		assert.Contains(t, get(s, s.Path()).Body.String(), `<em class="sev critical">1 critical</em> raised</dd>`)
	})

	t.Run("one agent's log names it and leads back to all", func(t *testing.T) {
		rd := &roundScript{state: archive.RoundActive}
		rd.add(t, launch(pipeline.LaunchAgent{Name: "bugs+impl"}, pipeline.LaunchAgent{Name: "docs"}))
		s, _ := serverOver(t, rd)
		all := `<a id="tab-all" href="` + s.Path() + `?tab=log">All agents</a>`
		body := get(s, s.Path()+"?tab=log&agent=bugs%2Bimpl").Body.String()
		assert.Contains(t, body, `aria-current="page">Log: bugs&#43;impl</a>`)
		assert.Contains(t, body, all)
		assert.Contains(t, body, `class="log one"`)

		body = get(s, s.Path()+"?tab=log").Body.String()
		assert.Contains(t, body, `aria-current="page">Log</a>`)
		assert.NotContains(t, body, "All agents")
		assert.Contains(t, body, `class="log"`)
	})

	t.Run("a tool call is shown as typed, prose with its markdown", func(t *testing.T) {
		rd := &roundScript{state: archive.RoundActive}
		rd.add(t, pipeline.Event{Kind: pipeline.EventAgentProgress, Agent: "bugs", Text: "Bash rg -g **/foo/** `pwd`", At: start},
			pipeline.Event{Kind: pipeline.EventAgentActivity, Agent: "docs", Text: "reading `a.go`", At: start})
		s, _ := serverOver(t, rd)
		body := get(s, s.Path()).Body.String()
		assert.Equal(t, 2, strings.Count(body, ">Bash rg -g **/foo/** `pwd`</span>"), "the log and the status cell")
		assert.Equal(t, 2, strings.Count(body, ">reading <code>a.go</code></span>"))
	})

	t.Run("finished", func(t *testing.T) {
		rd := &roundScript{state: archive.RoundReported, report: finding.Report{
			Findings: []finding.Finding{
				{Title: "small", Severity: finding.Minor}, {Title: "bad", Severity: finding.Critical, Reason: "traced it"},
				{Title: "odd", Severity: "cosmic"},
			},
			PreExisting: []finding.Finding{{Title: "was there"}}, Immaterial: []finding.Finding{{Title: "never mind"}},
			Rejected: []finding.Finding{{Title: "not so"}},
		}}
		rd.add(t, launch(pipeline.LaunchAgent{Name: "bugs"}),
			pipeline.Event{Kind: pipeline.EventFindings, Agent: "synthesis", At: start, Findings: make([]finding.Finding, 9)})
		s, _ := serverOver(t, rd)
		body := get(s, s.Path()).Body.String()
		assert.Contains(t, body, "<span>Finished</span>")
		assert.Contains(t, body, `Findings <i>3</i>`)
		assert.Contains(t, body, "1 critical</em> <em class=\"sev minor\">1 minor</em> <em class=\"sev cosmic\">1 cosmic")
		assert.NotContains(t, body, "9 unlabeled")
		assert.Less(t, strings.Index(body, "<h3>bad</h3>"), strings.Index(body, "<h3>small</h3>"))
		assert.Less(t, strings.Index(body, "<h3>small</h3>"), strings.Index(body, "<h3>odd</h3>"))
		assert.Contains(t, body, "traced it")
		for _, hidden := range []string{"was there", "never mind", "not so"} {
			assert.NotContains(t, body, hidden)
		}
	})

	t.Run("finished with nothing found and a source missing", func(t *testing.T) {
		s, _ := serverOver(t, &roundScript{state: archive.RoundReported,
			report: finding.Report{Sources: finding.SourceStatus{DegradedSources: []string{"impl"}}}})
		body := get(s, s.Path()).Body.String()
		assert.Contains(t, body, "No findings.")
		assert.Contains(t, body, "impl did not report")
	})

	t.Run("ended without a report", func(t *testing.T) {
		s, _ := serverOver(t, &roundScript{state: archive.RoundIncomplete})
		body := get(s, s.Path()).Body.String()
		assert.Contains(t, body, "<span>Ended without a report</span>")
		assert.Contains(t, body, `id="log"`)
	})

	t.Run("inputs", func(t *testing.T) {
		s, cfg := serverOver(t, &roundScript{state: archive.RoundActive})
		cfg.docs = []ui.InputDocument{doc,
			{Name: "goal", Label: "goal", Path: "input/goal.md", Markdown: true},
			{Name: "input/context/goal", Label: "goal", Path: "input/context/goal", Content: "plain *text*"},
			{Name: "input/context/x", Label: "x", Path: "input/context/x", Notice: "cannot read: gone"}}
		assert.Contains(t, get(s, s.Path()+"?tab=goal").Body.String(), "the file is empty")
		assert.Contains(t, get(s, s.Path()+"?tab=input%2Fcontext%2Fgoal").Body.String(), "<pre>plain *text*</pre>")
		assert.Contains(t, get(s, s.Path()+"?tab=input%2Fcontext%2Fx").Body.String(), "cannot read: gone")
	})

	t.Run("unknown names are not found", func(t *testing.T) {
		s, _ := serverOver(t, &roundScript{state: archive.RoundActive})
		for _, q := range []string{"?tab=nope", "?tab=findings", "?tab=log&agent=nope", "poll?after=0&state=active&tab=nope", "poll?after=0&state=active&agent=nope"} {
			assert.Equal(t, http.StatusNotFound, get(s, s.Path()+q).Code, q)
		}
	})
}

func TestServer_poll(t *testing.T) {
	say := func(agent, text string) pipeline.Event {
		return pipeline.Event{Kind: pipeline.EventAgentActivity, Agent: agent, Text: text, At: start}
	}

	t.Run("only what is new", func(t *testing.T) {
		rd := &roundScript{state: archive.RoundActive}
		rd.add(t, launch(pipeline.LaunchAgent{Name: "bugs+impl"}, pipeline.LaunchAgent{Name: "docs"}), say("docs", "first"))
		s, _ := serverOver(t, rd)
		next, every := poller(t, get(s, s.Path()))
		assert.Equal(t, "every 1000ms", every)

		body := get(s, next).Body.String()
		assert.NotContains(t, body, "beforeend:#log")
		assert.NotContains(t, body, `id="tabs"`)
		assert.Contains(t, body, `<header id="top" class="top" hx-swap-oob="true">`)
		assert.Contains(t, body, `<div id="board" hx-swap-oob="true">`)

		rd.add(t, say("docs", "second"))
		rec := get(s, next)
		assert.Contains(t, rec.Body.String(), `<ol hx-swap-oob="beforeend:#log">`)
		assert.Equal(t, 1, strings.Count(rec.Body.String(), "<li>"))
		next, _ = poller(t, rec)
		assert.NotContains(t, get(s, next).Body.String(), "beforeend:#log")
	})

	t.Run("one agent's log", func(t *testing.T) {
		rd := &roundScript{state: archive.RoundActive}
		rd.add(t, launch(pipeline.LaunchAgent{Name: "bugs+impl"}, pipeline.LaunchAgent{Name: "docs"}), say("bugs+impl", "mine"), say("docs", "other"))
		s, _ := serverOver(t, rd)
		link := regexp.MustCompile(`id="agent-0" class="row" href="([^"]+)"`).FindStringSubmatch(get(s, s.Path()).Body.String())
		require.Len(t, link, 2)

		rec := get(s, html.UnescapeString(link[1]))
		assert.Contains(t, rec.Body.String(), `aria-current="true"`)
		assert.Equal(t, 1, strings.Count(rec.Body.String(), "<li>"))
		next, _ := poller(t, rec)
		rd.add(t, say("docs", "other again"), say("bugs+impl", "mine again"))
		rec = get(s, next)
		require.Equal(t, http.StatusOK, rec.Code)
		assert.Equal(t, 1, strings.Count(rec.Body.String(), "<li>"))
		assert.Contains(t, rec.Body.String(), "<span class=\"\">mine again</span>")
	})

	t.Run("leaving pending loads the page again, whatever the tab", func(t *testing.T) {
		rd := &roundScript{state: archive.RoundPending}
		s, _ := serverOver(t, rd)
		plain, _ := poller(t, get(s, s.Path()))
		picked, _ := poller(t, get(s, s.Path()+"?tab=log"))
		assert.Empty(t, get(s, plain).Header().Get("HX-Refresh"))
		rd.state = archive.RoundActive
		for _, p := range []string{plain, picked} {
			rec := get(s, p)
			assert.Equal(t, "true", rec.Header().Get("HX-Refresh"), p)
			assert.Empty(t, rec.Body.String())
		}
	})

	t.Run("the end loads only the page whose reader picked no tab", func(t *testing.T) {
		rd := &roundScript{state: archive.RoundActive}
		s, _ := serverOver(t, rd)
		plain, _ := poller(t, get(s, s.Path()))
		picked, _ := poller(t, get(s, s.Path()+"?tab=log"))
		rd.state = archive.RoundReported
		assert.Equal(t, "true", get(s, plain).Header().Get("HX-Refresh"))

		rec := get(s, picked)
		assert.Empty(t, rec.Header().Get("HX-Refresh"))
		assert.Contains(t, rec.Body.String(), `<nav id="tabs" class="tabs" hx-swap-oob="true">`)
		assert.Contains(t, rec.Body.String(), `id="tab-findings"`)

		for _, p := range []string{s.Path(), s.Path() + "?tab=log"} {
			next, every := poller(t, get(s, p))
			assert.Equal(t, "every 60000ms", every)
			rec = get(s, next)
			assert.Empty(t, rec.Header().Get("HX-Refresh"), "a page drawn in a final state stays")
			assert.NotContains(t, rec.Body.String(), `id="tabs"`)
		}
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
		assert.Contains(t, body, "<span>Reviewing</span>")
		assert.Contains(t, body, ">bugs</b>")
		rd.err = nil
		assert.NotContains(t, get(s, s.Path()).Body.String(), "round is gone")
	})

	t.Run("an undecodable report is still a finished review", func(t *testing.T) {
		s, _ := serverOver(t, &roundScript{state: archive.RoundReported, reportErr: errors.New("decode findings.json: bad")})
		body := get(s, s.Path()).Body.String()
		assert.Contains(t, body, "<span>Finished</span>")
		assert.Contains(t, body, `<p class="notice">decode findings.json: bad</p>`)
		for _, path := range []string{s.Path(), s.Path() + "?tab=log", s.Path() + "poll?after=0&state=active&tab=log"} {
			assert.NotContains(t, get(s, path).Body.String(), "<dd>none</dd>", path)
		}
	})

	t.Run("unreadable inputs are asked for again", func(t *testing.T) {
		s, cfg := serverOver(t, &roundScript{state: archive.RoundActive})
		cfg.err = errors.New("no input here")
		assert.Contains(t, get(s, s.Path()).Body.String(), "no input here")
		cfg.err, cfg.docs = nil, []ui.InputDocument{{Name: "scope", Label: "scope"}}
		body := get(s, s.Path()).Body.String()
		assert.NotContains(t, body, "no input here")
		assert.Contains(t, body, ">Scope</a>")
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
