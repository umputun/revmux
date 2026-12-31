package web

import (
	"encoding/json"
	"fmt"
	"hash/fnv"
	"html/template"
	"slices"
	"strconv"
	"strings"
	"time"

	"github.com/umputun/revmux/app/archive"
	"github.com/umputun/revmux/app/finding"
)

// quietAfter is how long a running agent goes without an event before its row says so. It marks silence
// and not a stall, which only the review's own watchdog decides.
const quietAfter = 20 * time.Second

// view is what one answer shows. List and Docs are nil in a poll whose page has them already.
type view struct {
	Task, Run string
	Status    string // how long it runs or ran
	Headline  string // where the review is, in one sentence
	State     archive.RoundState
	Errors    []string

	Base string
	Swap bool // the parts replace those of a page already open

	List    *list
	Live    []row // the rows whose words and clock change while the list stays the same
	Entries []entry
	Docs    []document

	Poll  string
	Every int64
}

// list is the part of the page a reader reads in: who works on the review and the findings. Its fingerprint
// leaves the live words and clocks out, so an open finding is drawn again only when something about the
// findings changed.
type list struct {
	Styles template.CSS
	Past   string // sums up PastRows, which fold under it
	Rows   []row
	Title  string
	Note   string
	Groups []group
	Aside  []item

	PastRows []row
}

// live returns the rows that change while the list stays the same.
func (l *list) live() []row {
	out := []row{}
	for _, r := range l.Rows {
		if !r.Finished {
			out = append(out, r)
		}
	}
	for _, g := range l.Groups {
		if g.Check != nil && !g.Check.Finished {
			out = append(out, *g.Check)
		}
	}
	return out
}

// group is the findings one check judges, or all of them when Check is nil.
type group struct {
	Check *row
	Items []item
}

// row is one agent: what it does now, or what came of it.
type row struct {
	ID, Name, Class string
	Finished        bool

	// these change from second to second, so the fingerprint of the list goes without them
	State   string `json:"-"`
	Time    string `json:"-"`
	Said    string `json:"-"`
	Command string `json:"-"`
	Quiet   string `json:"-"`
}

type item struct {
	finding.Finding
	ID      string
	Preview string // shown while the item is closed
	Result  string // what the check made of it, or where that stands
	Holds   bool
	Sources []source
	Body    template.HTML
	Fix     template.HTML
	Reason  template.HTML
}

type source struct{ Name, Class string }

type document struct {
	ID, Label, Path, Notice, Text string
	HTML                          template.HTML
}

// stageTitle is the reader's words for a pipeline stage.
func stageTitle(name string) string {
	switch name {
	case stageFind:
		return "looking for problems"
	case stageSynthesis:
		return "merging what the reviewers found"
	case stageVerify:
		return "checking each finding against the code"
	}
	return name
}

// fingerprint tells whether a page has this content already.
func fingerprint(v any) string {
	h := fnv.New64a()
	_ = json.NewEncoder(h).Encode(v) // plain data into a hash, neither can fail
	return strconv.FormatUint(h.Sum64(), 36)
}

// phase is the stage the review is in, empty before the first one.
func (r *run) phase() string {
	if len(r.stages) == 0 {
		return ""
	}
	return r.stages[len(r.stages)-1].name
}

// steps is how many stages this review has, zero when no launch record says so.
func (r *run) steps() int {
	if r.launch == nil {
		return 0
	}
	n := 1
	for _, st := range r.launch.Stages {
		if !st.Skipped {
			n++
		}
	}
	return n
}

// ahead reports whether the launch record has a stage that has not started yet.
func (r *run) ahead(name string) bool {
	if r.launch == nil || slices.ContainsFunc(r.stages, func(st stage) bool { return st.name == name }) {
		return false
	}
	for _, st := range r.launch.Stages {
		if st.Name == name {
			return !st.Skipped
		}
	}
	return false
}

// progress is the headline of a running review.
func (r *run) progress() string {
	if len(r.stages) == 0 {
		return "The review is starting."
	}
	step := "Step " + strconv.Itoa(len(r.stages))
	if total := r.steps(); total >= len(r.stages) {
		step += " of " + strconv.Itoa(total)
	}
	out := step + ", " + stageTitle(r.phase()) + "."
	switch r.phase() {
	case stageFind:
		total, done, failed := 0, 0, 0
		for _, a := range r.agents {
			total++
			switch a.state {
			case agentDone:
				done++
			case agentDegraded:
				failed++
			}
		}
		if done+failed > 0 {
			out += fmt.Sprintf(" %d of %s finished", done, plural(total, "reviewer"))
			if failed > 0 {
				out += fmt.Sprintf(", %d failed", failed)
			}
			out += "."
		}
	case stageVerify:
		if taken, judged, failed := r.checks(); len(taken) > 0 {
			out += fmt.Sprintf(" %d of %s checked", judged, plural(len(r.found), "finding"))
			if failed > 0 {
				out += fmt.Sprintf(", %d could not be checked", failed)
			}
			out += "."
		}
	}
	return out
}

// checks lists the ids of the findings the verify groups have taken, and counts those judged and those a
// group gave back without a verdict. A finding whose group has not started is not listed, nor is any in a
// round recorded before the groups named their findings.
func (r *run) checks() (taken map[string]bool, judged, failed int) {
	taken = map[string]bool{}
	for _, a := range r.agents {
		for _, f := range a.checks {
			taken[f.ID] = true
			switch f.Verdict {
			case "":
			case finding.Unverified:
				failed++
			default:
				judged++
			}
		}
	}
	return taken, judged, failed
}

func (r *run) row(a *agent, now time.Time) row {
	out := row{ID: "row-" + strconv.Itoa(slices.Index(r.agents, a)), Name: a.label(), Class: a.class,
		Finished: a.finished() || r.over}
	out.State = a.state
	if r.over && !a.finished() {
		out.State = agentStopped
	}
	now = r.until(now)
	if !a.started.IsZero() {
		end := now
		if a.finished() {
			end = a.updated
		}
		out.Time = clock(end.Sub(a.started))
	}

	switch out.State {
	case agentWaiting:
		out.Said = "Waiting to start"
	case agentStopped:
		out.Said = "Stopped when the review ended"
	case agentDegraded:
		out.Said = "Failed: " + a.result
	case agentDone:
		out.Said = a.outcome()
	default:
		out.Said, out.Command = a.said, a.command
		if out.Said == "" {
			out.Said = "Started"
		}
		if silent := now.Sub(a.updated); silent >= quietAfter {
			out.Quiet = "Quiet for " + clock(silent)
		}
	}
	return out
}

func (a *agent) outcome() string {
	switch {
	case a.checker() && len(a.checks) == 0:
		return "Checked, " + a.result
	case a.checker():
		holds, failed := 0, 0
		for _, f := range a.checks {
			if held(f.Verdict) {
				holds++
			}
			if f.Verdict == finding.Unverified {
				failed++
			}
		}
		out := fmt.Sprintf("Checked, %d of %d confirmed", holds, len(a.checks))
		if failed > 0 {
			out += fmt.Sprintf(", %d could not be checked", failed)
		}
		return out
	case !a.rostered:
		return "Merged into " + strconv.Itoa(a.raised)
	case a.raised == 0:
		return "Found nothing"
	}
	return "Found " + strconv.Itoa(a.raised)
}

func (r *run) rows(stage int, now time.Time) []row {
	out := []row{}
	for _, a := range r.agents {
		if a.stage == stage {
			out = append(out, r.row(a, now))
		}
	}
	return out
}

// past sums up the stages that are over, and what the merge left once it is known.
func (r *run) past() string {
	total, raised := 0, 0
	for _, a := range r.agents {
		if a.stage == 0 {
			total++
			raised += a.raised
		}
	}
	out := plural(total, "reviewer") + " found " + strconv.Itoa(raised)
	if raised == 0 {
		out = plural(total, "reviewer") + " found nothing"
	}
	if len(r.stages) > 1 {
		out += " in " + clock(r.stages[1].at.Sub(r.stages[0].at))
	}
	if r.merged && raised > 0 {
		out += ", merged into " + strconv.Itoa(len(r.found))
	}
	return out
}

// styles is one rule per #RRGGBB color in use. Every value in it matched hexColor.
func (r *run) styles() template.CSS {
	var sb strings.Builder
	for _, a := range r.agents {
		if a.hex != "" {
			fmt.Fprintf(&sb, ".c-%[1]s{color:#%[1]s}", a.hex)
		}
	}
	return template.CSS(sb.String()) //nolint:gosec // six hex digits per rule, checked in add
}

// list builds the running review's list, and the one of a review that ended without a report that can be
// shown.
func (s *Server) list(now time.Time) (*list, error) {
	r := s.run
	out := &list{Styles: r.styles()}
	if len(r.stages) > 1 || r.over {
		out.Past, out.PastRows = r.past(), r.rows(0, now)
	} else {
		out.Rows = r.rows(0, now)
	}
	for i := 1; i < len(r.stages); i++ {
		if r.stages[i].name == stageVerify {
			continue // a check stands over its findings
		}
		if i < len(r.stages)-1 || r.over {
			out.PastRows = append(out.PastRows, r.rows(i, now)...)
			continue
		}
		out.Rows = append(out.Rows, r.rows(i, now)...)
	}

	taken, judged, failed := r.checks()
	var err error
	if out.Groups, err = s.groups(taken, now); err != nil {
		return nil, err
	}
	out.Title, out.Note = s.title(len(r.found)-judged-failed, len(taken) > 0)
	return out, nil
}

// groups puts each finding under the check that took it, in the order the checks started, and the rest
// after them.
func (s *Server) groups(taken map[string]bool, now time.Time) ([]group, error) {
	r := s.run
	checked, waits := "Being checked", "Waiting for its check"
	if r.over || len(taken) == 0 {
		checked, waits = "", ""
	}
	out := []group{}
	for _, a := range r.agents {
		if a.stage == 0 || r.stages[a.stage].name != stageVerify {
			continue
		}
		items, err := s.items(a.checks, checked)
		if err != nil {
			return nil, err
		}
		check := r.row(a, now)
		out = append(out, group{Check: &check, Items: items})
	}

	left := slices.DeleteFunc(slices.Clone(r.found), func(f finding.Finding) bool {
		return taken[f.ID]
	})
	items, err := s.items(left, waits)
	if err != nil {
		return nil, err
	}
	if r.phase() != stageVerify {
		for i := range items {
			items[i].Preview, _, _ = strings.Cut(items[i].Finding.Body, "\n")
		}
	}
	if len(items) > 0 {
		out = append(out, group{Items: items})
	}
	return out, nil
}

// title heads the findings of a review that has no report to show.
func (s *Server) title(open int, checking bool) (title, note string) {
	r := s.run
	n := len(r.found)
	switch {
	case s.state == archive.RoundPending:
		return "", ""
	case n == 0 && r.merged:
		return "No findings", "nothing is left after merging"
	case n == 0 && !r.over && len(r.stages) <= 1:
		return "No findings yet", "a reviewer hands them in when it is done"
	case n == 0:
		return "No findings", ""
	case s.state == archive.RoundReported:
		return plural(n, "finding"), "as the review raised them, since its report cannot be shown"
	case r.over:
		return plural(n, "finding"), "the review ended before they made it into a report"
	case !r.merged && r.phase() != stageVerify:
		return strconv.Itoa(n) + " raised so far", r.doubt()
	case checking && open > 0:
		return plural(n, "finding"), strconv.Itoa(open) + " not checked yet"
	}
	return plural(n, "finding"), ""
}

// doubt is what the stages ahead may still change about the raised findings.
func (r *run) doubt() string {
	merge, check := r.ahead(stageSynthesis) || r.phase() == stageSynthesis, r.ahead(stageVerify)
	switch {
	case merge && check:
		return "not checked or merged yet, so there can be doubles"
	case merge:
		return "not merged yet, so there can be doubles"
	case check:
		return "not checked yet"
	}
	return ""
}

// reported builds the list of a finished review: the report, then what the review raised and left out of it.
func (s *Server) reported(now time.Time) (*list, error) {
	r := s.run
	out := &list{Styles: r.styles()}
	if len(r.agents) > 0 {
		out.Past = r.past()
		if len(r.found) > 0 {
			out.Past += fmt.Sprintf(", %d in the report", len(s.report.Findings))
		}
		for i := range max(len(r.stages), 1) {
			out.PastRows = append(out.PastRows, r.rows(i, now)...)
		}
	}
	items, err := s.items(s.report.Findings, "")
	if err != nil {
		return nil, err
	}
	out.Groups = []group{{Items: items}}
	for _, left := range s.aside() {
		items, err := s.items(left.found, "")
		if err != nil {
			return nil, err
		}
		for i := range items {
			items[i].Preview, items[i].Result, items[i].Holds = items[i].Finding.Reason, left.result, false
		}
		out.Aside = append(out.Aside, items...)
	}
	return out, nil
}

// leftOut is one of the report's lists of findings that are not in its findings. The list gives the result:
// a merge fills two of them itself, so their findings have no verdict of a check.
type leftOut struct {
	found  []finding.Finding
	result string
}

func (s *Server) aside() []leftOut {
	return []leftOut{{s.report.OpenQuestions, "A question for the author"},
		{s.report.Rejected, verdictText(finding.Rejected)}, {s.report.Immaterial, verdictText(finding.Immaterial)},
		{s.report.PreExisting, verdictText(finding.PreExisting)}}
}

// items renders findings, worst first. Open is the result of one with no verdict.
func (s *Server) items(found []finding.Finding, open string) ([]item, error) {
	out := make([]item, 0, len(found))
	for _, f := range found {
		it, err := s.item(f)
		if err != nil {
			return nil, err
		}
		if f.Verdict == "" {
			it.Result = open
		}
		out = append(out, it)
	}
	worstFirst(out)
	return out, nil
}

func (s *Server) item(f finding.Finding) (item, error) {
	out := item{Finding: f, ID: "f-" + f.ID, Result: verdictText(f.Verdict), Holds: held(f.Verdict)}
	for _, part := range []struct {
		src string
		dst *template.HTML
	}{{f.Body, &out.Body}, {f.Fix, &out.Fix}, {f.Reason, &out.Reason}} {
		doc, err := s.md.document(part.src)
		if err != nil {
			return item{}, err
		}
		*part.dst = doc
	}
	for _, name := range f.Sources {
		src := source{Name: name}
		if a := s.run.find(name, true); a != nil {
			src.Class = a.class
		}
		out.Sources = append(out.Sources, src)
	}
	return out, nil
}

func (s *Server) headline() string {
	switch {
	case s.state == archive.RoundPending:
		return "No review has started in this round yet. This page follows it as soon as one does."
	case s.state == archive.RoundActive:
		return s.run.progress()
	case s.state == archive.RoundIncomplete:
		return "This review ended without a report."
	case s.report == nil:
		return "This review finished, but its report cannot be shown."
	}
	aside := 0
	for _, left := range s.aside() {
		aside += len(left.found)
	}
	out := "No findings."
	if n := len(s.report.Findings); n > 0 {
		out = plural(n, "finding") + ", " + s.severities() + "."
	}
	if aside > 0 {
		out += fmt.Sprintf(" %d more set aside.", aside)
	}
	return out
}

// severities counts the report's findings, worst first.
func (s *Server) severities() string {
	items := make([]item, 0, len(s.report.Findings))
	for _, f := range s.report.Findings {
		items = append(items, item{Finding: f})
	}
	worstFirst(items)
	parts := []string{}
	for i := 0; i < len(items); {
		n, sev := 0, items[i].Severity
		for i < len(items) && items[i].Severity == sev {
			n, i = n+1, i+1
		}
		parts = append(parts, strconv.Itoa(n)+" "+strings.ToLower(sev.Heading()))
	}
	return strings.Join(parts, ", ")
}

// missing names the reviewers whose findings this review does not have.
func (s *Server) missing() []string {
	out := []string{}
	for _, a := range s.run.agents {
		if a.rostered && a.state == agentDegraded {
			out = append(out, a.name)
		}
	}
	if s.report != nil {
		for _, name := range s.report.Sources.DegradedNames() {
			if !slices.Contains(out, name) {
				out = append(out, name)
			}
		}
	}
	return out
}

func worstFirst(items []item) {
	rank := func(sev finding.Severity) int {
		order := []finding.Severity{finding.Critical, finding.Major, finding.Minor}
		if i := slices.Index(order, sev); i >= 0 {
			return i
		}
		return len(order)
	}
	slices.SortStableFunc(items, func(a, b item) int {
		if d := rank(a.Severity) - rank(b.Severity); d != 0 {
			return d
		}
		if rank(a.Severity) < 3 {
			return 0
		}
		return strings.Compare(string(a.Severity), string(b.Severity)) // made up by a model, kept together
	})
}

func held(v finding.Verdict) bool { return v == finding.Confirmed || v == finding.Refined }

func verdictText(v finding.Verdict) string {
	switch v {
	case finding.Confirmed:
		return "Confirmed"
	case finding.Refined:
		return "Confirmed, corrected"
	case finding.Rejected:
		return "Not a problem"
	case finding.Immaterial:
		return "True, but does not matter"
	case finding.PreExisting:
		return "Was there before the change"
	case finding.Unverified:
		return "Not checked"
	}
	return string(v)
}

func plural(n int, what string) string {
	if n != 1 {
		what += "s"
	}
	return strconv.Itoa(n) + " " + what
}
