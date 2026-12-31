package executor

import (
	"bufio"
	"bytes"
	"cmp"
	"context"
	"encoding/json"
	"os"
	"path/filepath"
	"regexp"
	"strings"
	"time"
)

// rolloutPollInterval is how often the tailer looks for new bytes. Codex writes a record per reasoning
// step or tool call, so anything finer just spins on an unchanged file.
const rolloutPollInterval = 500 * time.Millisecond

// sessionIDPattern matches the line codex prints in its stderr banner. It is the only thing the tail
// takes from stderr: reasoning and tool progress are read from the rollout.
var sessionIDPattern = regexp.MustCompile(`(?i)\bsession id:\s*([0-9a-f]{8}-[0-9a-f]{4}-[0-9a-f]{4}-[0-9a-f]{4}-[0-9a-f]{12})\b`)

// rolloutEvent is one line of a codex session rollout. Only what drives progress is decoded.
type rolloutEvent struct {
	Type    string          `json:"type"`
	Payload json.RawMessage `json:"payload"`
}

type rolloutPayload struct {
	Type      string          `json:"type"`
	Name      string          `json:"name"`
	Text      string          `json:"text"`
	Arguments string          `json:"arguments"` // function_call: a JSON string carrying cmd
	Input     string          `json:"input"`     // custom_tool_call: a JS snippet carrying cmd inline
	Output    json.RawMessage `json:"output"`    // a call's result: a string or a list of texts
	Summary   []struct {
		Text string `json:"text"`
	} `json:"summary"`
	Role    string `json:"role"`
	Phase   string `json:"phase"` // message: commentary while it works, final_answer for the answer
	Content []struct {
		Text string `json:"text"`
	} `json:"content"`
	Item struct {
		Type    string   `json:"type"`
		Command []string `json:"command"` // argv, usually a shell with the script as its last element
	} `json:"item"`
}

// cmdPattern digs the command out of a custom_tool_call's input, which is a JavaScript snippet rather
// than JSON — codex writes `tools.exec_command({cmd:"..."})` there instead of arguments.
var cmdPattern = regexp.MustCompile(`"?\bcmd"?\s*:\s*"((?:[^"\\]|\\.)*)"\s*[,})]`)

// sandboxRefusal is what macOS prints in place of a command's output when codex's sandbox cannot start it,
// which happens when codex already runs inside another sandbox.
const sandboxRefusal = "sandbox-exec: sandbox_apply: Operation not permitted"

// execTools run a shell command and carry it in the payload, so the name alone reports nothing a reader
// can act on. A call under one of these whose snippet has no whole command in it is dropped: codex 0.180
// reports its commands as they complete, and a version without those records never does. Every other tool
// keeps the name fallback.
var execTools = map[string]struct{}{"exec": {}, "exec_command": {}, "shell": {}}

// sessionID pulls the session id out of one stderr line, or "" when the line is not the banner.
func (s *codexStderr) sessionID(line string) string {
	if m := sessionIDPattern.FindStringSubmatch(line); m != nil {
		return m[1]
	}
	return ""
}

// rolloutPath finds the session's rollout file. Codex names it by timestamp and session id under a
// dated directory, so the id is globbed for rather than the path being reconstructed.
func (c *Codex) rolloutPath(sessionID string) string {
	if sessionID == "" {
		return ""
	}
	root := c.codexHome()
	if root == "" {
		return ""
	}
	matches, err := filepath.Glob(filepath.Join(root, "sessions", "*", "*", "*", "rollout-*-"+sessionID+".jsonl"))
	if err != nil || len(matches) == 0 {
		return ""
	}
	return matches[0]
}

// codexHome is where codex keeps its sessions. CODEX_HOME wins when set — codex's own help documents
// it, and a reviewer who relocates it would otherwise get a silent codex with no clue why, since the
// glob would simply find nothing under the default.
func (c *Codex) codexHome() string {
	if h := strings.TrimSpace(os.Getenv("CODEX_HOME")); h != "" {
		return h
	}
	home, err := os.UserHomeDir()
	if err != nil {
		return ""
	}
	return filepath.Join(home, ".codex")
}

// tailRollout follows a codex session's rollout file and reports what the agent is doing. It exists
// because codex writes nothing to stdout until it answers, and every byte of its reading and reasoning
// lands here instead; the tail needs stderr only for the session id.
//
// The file is looked for on every pass, not once at the start: codex prints the session id 32ms before
// it creates the rollout, and a single glob losing that race silenced a codex source for an entire
// eleven-minute review. Nothing is lost by finding it late, since the read starts at offset zero.
//
// Blocks until ctx is done, so the caller runs it in its own goroutine and cancels it once the process
// has exited AND flushed its last record.
func (c *Codex) tailRollout(ctx context.Context, sessionID string, sink EventSink, touch func()) {
	var path string
	log := newRolloutLog(c)
	for {
		if path == "" {
			path = c.rolloutPath(sessionID)
		}
		if path == "" {
			// nothing to read yet, but the run may still be about to create it
			select {
			case <-ctx.Done():
				// one last look, for the same reason the read below takes one: a short run can create
				// the rollout and be over inside a single interval
				if path = c.rolloutPath(sessionID); path != "" {
					log.read(path, sink)
				}
				return
			case <-time.After(rolloutPollInterval):
				continue
			}
		}

		// liveness is the file advancing, not a record that happens to render: touching from the sink
		// ties the watchdog to the display filter, and several record kinds move the file without
		// producing an event at all
		before := log.offset
		log.read(path, sink)
		if log.offset != before && touch != nil {
			touch()
		}

		select {
		case <-ctx.Done():
			// one last pass so the final records are not lost. It emits but does not touch, and it does
			// not have to: the caller withdraws the touch before canceling, because the pass at the top
			// of this loop has the same window and a comment here would cover neither.
			log.read(path, sink)
			return
		case <-time.After(rolloutPollInterval):
		}
	}
}

// rolloutLog reads one session's rollout across passes.
type rolloutLog struct {
	codex  *Codex
	offset int64
	// started counts the commands reported when their call was read. Codex records a command again when it
	// completes, and only there when the call's snippet does not spell it out.
	started map[string]int
}

func newRolloutLog(c *Codex) *rolloutLog {
	return &rolloutLog{codex: c, started: map[string]int{}}
}

// read consumes whatever has been appended since the last pass. A partial last line is left for the next
// pass rather than parsed half-written.
func (l *rolloutLog) read(path string, sink EventSink) {
	f, err := os.Open(path) //nolint:gosec // path comes from a glob under the user's own codex home
	if err != nil {
		return
	}
	defer func() { _ = f.Close() }() // read-only, nothing to salvage from a failed close

	if _, err = f.Seek(l.offset, 0); err != nil {
		return
	}

	// ReadBytes rather than a Scanner, and that is the whole point of this loop: a Scanner cannot say
	// whether its token ended with the delimiter, so counting len+1 charges a byte that does not exist
	// yet for a partial final record — losing that record and skipping the completed one when it lands
	r := bufio.NewReader(f)
	for {
		line, err := r.ReadBytes('\n')
		if err != nil {
			return // a partial trailing line: not counted, not parsed, retried whole on the next pass
		}
		l.offset += int64(len(line))
		for _, ev := range l.events(line) {
			l.codex.emit(sink, ev)
		}
	}
}

// events turns one rollout record into events. Commentary and reasoning titles are activity and commands
// are progress, as for claude, so one throttle governs both.
func (l *rolloutLog) events(line []byte) []Event {
	var ev rolloutEvent
	if err := json.Unmarshal(line, &ev); err != nil {
		return nil
	}
	var p rolloutPayload
	if err := json.Unmarshal(ev.Payload, &p); err != nil {
		return nil
	}

	// reasoning and messages come from response_item only: codex writes an event_msg for the same step as
	// well, and handling both would report it twice
	switch ev.Type + "/" + p.Type {
	case "response_item/reasoning":
		for _, s := range p.Summary {
			if text := l.codex.rolloutTitle(s.Text); text != "" {
				return []Event{{Kind: EventActivity, Text: text}}
			}
		}
	case "response_item/message":
		return l.said(p)
	case "response_item/function_call", "response_item/custom_tool_call":
		return l.called(p)
	case "response_item/function_call_output", "response_item/custom_tool_call_output":
		// one still counted here most likely never ran. A command that outlives its call's wait, about 10s,
		// completes later and is reported a second time.
		clear(l.started)
	case "event_msg/item_completed":
		if p.Item.Type == "CommandExecution" {
			return l.completed(p.Item.Command)
		}
	}
	return nil
}

func (l *rolloutLog) said(p rolloutPayload) []Event {
	if p.Role != "assistant" || p.Phase != "commentary" {
		return nil
	}
	parts := make([]string, 0, len(p.Content))
	for _, part := range p.Content {
		parts = append(parts, part.Text)
	}
	text := l.codex.shorten(strings.Join(parts, " "))
	if text == "" {
		return nil
	}
	return []Event{{Kind: EventActivity, Text: text}}
}

func (l *rolloutLog) called(p rolloutPayload) []Event {
	if p.Name == "" {
		return nil
	}
	if cmds := l.codex.rolloutCmds(p); len(cmds) > 0 {
		evs := make([]Event, 0, len(cmds))
		for _, cmd := range cmds {
			l.started[cmd]++
			evs = append(evs, Event{Kind: EventProgress, Text: cmd})
		}
		return evs
	}
	if _, shell := execTools[p.Name]; shell {
		return nil
	}
	return []Event{{Kind: EventProgress, Text: p.Name}}
}

func (l *rolloutLog) completed(argv []string) []Event {
	script := strings.Join(argv, " ")
	if len(argv) == 3 && strings.HasSuffix(argv[0], "sh") && (argv[1] == "-c" || argv[1] == "-lc") {
		script = argv[2]
	}
	cmd := l.codex.shorten(script)
	if cmd == "" {
		return nil
	}
	if l.started[cmd] > 0 {
		l.started[cmd]--
		return nil
	}
	return []Event{{Kind: EventProgress, Text: cmd}}
}

// rolloutCmds lists the commands a tool call asks to run. The two record shapes carry them differently: a
// function_call has JSON arguments, a custom_tool_call has a JavaScript snippet where codex composes
// several calls, so that one is matched rather than parsed. Returns nil and the caller falls back.
func (c *Codex) rolloutCmds(p rolloutPayload) []string {
	if p.Arguments != "" {
		var args struct {
			Cmd     string `json:"cmd"`
			Command string `json:"command"`
		}
		if err := json.Unmarshal([]byte(p.Arguments), &args); err == nil {
			if cmd := c.shorten(cmp.Or(args.Cmd, args.Command)); cmd != "" {
				return []string{cmd}
			}
		}
	}
	var cmds []string
	for _, m := range cmdPattern.FindAllStringSubmatch(p.Input, -1) {
		text := m[1]
		var plain string
		if err := json.Unmarshal([]byte(`"`+text+`"`), &plain); err == nil {
			text = plain
		}
		if cmd := c.shorten(text); cmd != "" {
			cmds = append(cmds, cmd)
		}
	}
	return cmds
}

// shorten folds a command onto one line. How much of it fits is the renderer's call, not this one's.
func (c *Codex) shorten(cmd string) string {
	return clampRunes(flattenLines(cmd))
}

// rolloutTitle reduces a reasoning record to its headline: the first line, with the bold markers codex
// wraps it in removed. Only the first line, because some codex versions append a whole paragraph after
// the title and forwarding it would reintroduce the flood the rollout is read to avoid.
func (c *Codex) rolloutTitle(text string) string {
	title, _, _ := strings.Cut(strings.TrimSpace(text), "\n")
	return clampRunes(strings.TrimSpace(strings.Trim(strings.TrimSpace(title), "*")))
}

// commandRefused reports whether the finished rollout shows codex's sandbox refusing to start a command.
// The text is looked for anywhere in a tool's output, because the agent's own snippet decides what shape
// a result is printed in. Only outputs count, since the prompt and the agent's prose can quote it.
func (c *Codex) commandRefused(sessionID string) bool {
	path := c.rolloutPath(sessionID)
	if path == "" {
		return false
	}
	data, err := os.ReadFile(path) //nolint:gosec // path comes from a glob under the user's own codex home
	if err != nil {
		return false
	}
	for line := range bytes.Lines(data) {
		var ev rolloutEvent
		if err := json.Unmarshal(line, &ev); err != nil || ev.Type != "response_item" {
			continue
		}
		var p rolloutPayload
		if err := json.Unmarshal(ev.Payload, &p); err != nil {
			continue
		}
		output := p.Type == "function_call_output" || p.Type == "custom_tool_call_output"
		if output && bytes.Contains(p.Output, []byte(sandboxRefusal)) {
			return true
		}
	}
	return false
}
