package executor

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"strings"
	"time"
)

// opencodePermission closes the tool set: everything is denied, then the tools a reviewer reads with
// are allowed. A closed set rather than a list of denies, because the user's global MCP servers and
// plugins still load, and an MCP tool, or one reached through the execute tool, would otherwise be
// callable without a prompt. read keeps opencode's own .env rules, which a headless run turns into a
// refusal. Rules are applied in order and the last match wins, so "*" comes first.
const opencodePermission = `{"*":"deny",` +
	`"read":{"*":"allow","*.env":"ask","*.env.*":"ask","*.env.example":"allow"},` +
	`"grep":"allow","glob":"allow","shell":"allow","webfetch":"allow","websearch":"allow",` +
	`"external_directory":"allow"}`

// opencodeConfig is the per-run inline config, passed through OPENCODE_CONFIG_CONTENT since no flag
// sets permissions. The rules are repeated on the build agent, which args pins `run` to, because an
// agent-level rule in the user's global config is applied after the top-level ones and would otherwise
// reopen what they close. share is pinned off so no review is uploaded whatever the user's config says.
const opencodeConfig = `{"share":"disabled","permission":` + opencodePermission +
	`,"agent":{"build":{"permission":` + opencodePermission + `}}}`

// opencodeEnv is the environment every run adds. Both project switches are set, because opencode reads
// OPENCODE_CONFIG_PROJECT_DISABLE first and falls back to OPENCODE_DISABLE_PROJECT_CONFIG, so an
// inherited 0 in the first would turn the project config back on. That config is the reviewed
// repository's opencode.json and .opencode/, whose MCP servers and plugins would be the change under
// review running code on the reviewer's machine. The price is that its root AGENTS.md is not loaded;
// one in a subdirectory still is, once a file beside it is read.
//
// projectConfig is the operator's opt-out of that boundary, --enable-opencode-project-config. Both
// switches are then set to 0 rather than left out, since an inherited 1 would otherwise keep the config
// off while the flag says it is on; the first switch decides whenever it is set, 0 and empty both
// loading the project config, which was measured on 2.4.6.
//
// OPENCODE_CONFIG and OPENCODE_CONFIG_DIR name a file and a directory that load even with the project
// config off. A relative one would resolve in the reviewed checkout, the child's working directory, so
// it is anchored to the directory revmux was started in. An entry appended here wins over the inherited
// one, since exec keeps the last value of a duplicated key.
func opencodeEnv(projectConfig bool) []string {
	disable := "1"
	if projectConfig {
		disable = "0"
	}
	env := []string{"OPENCODE_CONFIG_PROJECT_DISABLE=" + disable, "OPENCODE_DISABLE_PROJECT_CONFIG=" + disable,
		"OPENCODE_CONFIG_CONTENT=" + opencodeConfig}
	for _, name := range []string{"OPENCODE_CONFIG", "OPENCODE_CONFIG_DIR"} {
		v := os.Getenv(name)
		if v == "" || filepath.IsAbs(v) {
			continue
		}
		abs, err := filepath.Abs(v)
		if err != nil {
			abs = "" // cleared rather than left to resolve in the checkout
		}
		env = append(env, name+"="+abs)
	}
	return env
}

// Opencode runs the opencode v2 CLI and decodes its JSON event stream. opencode fronts many providers,
// so its model string is opencode's own provider/model, `openrouter/deepseek/deepseek-v4-flash`.
type Opencode struct {
	proc
}

// NewOpencode builds an opencode executor. A nil Opts.Clock is filled with the production clock.
func NewOpencode(runner CommandRunner, opts Opts) *Opencode {
	return &Opencode{proc: newProc("opencode", runner, opts)}
}

// Run executes one request. opencode has no --json-schema, so it gets the same output contract codex
// does and the answer is picked out of the text of its final step; output holding no answer degrades
// the source, not the run.
func (o *Opencode) Run(ctx context.Context, req Request, sink EventSink) (Result, error) {
	req.Prompt += CodexOutputContract(req.Schema)
	// like agy, a thinking step writes nothing until it is done, so the watchdog's value is on record;
	// an info event, because it must not release the stagger gate
	if o.opts.IdleTimeout > 0 {
		o.emit(sink, Event{Kind: EventInfo, Text: "idle timeout: " + o.opts.IdleTimeout.String()})
	}
	switch {
	case req.Effort != "" && req.Model == "":
		// the variant rides on the model id, so with no model there is nothing to attach it to
		o.emit(sink, Event{Kind: EventInfo, Text: "effort " + req.Effort + " not applied: no model to carry the variant"})
	case req.Effort != "" && strings.Contains(req.Model, "#"):
		// the model names its own #variant, which wins; a second one would fail the run
		o.emit(sink, Event{Kind: EventInfo, Text: "effort " + req.Effort + " not applied: the model names its own #variant"})
	}
	if o.opts.OpencodeProjectConfig {
		o.emit(sink, Event{Kind: EventInfo, Text: "project config enabled: the reviewed repository's opencode config, " +
			"plugins and MCP servers load"})
	}
	shape := o.shape(req.Schema)
	spec := runSpec{
		argv: o.args(req),
		sink: sink,
		env:  opencodeEnv(o.opts.OpencodeProjectConfig),
		parse: func(ctx context.Context, r io.Reader) Result {
			return o.parseStream(ctx, r, sink, shape)
		},
	}
	res, err := o.run(ctx, req, spec)
	res.RequestedModel = req.Model
	return res, err
}

// args builds the invocation. The prompt goes in on stdin, which `run` reads when it is not a TTY.
// --standalone runs a private server for this process alone; without it `run` hands the prompt to the
// background service when one is up, which never sees this run's environment, the permissions and the
// project switches included. --archived keeps the session out of the user's session list, and
// --thinking puts the reasoning on the stream, which is the only narration a run told to answer with
// nothing but JSON produces. --agent build pins the agent opencodeConfig repeats its permissions on, or a
// default_agent in the user's global config runs one they do not reach. The effort is the model's
// variant, `provider/model#high`; an unknown one fails the run before any request is made. A model that
// already names its own `#variant` keeps it and takes no effort on top.
func (o *Opencode) args(req Request) []string {
	argv := []string{"run", "--standalone", "--format", "json", "--archived", "--thinking", "--agent", "build"}
	if req.Model != "" {
		model := req.Model
		if req.Effort != "" && !strings.Contains(model, "#") {
			model += "#" + req.Effort
		}
		argv = append(argv, "--model", model)
	}
	return argv
}

// shape is the first top-level key the stage's schema requires, which is what tells its answer apart
// from an object quoted in prose. It is the one key the pipeline itself checks (findings, verdicts), so
// a synthesis answer omitting its empty open_questions is still the answer the stage would accept.
// No schema means any object will do.
func (o *Opencode) shape(schema json.RawMessage) string {
	var s struct {
		Required []string `json:"required"`
	}
	if len(schema) > 0 {
		_ = json.Unmarshal(schema, &s) // a schema that does not decode leaves no shape to match
	}
	if len(s.Required) == 0 {
		return ""
	}
	return s.Required[0]
}

// opencodeEvent is one line of opencode's JSON stream. Only the fields revmux acts on are decoded.
type opencodeEvent struct {
	Type      string `json:"type"`
	Timestamp int64  `json:"timestamp"`
	Part      struct {
		Text   string `json:"text"`
		Tool   string `json:"tool"`
		Reason string `json:"reason"`
		State  *struct {
			Status string         `json:"status"`
			Input  map[string]any `json:"input"`
			Error  string         `json:"error"`
		} `json:"state"`
		Tokens struct {
			Input     int `json:"input"`
			Output    int `json:"output"`
			Reasoning int `json:"reasoning"`
			Cache     struct {
				Read  int `json:"read"`
				Write int `json:"write"`
			} `json:"cache"`
		} `json:"tokens"`
	} `json:"part"`
	// error is an object on an error event and on a retry; Attempt and NextRetryAt belong to the retry
	Error *struct {
		Type    string `json:"type"`
		Message string `json:"message"`
	} `json:"error"`
	Attempt     int   `json:"attempt"`
	NextRetryAt int64 `json:"nextRetryAt"`
}

// opencodeStep is what one step has said toward an answer so far. It is per run and lives in
// parseStream, never on Opencode, which serves the whole roster concurrently.
type opencodeStep struct {
	candidates []answerCandidate
	answerText bool // a candidate or a cut JSON prefix appeared, so a length finish cut the answer itself
	cut        bool // a JSON prefix ran to the end of its part unclosed, so the answer is incomplete
}

// parseStream consumes the stream and returns what it learned. A part arrives once it is complete,
// never as deltas. A line that fails to decode is skipped: a truncated stream degrades to a partial
// Result rather than failing the run.
//
// Only a step that finishes with stop carries the answer. A step finishing with length was cut off, and
// opencode then asks the model to carry on without repeating itself in a new step, so once a step that
// had started its answer is cut, a later stop holds at best the rest of it and the run is unanswered.
// A length that cut only a tool call leaves the next step free to answer cleanly.
func (o *Opencode) parseStream(ctx context.Context, r io.Reader, sink EventSink, shape string) Result {
	res := Result{}
	var step opencodeStep
	answerCut := false
	_ = o.readLines(ctx, r, func(line string) {
		var ev opencodeEvent
		if err := json.Unmarshal([]byte(strings.TrimSpace(line)), &ev); err != nil {
			return
		}
		switch ev.Type {
		case "step_start":
			// a step after the one that answered means the run went on, so that answer was not the last
			// word, and anything the previous step held without finishing is gone with it
			res.StructuredOutput = nil
			step = opencodeStep{}
		case "reasoning":
			// the first line only: this is the model's raw reasoning rather than a summary, and the whole
			// of it is a paragraph per step, the flood codex's rolloutTitle cuts for the same reason
			first, _, _ := strings.Cut(strings.TrimSpace(ev.Part.Text), "\n")
			if text := strings.TrimSpace(first); text != "" {
				o.emit(sink, Event{Kind: EventActivity, Text: clampRunes(text)})
			}
		case "text":
			o.text(ev.Part.Text, shape, &step, sink)
		case "tool_use":
			// a step that calls a tool is not the final one, whatever reason it finishes with, and a length
			// finish after it cut the call rather than an answer
			step = opencodeStep{}
			o.tool(ev, sink)
		case "step_finish":
			// each step reports its own usage and v2 sends no total, so the run is the sum of every
			// counter of every step, both cache counters included, as claude counts them
			t := ev.Part.Tokens
			res.Tokens += t.Input + t.Output + t.Reasoning + t.Cache.Read + t.Cache.Write
			switch {
			case ev.Part.Reason == "length" && step.answerText:
				answerCut = true
			case ev.Part.Reason == "stop" && !answerCut && !step.cut:
				res.StructuredOutput = o.pick(step.candidates)
			}
			step = opencodeStep{}
		case "retry":
			o.retry(ev, sink)
		case "error":
			// a failed request is not answered, whatever an earlier step's narration decoded to
			res.StructuredOutput = nil
			step = opencodeStep{}
			if ev.Error != nil {
				o.emit(sink, Event{Kind: EventInfo, Text: clampRunes("opencode error: " + flattenLines(o.errorText(ev)))})
			}
		}
	})
	// opencode reports no model anywhere on the stream, so ActualModel stays empty rather than
	// repeating the request back as if it had been confirmed
	return res
}

// retry reports a provider backoff opencode scheduled. Nothing else is written while it waits, so
// without this a run sitting out a rate limit looks like one that stalled.
func (o *Opencode) retry(ev opencodeEvent, sink EventSink) {
	text := fmt.Sprintf("retrying (attempt %d)", ev.Attempt)
	if wait := ev.NextRetryAt - ev.Timestamp; ev.NextRetryAt > 0 && wait > 0 {
		text += " in " + (time.Duration(wait) * time.Millisecond).Round(time.Second).String()
	}
	if ev.Error != nil {
		text += ": " + flattenLines(o.errorText(ev))
	}
	o.emit(sink, Event{Kind: EventInfo, Text: clampRunes(text)})
}

func (o *Opencode) errorText(ev opencodeEvent) string {
	if ev.Error.Message != "" {
		return ev.Error.Message
	}
	return ev.Error.Type
}

// text handles one finished text part. Candidates for the answer are added to the step's, so a later
// part holding none keeps them; whatever prose sits before the first is still worth a line, and the
// object itself, a wall of JSON, is not.
func (o *Opencode) text(text, shape string, step *opencodeStep, sink EventSink) {
	found, cut := o.candidates(text, shape)
	step.candidates = append(step.candidates, found...)
	step.cut = step.cut || cut >= 0
	step.answerText = step.answerText || len(found) > 0 || cut >= 0
	// the prose ends where the answer starts: one on its own lines when there is one, since an object
	// inside a sentence is the sentence's
	end := len(text)
	for _, c := range found {
		if c.delimited {
			end = c.at
			break
		}
	}
	if end == len(text) && len(found) > 0 {
		end = found[0].at
	}
	if cut >= 0 && cut < end {
		end = cut
	}
	prose := strings.TrimSuffix(strings.TrimSuffix(strings.TrimSpace(text[:end]), "```json"), "```")
	if prose = flattenLines(prose); prose != "" {
		o.emit(sink, Event{Kind: EventActivity, Text: clampRunes(prose)})
	}
}

// tool reports one finished tool call. A failed or auto-rejected one does not fail the agent, it
// carries on with less, so the review narrows silently unless this is said.
func (o *Opencode) tool(ev opencodeEvent, sink EventSink) {
	label := ev.Part.Tool
	st := ev.Part.State
	if st == nil {
		o.emit(sink, Event{Kind: EventProgress, Text: label})
		return
	}
	if arg := toolArg(st.Input); arg != "" {
		label += " " + arg
	}
	if st.Status != "error" {
		o.emit(sink, Event{Kind: EventProgress, Text: label})
		return
	}
	text := "tool failed: " + label
	if st.Error != "" {
		text += ": " + flattenLines(st.Error)
	}
	o.emit(sink, Event{Kind: EventInfo, Text: clampRunes(text)})
}

// answerCandidate is an object of the stage's shape found in a text part, and whether it stands on lines
// of its own, the way an answer is written, rather than sitting inside a sentence.
type answerCandidate struct {
	obj       json.RawMessage
	at        int
	delimited bool
}

// candidates finds every top-level object in text carrying the key shape requires, and the offset of a
// JSON prefix that runs to the end without closing, or -1. A cut prefix is answer text even though it
// does not decode, and nothing after it can be found.
func (o *Opencode) candidates(text, shape string) ([]answerCandidate, int) {
	var out []answerCandidate
	for i := 0; i < len(text); i++ {
		if text[i] != '{' {
			continue
		}
		dec := json.NewDecoder(strings.NewReader(text[i:]))
		var obj json.RawMessage
		err := dec.Decode(&obj)
		if errors.Is(err, io.ErrUnexpectedEOF) {
			return out, i
		}
		if err != nil {
			continue
		}
		end := i + int(dec.InputOffset())
		var compact bytes.Buffer
		if o.fits(obj, shape) && json.Compact(&compact, obj) == nil {
			// compacted so one answer written twice, once fenced and pretty-printed, is not two answers to pick
			out = append(out, answerCandidate{obj: compact.Bytes(), at: i, delimited: o.ownLines(text, i, end)})
		}
		i = end - 1 // a nested object is part of this one, never an answer of its own
	}
	return out, -1
}

// fits reports whether obj carries the key the stage requires.
func (o *Opencode) fits(obj json.RawMessage, shape string) bool {
	var keys map[string]json.RawMessage
	if err := json.Unmarshal(obj, &keys); err != nil {
		return false
	}
	_, ok := keys[shape]
	return shape == "" || ok
}

// ownLines reports whether text[start:end] starts and ends a line, a fence's backticks aside.
func (o *Opencode) ownLines(text string, start, end int) bool {
	before := text[strings.LastIndexByte(text[:start], '\n')+1 : start]
	after, _, _ := strings.Cut(text[end:], "\n")
	return strings.TrimSpace(before) == "" && strings.Trim(strings.TrimSpace(after), "`") == ""
}

// pick chooses the answer among a finished step's candidates: the one standing on its own lines when
// there is exactly one, else the only one there is. Two that differ and that this cannot tell apart are
// no answer at all, since guessing could pass a sample object off as the review.
func (o *Opencode) pick(cands []answerCandidate) json.RawMessage {
	var delimited []answerCandidate
	for _, c := range cands {
		if c.delimited {
			delimited = append(delimited, c)
		}
	}
	if len(delimited) > 0 {
		cands = delimited
	}
	if len(cands) == 0 {
		return nil
	}
	for _, c := range cands[1:] {
		if !bytes.Equal(c.obj, cands[0].obj) {
			return nil
		}
	}
	return cands[0].obj
}
