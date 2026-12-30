package main

import (
	"os"
	"slices"
	"strings"
	"testing"

	tea "github.com/charmbracelet/bubbletea"
	"github.com/charmbracelet/x/ansi"
)

func pickPanel(t *testing.T, o pickOptions) (*panel, string) {
	t.Helper()
	t.Setenv("HOME", t.TempDir()) // history and settings
	t.Setenv("XDG_CONFIG_HOME", t.TempDir())
	dir := t.TempDir()
	write(t, dir+"/a.pdf", "")
	write(t, dir+"/b.txt", "")
	write(t, dir+"/sub/c.pdf", "")
	m := newPanel(agterm{inOverlay: true}, "pick", dir)
	m.pick, m.start = &picker{pickOptions: o}, panelOptions{role: "pick", single: true}
	if err := m.load(""); err != nil {
		t.Fatal(err)
	}
	return m, dir
}

func press(t *testing.T, m *panel, keys ...tea.KeyMsg) {
	t.Helper()
	for _, k := range keys {
		m.key(k)
	}
}

var (
	enter = tea.KeyMsg{Type: tea.KeyEnter}
	space = tea.KeyMsg{Type: tea.KeySpace, Runes: []rune{' '}}
	up    = tea.KeyMsg{Type: tea.KeyBackspace}
)

func r(c rune) tea.KeyMsg { return tea.KeyMsg{Type: tea.KeyRunes, Runes: []rune{c}} }

func at(t *testing.T, m *panel, name string) {
	t.Helper()
	if err := m.setCursor(name); err != nil {
		t.Fatal(err)
	}
}

func TestPickFromSeveralDirectories(t *testing.T) {
	m, dir := pickPanel(t, pickOptions{Type: "any"})
	at(t, m, "b.txt")
	press(t, m, space)
	at(t, m, "sub")
	press(t, m, enter)
	at(t, m, "c.pdf")
	press(t, m, space, up)
	if !m.selected["b.txt"] {
		t.Fatal("the mark is lost on return")
	}
	at(t, m, "a.pdf")
	press(t, m, space, r('5'))
	want := []string{dir + "/b.txt", dir + "/sub/c.pdf", dir + "/a.pdf"}
	if m.pick.answer == nil || !slices.Equal(m.pick.answer.Paths, want) {
		t.Fatalf("%+v", m.pick.answer)
	}
}

func TestPickLimits(t *testing.T) {
	m, dir := pickPanel(t, pickOptions{Type: "file", Match: "*.PDF", One: true})
	if m.setCursor("b.txt") == nil {
		t.Error("--match shows other files")
	}
	at(t, m, "sub")
	press(t, m, space, r('5'))
	if m.pick.answer != nil || len(m.pick.chosen) != 0 {
		t.Error("chose a directory")
	}
	press(t, m, enter)
	press(t, m, tea.KeyMsg{Type: tea.KeyDown}, space, up)
	at(t, m, "a.pdf")
	press(t, m, space, r('5'))
	if m.pick.answer == nil || !slices.Equal(m.pick.answer.Paths, []string{dir + "/a.pdf"}) {
		t.Errorf("--one: %+v", m.pick.answer)
	}
}

func TestPickChangesNothing(t *testing.T) {
	m, dir := pickPanel(t, pickOptions{Type: "any"})
	at(t, m, "a.pdf")
	for _, k := range []tea.KeyMsg{r('2'), r('4'), r('6'), r('7'), r('8'), r('!'), r('='), {Type: tea.KeyDelete}, {Type: tea.KeyTab},
		{Type: tea.KeyCtrlD}, {Type: tea.KeyCtrlE}, {Type: tea.KeyCtrlO}, {Type: tea.KeyCtrlU}, {Type: tea.KeyF12}} {
		if m.key(k) != nil || m.busy || m.toShell {
			t.Fatalf("%s does something", k)
		}
	}
	if es, _ := os.ReadDir(dir); len(es) != 3 {
		t.Fatal(es)
	}
	press(t, m, r('0'))
	if !m.pick.answer.Cancelled {
		t.Fatal("0 does not cancel")
	}
}

func TestSpaceEndsTheSearch(t *testing.T) {
	m, dir := pickPanel(t, pickOptions{Type: "any"})
	write(t, dir+"/b c", "")
	m.reload("")
	press(t, m, r('/'), r('b'), space, r('c'), space, r('5')) // "b c" has a space itself
	if m.pick.answer == nil || !slices.Equal(m.pick.answer.Paths, []string{dir + "/b c"}) {
		t.Fatalf("%+v", m.pick.answer)
	}
}

func TestPickHints(t *testing.T) {
	m, _ := pickPanel(t, pickOptions{Type: "file", Title: "x"})
	m.view.Hints = false // the user of this window needs them anyway
	check := func(name, want string) {
		t.Helper()
		at(t, m, name)
		for w := 10; w <= 200; w += 5 {
			m.w, m.h = w, 12
			lines := strings.Split(ansi.Strip(m.View()), "\n")
			last := lines[len(lines)-1]
			if len(lines) != m.h || ansi.StringWidth(last) > w {
				t.Fatalf("width %d: %d lines, %q", w, len(lines), last)
			}
			if w == 100 && !strings.HasPrefix(last, want) {
				t.Errorf("%s: %q", name, last)
			}
		}
	}
	check("sub", " Enter Open   Space Mark   0 Cancel")
	check("a.pdf", " Enter Choose this   Space Mark")
	press(t, m, space)
	check("sub", " Enter Open   5 Done, 1 chosen   Space Mark")
	check("b.txt", " Enter Done, 1 chosen   Space Mark")
}
