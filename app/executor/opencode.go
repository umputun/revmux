package executor

import (
	"context"
	"encoding/json"
	"io"
	"strings"
)

// opencodeConfig is the per-run inline config, passed through OPENCODE_CONFIG_CONTENT since opencode
// has no flag for it. Denying edit takes the edit, write and patch tools away, and denying task takes
// away subagents. Everything a reviewer does use is allowed outright, because a headless run
// auto-rejects anything left at "ask": external_directory is reading the task directory from a
// worktree, and doom_loop is the same call made three times over, which a careful reviewer does.
const opencodeConfig = `{"permission":{"edit":"deny","task":"deny","bash":"allow","webfetch":"allow",` +
	`"external_directory":"allow","doom_loop":"allow"}}`

// Opencode runs the opencode CLI and decodes its JSON event stream. opencode fronts many providers,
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
	spec := runSpec{
		argv: o.args(req),
		sink: sink,
		env:  []string{"OPENCODE_CONFIG_CONTENT=" + opencodeConfig},
		parse: func(ctx context.Context, r io.Reader) Result {
			return o.parseStream(ctx, r, sink)
		},
	}
	res, err := o.run(ctx, req, spec)
	res.RequestedModel = req.Model
	return res, err
}

// args builds the invocation. The prompt goes in on stdin, which `run` reads when it is not a TTY.
// --pure drops the user's plugins, and --thinking puts the reasoning on the stream, which is the only
// narration a run told to answer with nothing but JSON produces. The effort is opencode's --variant,
// whose values are provider-specific.
func (o *Opencode) args(req Request) []string {
	argv := []string{"run", "--format", "json", "--pure", "--thinking"}
	if req.Model != "" {
		argv = append(argv, "--model", req.Model)
	}
	if req.Effort != "" {
		argv = append(argv, "--variant", req.Effort)
	}
	return argv
}

// opencodeEvent is one line of opencode's JSON stream. Only the fields revmux acts on are decoded.
type opencodeEvent struct {
	Type string `json:"type"`
	Part struct {
		Text  string `json:"text"`
		Tool  string `json:"tool"`
		State *struct {
			Status string         `json:"status"`
			Input  map[string]any `json:"input"`
			Error  string         `json:"error"`
		} `json:"state"`
		Tokens struct {
			Total int `json:"total"`
		} `json:"tokens"`
	} `json:"part"`
	Error *struct {
		Name string `json:"name"`
		Data struct {
			Message string `json:"message"`
		} `json:"data"`
	} `json:"error"`
}

// parseStream consumes the stream and returns what it learned. A part arrives once it is complete,
// never as deltas. A line that fails to decode is skipped: a truncated stream degrades to a partial
// Result rather than failing the run.
func (o *Opencode) parseStream(ctx context.Context, r io.Reader, sink EventSink) Result {
	res := Result{}
	_ = o.readLines(ctx, r, func(line string) {
		var ev opencodeEvent
		if err := json.Unmarshal([]byte(strings.TrimSpace(line)), &ev); err != nil {
			return
		}
		switch ev.Type {
		case "step_start":
			// an object in an earlier step's narration is not the answer, and kept it would make a stall
			// or a truncated final step look answered, which skips the retry
			res.StructuredOutput = nil
		case "reasoning":
			// the first line only: this is the model's raw reasoning rather than a summary, and the whole
			// of it is a paragraph per step, the flood codex's rolloutTitle cuts for the same reason
			first, _, _ := strings.Cut(strings.TrimSpace(ev.Part.Text), "\n")
			if text := strings.TrimSpace(first); text != "" {
				o.emit(sink, Event{Kind: EventActivity, Text: clampRunes(text)})
			}
		case "text":
			o.text(ev.Part.Text, &res, sink)
		case "tool_use":
			// a step that calls a tool is not the final one, so no object its text held is the answer
			res.StructuredOutput = nil
			o.tool(ev, sink)
		case "step_finish":
			// each step reports its own usage and total already counts the cache reads, so the run is
			// the sum of its steps
			res.Tokens += ev.Part.Tokens.Total
		case "error":
			// a failed request is not answered, whatever an earlier step's narration decoded to
			res.StructuredOutput = nil
			if ev.Error != nil {
				msg := ev.Error.Data.Message
				if msg == "" {
					msg = ev.Error.Name
				}
				o.emit(sink, Event{Kind: EventInfo, Text: clampRunes("opencode error: " + flattenLines(msg))})
			}
		}
	})
	// opencode reports no model anywhere on the stream, so ActualModel stays empty rather than
	// repeating the request back as if it had been confirmed
	return res
}

// text handles one finished text part. The latest one in the current step holding an object is the
// answer; whatever prose sits before the object is still worth a line, and the object itself, a wall
// of JSON, is not.
func (o *Opencode) text(text string, res *Result, sink EventSink) {
	out, at, ok := firstObject(text)
	if ok {
		res.StructuredOutput = out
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
