package main

import (
	"time"

	tea "github.com/charmbracelet/bubbletea"
)

// mouse turns the reports of the terminal on or off, as the user has set it.
func (m *panel) mouse() tea.Cmd {
	if m.view.Mouse {
		return tea.EnableMouseCellMotion
	}
	return tea.DisableMouse
}

const doubleClick = 400 * time.Millisecond

// click handles the mouse. Whatever has a key goes through that key.
func (m *panel) click(e tea.MouseMsg) tea.Cmd {
	if e.Action != tea.MouseActionPress || m.busy {
		return nil
	}
	press := func(t tea.KeyType) tea.Cmd { return m.update(tea.KeyMsg{Type: t}) }
	switch e.Button {
	case tea.MouseButtonWheelUp, tea.MouseButtonWheelDown:
		key := tea.KeyDown
		if e.Button == tea.MouseButtonWheelUp {
			key = tea.KeyUp
		}
		for range 3 {
			press(key)
		}
		return nil
	case tea.MouseButtonLeft:
	default:
		return nil
	}
	if m.pv != nil {
		return nil
	}
	head := 2 // path, column titles
	if m.pick != nil {
		head++
	}
	if e.Y == m.h-1 && m.view.Hints && m.pick == nil && m.focused {
		if keys, step := m.barKeys(); e.X/step < len(keys) {
			return m.update(tea.KeyMsg{Type: tea.KeyRunes, Runes: []rune(keys[e.X/step].key)})
		}
		return nil
	}
	i := m.top + e.Y - head
	if e.Y < head || e.Y >= head+m.rows() || i >= len(m.entries) {
		return nil
	}
	m.endSearch()
	m.cursor = i
	name := m.entries[i].name
	m.outside, m.told = false, name // the user means this file
	place := m.title() + "\x00" + name
	if m.clicked == place && time.Since(m.clickedAt) < doubleClick {
		m.clicked = ""
		return press(tea.KeyEnter)
	}
	m.clicked, m.clickedAt = place, time.Now()
	return nil
}
