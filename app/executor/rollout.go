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
}

// cmdPattern digs the command out of a custom_tool_call's input, which is a JavaScript snippet rather
// than JSON — codex writes `tools.exec_command({cmd:"..."})` there instead of arguments.
var cmdPattern = regexp.MustCompile(`"?\bcmd"?\s*:\s*"((?:[^"\\]|\\.)*)"`)

// sandboxRefusal is what macOS prints in place of a command's output when codex's sandbox cannot start it,
// which happens when codex already runs inside another sandbox.
const sandboxRefusal = "sandbox-exec: sandbox_apply: Operation not permitted"

// execTools run a shell command and carry it in the payload, so the name alone reports nothing a reader
// can act on. A call under one of these whose command cannot be recovered is dropped: codex composes some
// multi-command snippets as a JS array with no `cmd` key, and those left a bare "exec" in the activity
// column for minutes. Every other tool keeps the name fallback. Liveness does not ride on this.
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
	var (
		path   string
		offset int64
	)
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
					c.readRollout(path, 0, sink)
				}
				return
			case <-time.After(rolloutPollInterval):
				continue
			}
		}

		// liveness is the file advancing, not a record that happens to render: touching from the sink
		// ties the watchdog to the display filter, and several record kinds move the file without
		// producing an event at all
		next := c.readRollout(path, offset, sink)
		if next != offset && touch != nil {
			touch()
		}
		offset = next

		select {
		case <-ctx.Done():
			// one last pass so the final records are not lost. It emits but does not touch, and it does
			// not have to: the caller withdraws the touch before canceling, because the pass at the top
			// of this loop has the same window and a comment here would cover neither.
			c.readRollout(path, offset, sink)
			return
		case <-time.After(rolloutPollInterval):
		}
	}
}

// readRollout consumes whatever has been appended since offset and returns the new offset. A partial
// last line is left for the next pass rather than parsed half-written.
func (c *Codex) readRollout(path string, offset int64, sink EventSink) int64 {
	f, err := os.Open(path) //nolint:gosec // path comes from a glob under the user's own codex home
	if err != nil {
		return offset
	}
	defer func() { _ = f.Close() }() // read-only, nothing to salvage from a failed close

	if _, err = f.Seek(offset, 0); err != nil {
		return offset
	}

	// ReadBytes rather than a Scanner, and that is the whole point of this loop: a Scanner cannot say
	// whether its token ended with the delimiter, so counting len+1 charges a byte that does not exist
	// yet for a partial final record — losing that record and skipping the completed one when it lands
	r := bufio.NewReader(f)
	var read int64
	for {
		line, err := r.ReadBytes('\n')
		if err != nil {
			break // a partial trailing line: not counted, not parsed, retried whole on the next pass
		}
		read += int64(len(line))
		for _, ev := range c.rolloutLine(line) {
			c.emit(sink, ev)
		}
	}
	return offset + read
}

// rolloutLine turns one rollout record into events, or none when it carries nothing worth showing. Only a
// batch, which codex composes as one tool call running several commands, yields more than one.
// Reasoning summaries are activity — codex titles each step, the closest thing it has to the prose
// claude streams — and tool calls are progress, matching claude, so one throttle governs both.
func (c *Codex) rolloutLine(line []byte) []Event {
	var ev rolloutEvent
	if err := json.Unmarshal(line, &ev); err != nil {
		return nil
	}
	var p rolloutPayload
	if err := json.Unmarshal(ev.Payload, &p); err != nil {
		return nil
	}

	switch {
	// only response_item/reasoning, never event_msg/agent_reasoning. Codex writes BOTH for every
	// reasoning step — the capture this was built from held eight of each — so handling the two would
	// report every step twice, which is exactly what it did before this case was narrowed.
	case ev.Type == "response_item" && p.Type == "reasoning":
		for _, s := range p.Summary {
			if text := c.rolloutTitle(s.Text); text != "" {
				return []Event{{Kind: EventActivity, Text: text}}
			}
		}
	case ev.Type == "response_item" && (p.Type == "function_call" || p.Type == "custom_tool_call"):
		if p.Name == "" {
			return nil
		}
		if cmds := c.rolloutCmds(p); len(cmds) > 0 {
			evs := make([]Event, 0, len(cmds))
			for _, cmd := range cmds {
				evs = append(evs, Event{Kind: EventProgress, Text: cmd})
			}
			return evs
		}
		if _, shell := execTools[p.Name]; shell {
			return nil
		}
		return []Event{{Kind: EventProgress, Text: p.Name}}
	}
	return nil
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
		if cmd := c.shorten(m[1]); cmd != "" {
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
