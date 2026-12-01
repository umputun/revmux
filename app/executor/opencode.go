package executor

import (
	"context"
	"encoding/json"
	"errors"
	"io"
	"strings"
)

// opencodePermission denies what a reviewer must not do and allows the rest outright. Denying edit takes
// the edit, write and patch tools away, subagent the explore and general agents, and question a turn
// spent on a prompt nobody answers. A headless run auto-rejects anything left at "ask", which narrows the
// review silently, so external_directory (a task directory outside a worktree) and doom_loop (the same
// call three times over, which a careful reviewer makes) are allowed rather than left to a default.
const opencodePermission = `{"edit":"deny","subagent":"deny","question":"deny","shell":"allow",` +
	`"webfetch":"allow","external_directory":"allow","doom_loop":"allow"}`

// opencodeConfig is the per-run inline config, passed through OPENCODE_CONFIG_CONTENT since no flag
// sets permissions. The rules are repeated on the build agent, which args pins `run` to, because an
// agent-level rule in the user's global config is applied after the top-level ones and would otherwise
// reopen edits.
// share is pinned off so no review is uploaded whatever the user's own config says.
const opencodeConfig = `{"share":"disabled","permission":` + opencodePermission +
	`,"agent":{"build":{"permission":` + opencodePermission + `}}}`

// opencodeEnv is the environment every run adds. OPENCODE_DISABLE_PROJECT_CONFIG keeps the reviewed
// repository's opencode.json and .opencode/ out of the run: they start MCP servers and load plugins,
// which is code from the change under review running on the reviewer's machine, and an agent rule there
// beats the inline deny. The price is that opencode no longer loads the repository's AGENTS.md.
var opencodeEnv = []string{"OPENCODE_DISABLE_PROJECT_CONFIG=1", "OPENCODE_CONFIG_CONTENT=" + opencodeConfig}

// Opencode runs the opencode v2 CLI and decodes its JSON event stream. opencode fronts many providers,
// so its model string is opencode's own provider/model, `openrouter/deepseek/deepseek-v4-flash`.
type Opencode struct {
	proc
}

// NewOpencode builds an opencode executor. A nil Opts.Clock is filled with the production clock.
func NewOpencode(runner CommandRunner, opts Opts) *Opencode {
	return &Opencode{proc: newProc("opencode", runner, opts)}
}

// Run executes one request. opencode has no --json-schema, so it gets codex's output contract and the
// answer is extracted from the text of its final step; output holding no JSON degrades the source, not
// the run.
func (o *Opencode) Run(ctx context.Context, req Request, sink EventSink) (Result, error) {
	req.Prompt += CodexOutputContract(req.Schema)
	// like agy, a thinking step writes nothing until it is done, so the watchdog's value is on record;
	// an info event, because it must not release the stagger gate
	if o.opts.IdleTimeout > 0 {
		o.emit(sink, Event{Kind: EventInfo, Text: "idle timeout: " + o.opts.IdleTimeout.String()})
	}
	if req.Effort != "" && req.Model == "" {
		// the variant rides on the model id, so with no model there is nothing to attach it to
		o.emit(sink, Event{Kind: EventInfo, Text: "effort " + req.Effort + " not applied: no model to carry the variant"})
	}
	spec := runSpec{
		argv: o.args(req),
		sink: sink,
		env:  opencodeEnv,
		parse: func(ctx context.Context, r io.Reader) Result {
			return o.parseStream(ctx, r, sink)
		},
	}
	res, err := o.run(ctx, req, spec)
	res.RequestedModel = req.Model
	return res, err
}

// args builds the invocation. The prompt goes in on stdin, which `run` reads when it is not a TTY.
// --standalone runs a private server that dies with the process rather than the background service,
// which outlives the run with the environment it was started in. --archived keeps the session out of
// the user's session list, and --thinking puts the reasoning on the stream, which is the only narration
// a run told to answer with nothing but JSON produces. --agent build pins the agent opencodeConfig
// repeats its permissions on, or a default_agent in the user's global config runs one they do not
// reach. The effort is the model's variant,
// `provider/model#high`; an unknown one fails the run before any request is made.
func (o *Opencode) args(req Request) []string {
	argv := []string{"run", "--standalone", "--format", "json", "--archived", "--thinking", "--agent", "build"}
	if req.Model != "" {
		model := req.Model
		if req.Effort != "" {
			model += "#" + req.Effort
		}
		argv = append(argv, "--model", model)
	}
	return argv
}

// opencodeEvent is one line of opencode's JSON stream. Only the fields revmux acts on are decoded.
type opencodeEvent struct {
	Type string `json:"type"`
	Part struct {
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
	Error *struct {
		Type    string `json:"type"`
		Message string `json:"message"`
	} `json:"error"`
}

// parseStream consumes the stream and returns what it learned. A part arrives once it is complete,
// never as deltas. A line that fails to decode is skipped: a truncated stream degrades to a partial
// Result rather than failing the run.
func (o *Opencode) parseStream(ctx context.Context, r io.Reader, sink EventSink) Result {
	res := Result{}
	var held json.RawMessage // the current step's object, the answer only once that step finishes with stop
	_ = o.readLines(ctx, r, func(line string) {
		var ev opencodeEvent
		if err := json.Unmarshal([]byte(strings.TrimSpace(line)), &ev); err != nil {
			return
		}
		switch ev.Type {
		case "step_start":
			// a step after the one that answered means the run went on, so that answer was not the last word
			res.StructuredOutput = nil
		case "reasoning":
			// the first line only: this is the model's raw reasoning rather than a summary, and the whole
			// of it is a paragraph per step, the flood codex's rolloutTitle cuts for the same reason
			first, _, _ := strings.Cut(strings.TrimSpace(ev.Part.Text), "\n")
			if text := strings.TrimSpace(first); text != "" {
				o.emit(sink, Event{Kind: EventActivity, Text: clampRunes(text)})
			}
		case "text":
			o.text(ev.Part.Text, &held, sink)
		case "tool_use":
			// a step that calls a tool is not the final one, whatever reason it finishes with
			held = nil
			o.tool(ev, sink)
		case "step_finish":
			// each step reports its own usage and v2 sends no total, so the run is the sum of every
			// counter of every step, both cache counters included, as claude counts them
			t := ev.Part.Tokens
			res.Tokens += t.Input + t.Output + t.Reasoning + t.Cache.Read + t.Cache.Write
			// only a step that ended the run completed its answer: tool-calls goes on to another step and
			// length was cut off. An object held until then, narration included, is otherwise dropped, so a
			// stall or a truncation mid-step reads as unanswered and is retried
			if ev.Part.Reason == "stop" {
				res.StructuredOutput = held
			}
			held = nil
		case "error":
			// a failed request is not answered, whatever an earlier step's narration decoded to
			res.StructuredOutput = nil
			if ev.Error != nil {
				msg := ev.Error.Message
				if msg == "" {
					msg = ev.Error.Type
				}
				o.emit(sink, Event{Kind: EventInfo, Text: clampRunes("opencode error: " + flattenLines(msg))})
			}
		}
	})
	// opencode reports no model anywhere on the stream, so ActualModel stays empty rather than
	// repeating the request back as if it had been confirmed
	return res
}

// text handles one finished text part. The latest one in the current step holding an object is held
// as the candidate answer; whatever prose sits before the object is still worth a line, and the object
// itself, a wall of JSON, is not.
func (o *Opencode) text(text string, held *json.RawMessage, sink EventSink) {
	out, at, ok := answerObject(text)
	if ok {
		*held = out
		text = strings.TrimSuffix(strings.TrimSuffix(strings.TrimSpace(text[:at]), "```json"), "```")
	}
	if text = flattenLines(text); text != "" {
		o.emit(sink, Event{Kind: EventActivity, Text: clampRunes(text)})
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

// answerObject pulls the answer out of output that may carry prose around it, and reports where it
// starts. Decoding starts at each top-level brace in turn. An object with nothing after it but
// whitespace and a closing fence is the answer; failing that, the first object that decodes is, so a
// `{}` quoted in prose ahead of the answer cannot shadow it. An empty `{}` is never preferred over an
// object with content, so one quoted in prose after the answer cannot shadow it either. An incomplete
// tail means the answer was cut off, and nothing is returned: a nested object inside it, or a prose `{}`
// ahead of it, would otherwise come back looking like the whole answer and skip the retry.
// Codex keeps its own simpler extract; changing that is a separate decision.
func answerObject(raw string) (json.RawMessage, int, bool) {
	var first, firstFull json.RawMessage
	firstAt, firstFullAt := 0, 0
	for i := 0; i < len(raw); i++ {
		if raw[i] != '{' {
			continue
		}
		dec := json.NewDecoder(strings.NewReader(raw[i:]))
		var out json.RawMessage
		err := dec.Decode(&out)
		if errors.Is(err, io.ErrUnexpectedEOF) {
			// a valid JSON prefix running to the end is a truncated answer, so nothing before it is one
			return nil, 0, false
		}
		if err != nil {
			continue
		}
		end := i + int(dec.InputOffset())
		full := strings.TrimSpace(string(out[1:len(out)-1])) != ""
		trailing := strings.TrimSpace(strings.TrimSuffix(strings.TrimSpace(raw[end:]), "```")) == ""
		if trailing && (full || firstFull == nil) {
			return out, i, true
		}
		if first == nil {
			first, firstAt = out, i
		}
		if full && firstFull == nil {
			firstFull, firstFullAt = out, i
		}
		i = end - 1 // a nested object is part of this one, never an answer of its own
	}
	if firstFull != nil {
		return firstFull, firstFullAt, true
	}
	return first, firstAt, first != nil
}
