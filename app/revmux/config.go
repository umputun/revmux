package main

import (
	_ "embed"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"os"
	"path/filepath"
	"reflect"
	"slices"
	"strings"
	"time"

	"github.com/jessevdk/go-flags"

	"github.com/umputun/revmux/app/executor"
	"github.com/umputun/revmux/app/prompt"
	"github.com/umputun/revmux/app/task"
)

// defaultConfig is the commented-out INI template --init materializes. It lives in package main rather
// than under app/prompt/defaults because it is settings, not prompt content.
//
//go:embed defaults/config
var defaultConfig []byte

// placeholderNone is what an absent optional context file expands to. A path that does not exist would
// leave an agent unable to tell absence from a broken run.
const placeholderNone = "none provided"

// the precedence layer that supplied a knob's final value, as reported by knobOrigins.
const (
	originFlag    = "flag"
	originProject = "project"
	originUser    = "user"
	originDefault = "default"
)

const (
	projectDirName = ".revmux"
	configFileName = "config"
)

// quietIdleTimeout is the idle timeout agy and opencode run under when none was set. Neither streams
// anything while it thinks, and a thinking step on gemini-4-neon-high was measured at 125s against the
// 2m default.
const quietIdleTimeout = 5 * time.Minute

// options is the full CLI surface. Only the runtime knobs carry an ini-name; everything shaping a
// review lives in the prompt tree, and the meta flags make no sense in a config file.
type options struct {
	Task           string   `long:"task" no-ini:"true" description:"name of the task directory holding the review context"`
	Run            string   `long:"run" no-ini:"true" description:"name for this round of the review"`
	Lenses         []string `long:"lenses" no-ini:"true" description:"lens set replacing the profile roster"`
	WorkDir        string   `long:"workdir" no-ini:"true" description:"directory the review subprocesses run in"`
	MinConfidence  int      `long:"min-confidence" no-ini:"true" default:"0" description:"drop findings below this confidence"`
	NoSynthesis    bool     `long:"no-synthesis" no-ini:"true" description:"skip the synthesis stage"`
	NoVerify       bool     `long:"no-verify" no-ini:"true" description:"skip the verification stage"`
	NoTUI          bool     `long:"no-tui" no-ini:"true" description:"disable the terminal UI"`
	Markdown       bool     `long:"markdown" no-ini:"true" description:"write the report as markdown instead of JSON"`
	PreserveAPIKey bool     `long:"preserve-anthropic-api-key" no-ini:"true" description:"pass ANTHROPIC_API_KEY to the model CLIs"`

	IdleTimeout   time.Duration `long:"idle-timeout" ini-name:"idle-timeout" default:"2m" description:"kill and retry an agent after this long with no output"`
	HardTimeout   time.Duration `long:"hard-timeout" ini-name:"hard-timeout" default:"20m" description:"kill an agent after this long, per attempt"`
	StaggerDelay  time.Duration `long:"stagger-delay" ini-name:"stagger-delay" default:"30s" description:"how long to wait for the first agent before releasing the rest"`
	MaxParallel   int           `long:"max-parallel" ini-name:"max-parallel" default:"6" description:"how many agents run at once"`
	VerifyGroups  int           `long:"verify-groups" ini-name:"verify-groups" default:"6" description:"cap on the number of verifier groups"`
	VerifyGroupBy string        `long:"verify-group-by" ini-name:"verify-group-by" choice:"dir" choice:"source" default:"dir" description:"key verifier groups by directory or by the agent that raised the finding"`
	TasksDir      string        `long:"tasks-dir" ini-name:"tasks-dir" default:"./.revmux/tasks" description:"root directory holding task directories"`
	AutoExit      time.Duration `long:"auto-exit" ini-name:"auto-exit" default:"0s" description:"close the terminal UI this long after the report arrives; 0 never closes it"`
	WebIdle       time.Duration `long:"web-idle" ini-name:"web-idle" default:"5m" description:"stop the web viewer this long after the review ended with no page open"`
	Profile       string        `long:"profile" ini-name:"profile" default:"comprehensive" description:"profile naming the roster to run"`
	CodexSandbox  string        `long:"codex-sandbox" ini-name:"codex-sandbox" choice:"read-only" choice:"workspace-write" choice:"danger-full-access" default:"read-only" description:"sandbox codex agents run their commands under"`
	ClaudeTools   string        `long:"claude-tools" ini-name:"claude-tools" default:"Bash,Read,Grep,Glob,WebFetch,WebSearch" description:"comma-separated tools claude agents may call"`

	ConfigDir    string `long:"config-dir" no-ini:"true" description:"directory holding the config file and the prompt tree"`
	Init         bool   `long:"init" no-ini:"true" description:"materialize the resolved prompt tree and a config template into ./.revmux/"`
	DumpDefaults string `long:"dump-defaults" no-ini:"true" description:"extract the embedded prompt tree into a directory"`
	Version      bool   `long:"version" no-ini:"true" description:"show version and exit"`

	Config  configCmd  `command:"config" description:"print the resolved configuration as JSON"`
	New     newCmd     `command:"new" description:"create a task round and print the paths its context goes in"`
	InitCmd initCmd    `command:"init" description:"materialize the resolved prompt tree and a config template into ./.revmux/"`
	Stats   statsCmd   `command:"stats" description:"print what past rounds produced, per agent and per lens, as JSON"`
	Cleanup cleanupCmd `command:"cleanup" description:"remove the task named by --task, with every round it holds"`
	Web     webCmd     `command:"web" description:"serve one round as a local web page"`
	Attach  attachCmd  `command:"attach" description:"show one round in the terminal UI, running or finished"`

	layers      configLayers
	knobOrigins map[string]string
	claudeTools []string // --claude-tools after every layer, parsed once in parseArgs
	showConfig  bool
	showNew     bool
	showInit    bool
	showStats   bool
	showCleanup bool
	showWeb     bool
	showAttach  bool
}

// configLayers are the two on-disk roots searched ahead of the embedded defaults, resolved once during
// parsing so the INI load and the prompt tree can never disagree about where they are.
type configLayers struct {
	project string // ./.revmux, empty when it is absent or collapsed into the user layer
	user    string // --config-dir, or ~/.config/revmux
}

// reviewContext is one task directory, fully resolved. Every field is an absolute path. Prompt
// composition carries paths without opening context files; the TUI and the web viewer read a bounded
// snapshot of InputDir for display.
type reviewContext struct {
	TaskDir  string
	InputDir string
	Scope    string
	Goal     string
	Profile  string
	Context  string
	WorkDir  string

	// set only when the round carries no non-empty profile of its own and the project layer has one.
	// Profile then names this run's snapshot rather than a path outside the round, so the archive
	// stays self-contained when the project file later changes. The web viewer sets both to that
	// snapshot.
	ProfileSource string
}

// parseArgs parses the command line, then layers the project and user INI files underneath it, and
// records which layer supplied each knob.
func parseArgs(args []string) (options, error) {
	var o options
	p := flags.NewParser(&o, flags.HelpFlag|flags.PassDoubleDash)
	p.SubcommandsOptional = true // a plain `revmux --task pr-123` carries no command word
	// the back-pointers are only how each Execute records the selection during this parse
	o.Config.opts, o.New.opts, o.InitCmd.opts, o.Stats.opts, o.Cleanup.opts, o.Web.opts, o.Attach.opts = &o, &o, &o, &o, &o, &o, &o
	rest, err := p.ParseArgs(args)
	if err != nil {
		return o, fmt.Errorf("parse arguments: %w", err)
	}
	// with subcommands optional, go-flags returns a mistyped command here instead of refusing it
	if len(rest) > 0 {
		return o, fmt.Errorf("unexpected argument %q", rest[0])
	}
	o.Lenses = splitList(o.Lenses)

	layers, err := resolveLayers(o.ConfigDir)
	if err != nil {
		return o, err
	}
	o.layers = layers

	origins := map[string]string{}
	for _, name := range knobNames() {
		// an explicitly passed flag is the one thing that reaches Set without setDefault, so it is
		// the only case IsSet distinguishes once ParseArgs has applied every struct default
		if opt := p.FindOptionByLongName(name); opt != nil && opt.IsSet() && !opt.IsSetDefault() {
			origins[name] = originFlag
		}
	}

	for _, l := range []struct{ name, dir string }{{originProject, layers.project}, {originUser, layers.user}} {
		if l.dir == "" {
			continue
		}
		if err := loadIni(p, filepath.Join(l.dir, configFileName), l.name, origins); err != nil {
			return o, err
		}
	}

	for _, name := range knobNames() {
		if _, ok := origins[name]; !ok {
			origins[name] = originDefault
		}
	}
	o.knobOrigins = origins

	// only the winning value is checked: a bad value in a layer the winner overrides is never read
	tools, toolsErr := parseClaudeTools(o.ClaudeTools)
	if toolsErr != nil {
		switch origins["claude-tools"] {
		case originProject:
			return o, fmt.Errorf("parse %s: %w", filepath.Join(layers.project, configFileName), toolsErr)
		case originUser:
			return o, fmt.Errorf("parse %s: %w", filepath.Join(layers.user, configFileName), toolsErr)
		}
		return o, toolsErr
	}
	o.claudeTools, o.ClaudeTools = tools, strings.Join(tools, ",")
	return o, nil
}

// loadIni layers one config file under everything already set and attributes its keys to that layer.
// Both INI layers parse as defaults: without that, go-flags calls Set and every value in the file
// overwrites the command line, inverting the precedence silently.
func loadIni(p *flags.Parser, file, layer string, origins map[string]string) error {
	keys, err := iniKeys(file)
	if err != nil {
		return err
	}
	if len(keys) == 0 {
		return nil
	}

	ini := flags.NewIniParser(p)
	ini.ParseAsDefaults = true
	if err := ini.ParseFile(file); err != nil {
		return fmt.Errorf("parse %s: %w", file, err)
	}

	// first writer wins, so a key already claimed by the command line or the project layer stays there
	for _, k := range keys {
		if _, claimed := origins[k]; !claimed {
			origins[k] = layer
		}
	}
	return nil
}

// iniKeys reports the keys an INI file actually sets, lowercased. It is the only sound way to tell the
// project layer from the user layer: both route through setDefault and leave the same flags behind.
// A missing file has no keys and is not an error.
func iniKeys(file string) ([]string, error) {
	data, err := os.ReadFile(file) //nolint:gosec // the path is the operator's own config location
	if errors.Is(err, fs.ErrNotExist) {
		return nil, nil
	}
	if err != nil {
		return nil, fmt.Errorf("read %s: %w", file, err)
	}
	return iniKeysFrom(data), nil
}

// iniKeysFrom is the parse alone, over bytes the caller has already read. `revmux init` reads its config
// through the destination root rather than by path, so the two callers differ in how the bytes are
// obtained and not at all in what counts as a set key.
func iniKeysFrom(data []byte) []string {
	var keys []string
	for line := range strings.Lines(string(data)) {
		line = strings.TrimSpace(line)
		if line == "" || strings.HasPrefix(line, "#") || strings.HasPrefix(line, ";") || strings.HasPrefix(line, "[") {
			continue
		}
		if k, _, ok := strings.Cut(line, "="); ok {
			keys = append(keys, strings.ToLower(strings.TrimSpace(k)))
		}
	}
	return keys
}

// knobNames lists the INI-backed settings, in struct order. The config key is the long flag name, so a
// reader of --help can guess it.
func knobNames() []string {
	t := reflect.TypeFor[options]()
	out := make([]string, 0, t.NumField())
	for f := range t.Fields() {
		if f.Tag.Get("no-ini") != "" || f.Tag.Get("long") == "" {
			continue
		}
		out = append(out, f.Tag.Get("long"))
	}
	return out
}

// projectDir is ./.revmux resolved against the process working directory — the only directory revmux
// materializes into, and the same one resolveLayers picks up as the project layer. Both readings of
// "where the project directory is" come from here, since two of them can disagree.
func projectDir() (string, error) {
	dir, err := filepath.Abs(projectDirName)
	if err != nil {
		return "", fmt.Errorf("resolve project config dir: %w", err)
	}
	return dir, nil
}

// resolveLayers locates the two on-disk config roots. The project layer is auto-detected in the process
// working directory and simply absent when the directory is not there.
func resolveLayers(configDir string) (configLayers, error) {
	user := configDir
	if user == "" {
		home, err := os.UserHomeDir()
		if err != nil {
			return configLayers{}, fmt.Errorf("locate home directory: %w", err)
		}
		user = filepath.Join(home, ".config", "revmux")
	}
	user, err := filepath.Abs(user)
	if err != nil {
		return configLayers{}, fmt.Errorf("resolve config dir %q: %w", configDir, err)
	}

	project, err := projectDir()
	if err != nil {
		return configLayers{}, err
	}
	if fi, statErr := os.Stat(project); statErr != nil || !fi.IsDir() {
		project = ""
	}
	if project != "" && sameDir(project, user) {
		project = "" // one directory loaded as two layers would make the layer origins wrong
	}
	return configLayers{project: project, user: user}, nil
}

// sameDir compares two directories after evaluating symlinks, since a temp dir under /var is really
// /private/var on macOS and a lexical compare misses the collision in exactly the tests that catch it.
func sameDir(a, b string) bool {
	ra, err := filepath.EvalSymlinks(a)
	if err != nil {
		ra = a
	}
	rb, err := filepath.EvalSymlinks(b)
	if err != nil {
		rb = b
	}
	return ra == rb
}

// splitList flattens a repeated flag that also accepts a comma-separated value.
func splitList(in []string) []string {
	var out []string
	for _, v := range in {
		for part := range strings.SplitSeq(v, ",") {
			if part = strings.TrimSpace(part); part != "" {
				out = append(out, part)
			}
		}
	}
	return out
}

// promptOpts hands the resolved layers to the prompt tree, so config and prompts are searched in the
// same two places.
func (o options) promptOpts() prompt.LoadOpts {
	return prompt.LoadOpts{ProjectDir: o.layers.project, UserDir: o.layers.user}
}

// executorOpts takes the resolved context rather than the raw flag so the directory an agent is told to
// review is the one its process actually runs in.
func (o options) executorOpts(rc reviewContext, clk executor.Clock) executor.Opts {
	return executor.Opts{
		IdleTimeout:    o.IdleTimeout,
		HardTimeout:    o.HardTimeout,
		CodexSandbox:   o.CodexSandbox,
		ClaudeTools:    o.claudeTools,
		WorkDir:        rc.WorkDir,
		PreserveAPIKey: o.PreserveAPIKey,
		Clock:          clk,
	}
}

// quietOpts raises the idle timeout to quietIdleTimeout when no flag or config file set one: an agy or
// opencode thinking step writes nothing until it is done, and on a high-effort model it outlasts the
// default.
// Claude and codex keep the default, so a hang in either is still caught at it.
func (o options) quietOpts(eo executor.Opts) executor.Opts {
	if o.knobOrigins["idle-timeout"] == originDefault {
		eo.IdleTimeout = quietIdleTimeout
	}
	return eo
}

// promptSet loads the prompt tree and confirms the selected profile resolves.
func (o options) promptSet() (*prompt.Set, error) {
	set, err := prompt.Load(o.promptOpts())
	if err != nil {
		return nil, fmt.Errorf("load prompts: %w", err)
	}
	if _, err := set.Profile(o.Profile); err != nil {
		return nil, fmt.Errorf("resolve profile: %w", err)
	}
	return set, nil
}

// resolveContext stats the round's input/ and returns its absolute paths. Nothing here opens a file, so
// a large scope can never reach a prompt. TaskDir stays the *task* directory even though every context
// file sits two levels below it: archive.History enumerates rounds from it, and pointing it at the round
// finds none and drops the prior-round block from every prompt without an error.
func (o options) resolveContext() (reviewContext, error) {
	if err := o.checkNames(); err != nil {
		return reviewContext{}, err
	}
	dir, err := o.taskDir()
	if err != nil {
		return reviewContext{}, err
	}
	if roundErr := o.checkRound(filepath.Join(dir, o.Run)); roundErr != nil {
		return reviewContext{}, roundErr
	}

	input := filepath.Join(dir, o.Run, task.InputDir)
	rc := reviewContext{TaskDir: dir, InputDir: input}
	if rc.Scope, err = o.contextFile(filepath.Join(input, task.ScopeFile)); err != nil {
		return reviewContext{}, err
	}
	if rc.Scope == "" {
		return reviewContext{}, fmt.Errorf("%s is required and must not be empty", filepath.Join(input, task.ScopeFile))
	}
	if rc.Goal, err = o.contextFile(filepath.Join(input, task.GoalFile)); err != nil {
		return reviewContext{}, err
	}
	if rc.Profile, err = o.contextFile(filepath.Join(input, task.ProfileFile)); err != nil {
		return reviewContext{}, err
	}
	if rc.Profile == "" {
		if rc.ProfileSource, err = o.projectProfile(); err != nil {
			return reviewContext{}, err
		}
		if rc.ProfileSource != "" {
			rc.Profile = filepath.Join(dir, o.Run, task.ProfileSnapshotFile)
		}
	}
	if rc.Context, err = o.contextDir(filepath.Join(input, task.ContextDir)); err != nil {
		return reviewContext{}, err
	}
	if rc.WorkDir, err = o.workDir(); err != nil {
		return reviewContext{}, err
	}
	return rc, nil
}

// viewContext names the files of a round someone wants to look at, whether or not a review could run on
// them. Scope is set even when the file is missing, so the reader is told. An inherited profile is the
// round's own snapshot, since the project file may have changed after the review.
func (o options) viewContext() (reviewContext, error) {
	if err := o.checkNames(); err != nil {
		return reviewContext{}, err
	}
	dir, err := o.taskDir()
	if err != nil {
		return reviewContext{}, err
	}
	round := filepath.Join(dir, o.Run)
	if roundErr := o.checkRound(round); roundErr != nil {
		return reviewContext{}, roundErr
	}

	input := filepath.Join(round, task.InputDir)
	rc := reviewContext{TaskDir: dir, InputDir: input, Scope: filepath.Join(input, task.ScopeFile)}
	snapshot := filepath.Join(round, task.ProfileSnapshotFile)
	if _, statErr := os.Lstat(snapshot); statErr == nil {
		rc.Profile, rc.ProfileSource = snapshot, snapshot
	}
	context := filepath.Join(input, task.ContextDir)
	if _, statErr := os.Lstat(context); !errors.Is(statErr, fs.ErrNotExist) {
		rc.Context = context
	}
	return rc, nil
}

// projectProfile is ./.revmux/profile.md, the repo-wide calibration a round with no non-empty profile
// inherits. It keys on projectDir rather than on layers.project, which the --config-dir ./.revmux
// collapse empties for provenance reasons while the file itself stays exactly where it was — reading
// the layer there would make the fallback vanish under one invocation and nothing would say so.
// Absent and empty both mean no project profile, the same rule contextFile applies inside a round.
func (o options) projectProfile() (string, error) {
	dir, err := projectDir()
	if err != nil {
		return "", err
	}
	return o.contextFile(filepath.Join(dir, task.ProfileFile))
}

// taskDir joins the task name onto the tasks root and verifies the result stays inside it. Containment is
// re-checked on the resolved path because a symlink inside the root defeats the lexical test, and
// task.CheckContained is the single definition of that check — app/task applies the same one to what
// `revmux new` writes.
func (o options) taskDir() (string, error) {
	root, err := filepath.Abs(o.TasksDir)
	if err != nil {
		return "", fmt.Errorf("resolve tasks dir %q: %w", o.TasksDir, err)
	}
	dir := filepath.Join(root, o.Task)

	fi, err := os.Stat(dir)
	if err != nil {
		return "", fmt.Errorf("task directory %s: %w", dir, err)
	}
	if !fi.IsDir() {
		return "", fmt.Errorf("task directory %s is not a directory", dir)
	}
	if err := task.CheckContained(root, dir); err != nil {
		return "", fmt.Errorf("task directory: %w", err)
	}
	return dir, nil
}

// checkRound refuses a round the caller never created, naming the call that creates one. Without it a
// missing round is reported as a missing scope.md, which names a path inside a directory that is not
// there — archive.New has the right message and never runs, since resolveContext fails first.
func (o options) checkRound(dir string) error {
	fi, err := os.Stat(dir)
	if errors.Is(err, fs.ErrNotExist) {
		return fmt.Errorf("round %s is not there: this round's review context lives in %s, so create it with "+
			"`revmux new --task %s --run %s` and fill it", dir, filepath.Join(dir, task.InputDir), o.Task, o.Run)
	}
	if err != nil {
		return fmt.Errorf("stat %s: %w", dir, err)
	}
	if !fi.IsDir() {
		return fmt.Errorf("round %s is not a directory", dir)
	}
	return nil
}

// contextFile returns the path of a context file, an empty string when it is absent or empty, and an
// error when it exists as something other than a file.
func (o options) contextFile(path string) (string, error) {
	fi, err := os.Stat(path)
	if errors.Is(err, fs.ErrNotExist) {
		return "", nil
	}
	if err != nil {
		return "", fmt.Errorf("stat %s: %w", path, err)
	}
	if fi.IsDir() {
		return "", fmt.Errorf("%s is a directory, want a file", path)
	}
	if fi.Size() == 0 {
		return "", nil
	}
	return path, nil
}

// contextDir returns the path of the context directory, or an empty string when it is absent or holds
// nothing — a path to an empty directory tells an agent less than the placeholder does.
func (o options) contextDir(path string) (string, error) {
	fi, err := os.Stat(path)
	if errors.Is(err, fs.ErrNotExist) {
		return "", nil
	}
	if err != nil {
		return "", fmt.Errorf("stat %s: %w", path, err)
	}
	if !fi.IsDir() {
		return "", fmt.Errorf("%s is a file, want a directory", path)
	}
	entries, err := os.ReadDir(path)
	if err != nil {
		return "", fmt.Errorf("read %s: %w", path, err)
	}
	if len(entries) == 0 {
		return "", nil
	}
	return path, nil
}

// workDir resolves --workdir, defaulting to the process working directory.
func (o options) workDir() (string, error) {
	if o.WorkDir == "" {
		dir, err := os.Getwd()
		if err != nil {
			return "", fmt.Errorf("resolve working directory: %w", err)
		}
		return dir, nil
	}
	dir, err := filepath.Abs(o.WorkDir)
	if err != nil {
		return "", fmt.Errorf("resolve workdir %q: %w", o.WorkDir, err)
	}
	fi, err := os.Stat(dir)
	if err != nil {
		return "", fmt.Errorf("workdir %s: %w", dir, err)
	}
	if !fi.IsDir() {
		return "", fmt.Errorf("workdir %s is not a directory", dir)
	}
	return dir, nil
}

// claudeToolSet is the closed vocabulary of --claude-tools. Edit, Write and Task stay out: a reviewer
// that can change the tree or fan out on its own breaks what the review stands for.
var claudeToolSet = []string{"Bash", "Read", "Grep", "Glob", "WebFetch", "WebSearch"}

// parseClaudeTools parses --claude-tools into a list with no duplicates. An unknown name is an error
// rather than a pass-through, so a typo cannot silently leave a reviewer with fewer tools than intended.
// An explicit blank is an error too: it would otherwise fall back to the full list and widen a narrower
// layer below it. Omission never reaches here blank, the flag default fills it.
func parseClaudeTools(val string) ([]string, error) {
	if strings.TrimSpace(val) == "" {
		return nil, errors.New("--claude-tools is set but empty, omit it for the default list")
	}
	var out []string
	for part := range strings.SplitSeq(val, ",") {
		part = strings.TrimSpace(part)
		if part == "" {
			return nil, fmt.Errorf("--claude-tools %q: empty name in the list", val)
		}
		if !slices.Contains(claudeToolSet, part) {
			return nil, fmt.Errorf("--claude-tools: unknown tool %q, want some of %s", part, strings.Join(claudeToolSet, ","))
		}
		if !slices.Contains(out, part) {
			out = append(out, part)
		}
	}
	if !slices.Contains(out, "Read") {
		return nil, fmt.Errorf("--claude-tools %q: a reviewer needs at least Read", val)
	}
	return out, nil
}

// checkNames rejects a task or run name before it is joined into any path, through task.CheckName, the
// single definition of that rule. An omitted --run has no default: the round is where the caller's own
// review context lives, so revmux cannot name one he has not filled.
func (o options) checkNames() error {
	if err := task.CheckName("--task", o.Task); err != nil {
		return fmt.Errorf("task directory name: %w", err)
	}
	if o.Run == "" {
		return fmt.Errorf("--run is empty: this round's review context lives in it, so create one with "+
			"`revmux new --task %s --run <round>` and fill its %s/", o.Task, task.InputDir)
	}
	if err := task.CheckRoundName("--run", o.Run); err != nil {
		return fmt.Errorf("round directory name: %w", err)
	}
	return nil
}

// initConfig materializes the commented-out template under ./.revmux/, leaving a customized file alone,
// and returns the config path. It reads and writes through tw, the handle the prompt tree is
// materialized with, which is what makes ./.revmux/ the one place init writes rather than the one it
// names: by path, a dangling `config -> ../../elsewhere` created the target outside the project.
func (o options) initConfig(tw *treeWriter, w io.Writer) (string, error) {
	path := tw.dest(configFileName)
	data, err := tw.read(configFileName)
	if err != nil {
		return "", err
	}
	if len(iniKeysFrom(data)) > 0 {
		_, _ = fmt.Fprintf(w, "%s is customized, left unchanged\n", path)
		return path, nil
	}
	if err := tw.replace(configFileName, defaultConfig); err != nil {
		return "", err
	}
	_, _ = fmt.Fprintf(w, "wrote %s\n", path)
	return path, nil
}

// dumpDefaults extracts the embedded prompt tree, skipping every file already present. It writes through
// the same treeWriter `revmux init` does; what differs is the layer read — the embedded bytes here, the
// resolved ones there.
func (o options) dumpDefaults(w io.Writer) error {
	tw, err := newTreeWriter(o.DumpDefaults)
	if err != nil {
		return fmt.Errorf("dump defaults to %s: %w", o.DumpDefaults, err)
	}
	defer tw.close() //nolint:errcheck // nothing is written after this point

	tree := prompt.Defaults()
	err = fs.WalkDir(tree, ".", func(p string, d fs.DirEntry, err error) error {
		if err != nil || d.IsDir() {
			return err
		}
		data, err := fs.ReadFile(tree, p)
		if err != nil {
			return fmt.Errorf("read embedded %s: %w", p, err)
		}
		created, err := tw.write(p, data)
		if err != nil {
			return err
		}
		if !created {
			_, _ = fmt.Fprintf(w, "%s already present, left unchanged\n", tw.dest(p))
			return nil
		}
		_, _ = fmt.Fprintf(w, "wrote %s\n", tw.dest(p))
		return nil
	})
	if err != nil {
		return fmt.Errorf("dump defaults to %s: %w", o.DumpDefaults, err)
	}
	return nil
}

// vars assembles the substitution map. Every value is an absolute path, and anything absent carries the
// placeholder rather than a path that does not exist.
func (rc reviewContext) vars() prompt.Vars {
	v := prompt.Vars{
		"SCOPE":   rc.Scope,
		"GOAL":    rc.Goal,
		"PROFILE": rc.Profile,
		"CONTEXT": rc.Context,
		"WORKDIR": rc.WorkDir,
	}
	for name, val := range v {
		if val == "" {
			v[name] = placeholderNone
		}
	}
	return v
}
