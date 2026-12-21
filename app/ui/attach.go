package ui

import (
	"slices"

	"github.com/umputun/revmux/app/pipeline"
	"github.com/umputun/revmux/app/prompt"
)

// findStage is the stage whose agents are the roster, for a round that did not record one.
const findStage = "find"

// EventsMsg is a batch of recorded events: every message repaints, and a repaint lays out the whole log.
type EventsMsg []pipeline.Event

// NoticeMsg is a combined log line that belongs to no event.
type NoticeMsg string

// InputsMsg replaces the input documents.
type InputsMsg []InputDocument

// EndedMsg ends a round that has no report. The header shows the text.
type EndedMsg string

// adopt takes the roster and the profile name from the launch record. A round recorded without colors
// gets the derived ones.
func (m *Model) adopt(l pipeline.Launch) {
	m.cfg.Profile = l.Profile.Name
	for _, la := range l.Agents {
		name := VisibleText(la.Name)
		spec := prompt.AgentSpec{Name: name, Lenses: la.Lenses, Color: la.Color}
		if spec.SGR() == "" {
			spec = prompt.DerivedSpec(name)
		}
		m.cfg.Roster = append(m.cfg.Roster, spec)
		m.agents = append(m.agents, &agentState{spec: spec, state: stateWaiting})
	}
}

// end marks every agent that never finished as stopped, since nothing will move its row again.
func (m *Model) end(why string) {
	m.ended = why
	for _, a := range m.agents {
		if !a.finished() {
			a.state = stateStopped
		}
	}
}

// keepInputPlace runs a change that may move the input the reader has open, whether it is on screen or left
// for later. The scroll is counted from the bottom, so new content and new agent rows both shift it, and a
// document can move to another tab.
func (m *Model) keepInputPlace(change func()) {
	nav := &m.view.inputs
	if m.view.mode == modeInputs {
		nav = &m.view.navState
	}
	if nav.scroll < 0 { // never opened
		change()
		return
	}
	name, top := m.cfg.Inputs[nav.tab].Name, m.inputMaxScroll(nav.tab)-nav.scroll
	change()

	if len(m.cfg.Inputs) == 0 {
		m.leaveInputs()
		m.view.inputs = navState{scroll: -1}
		return
	}
	tab := slices.IndexFunc(m.cfg.Inputs, func(d InputDocument) bool { return d.Name == name })
	if tab < 0 {
		tab, top = 0, 0
	}
	nav.tab, nav.scroll = tab, max(0, m.inputMaxScroll(tab)-top)
}
