package main

import (
	"flag"
	"slices"
	"strings"
	"testing"
)

func TestGuideExampleIsValid(t *testing.T) {
	_, rest, _ := strings.Cut(configText, "```toml\n")
	example, _, _ := strings.Cut(rest, "```")
	c, err := parseConfig(example)
	if err != nil {
		t.Fatal(err)
	}
	if got := c.explain("a.go"); !strings.Contains(got, "color    #7aa2f7") || !strings.Contains(got, "open     nvim") {
		t.Fatal(got)
	}
	if c.bigArchive != 500<<20 || c.kindOf("TODO") != "notes" {
		t.Fatal("the example is not applied")
	}
}

func TestParseArgs(t *testing.T) {
	fs := flag.NewFlagSet("", flag.ContinueOnError)
	yes := fs.Bool("yes", false, "")
	s := fs.String("session", "", "")
	got, err := parseArgs(fs, []string{"a", "--yes", "b", "--session", "x", "--", "-c", "--yes"})
	if err != nil || !*yes || *s != "x" || !slices.Equal(got, []string{"a", "b", "-c", "--yes"}) {
		t.Fatal(got, err, *yes, *s)
	}
}

func TestChoosePanel(t *testing.T) {
	t.Setenv("AGTERM_SESSION_ID", "none")
	one := []panelState{{Session: "AB1", Side: "right", Role: "left", Active: true}, {Session: "AB1", Side: "left", Role: "right"}}
	two := append(slices.Clone(one), panelState{Session: "AC2", Side: "left", Active: true})
	if p, err := choosePanel(one, "", "active"); err != nil || p.Role != "left" {
		t.Error(p, err)
	}
	if p, err := choosePanel(two, "ab", "left"); err != nil || p.Role != "right" { // after a swap
		t.Error(p, err)
	}
	for _, session := range []string{"", "a", "zz"} {
		if _, err := choosePanel(two, session, "active"); err == nil {
			t.Errorf("session %q was accepted", session)
		}
	}
	t.Setenv("AGTERM_SESSION_ID", "AC2")
	if p, err := choosePanel(two, "", "active"); err != nil || p.Session != "AC2" {
		t.Error(p, err)
	}
}

// A sandboxed agent may call these; adding a command here needs the same thought, see command.
func TestOnlyHarmlessCommands(t *testing.T) {
	var names []string
	for _, c := range commands {
		names = append(names, c.name)
	}
	if got := strings.Join(names, " "); got != "state cd up cursor select unselect preview focus" {
		t.Fatal(got)
	}
	m := &panel{selected: map[string]bool{}, entries: []entry{{name: "a"}}}
	for _, old := range []string{"copy", "move", "trash", "rename", "mkdir", "enter", "view", "edit", "action", "key", "settings", "quit"} {
		done := make(chan reply, 1)
		if cmd := m.control(ctlMsg{request{Op: "do", Cmd: old, Args: []string{"a"}}, done}); cmd != nil || (<-done).Error == "" {
			t.Errorf("the panel accepted %s", old)
		}
	}
}
