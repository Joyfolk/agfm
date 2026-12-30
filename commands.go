package main

import (
	"errors"
	"fmt"
	"path/filepath"
	"strings"
	"time"

	tea "github.com/charmbracelet/bubbletea"
	"golang.org/x/text/unicode/norm"
)

// command is something another process can make a panel do.
//
// The caller may be a sandboxed agent, and the panel runs outside its sandbox. So a command only
// changes what the user sees. It must not change files or settings, start a program the user did not
// start, answer a dialog, press keys, or tell the caller what a directory contains. The panel itself
// enforces this; the other requests of its socket only navigate, refresh and preview.
type command struct {
	name, args, help string
	min, max         int  // number of arguments, max -1: any
	busy             bool // allowed while a dialog or an operation is running
	run              func(m *panel, args []string) (tea.Cmd, error)
}

var commands = []command{
	{"state", "", "where the panel is, the cursor, the selection", 0, 0, true,
		func(*panel, []string) (tea.Cmd, error) { return nil, nil }},
	{"cd", "PATH", "go to a directory; to a file: put the cursor on it; into an archive: a.zip/ or a.zip/dir", 1, 1, false,
		func(m *panel, args []string) (tea.Cmd, error) { return m.goTo(args[0]), nil }},
	{"up", "", "go to the parent directory, or out of an archive", 0, 0, false,
		func(m *panel, _ []string) (tea.Cmd, error) { m.up(); return nil, nil }},
	{"cursor", "NAME", "put the cursor on an entry", 1, 1, false,
		func(m *panel, args []string) (tea.Cmd, error) { return nil, m.setCursor(args[0]) }},
	{"select", "PATTERN...", "add entries to the selection, by name or shell pattern; state does not tell what a pattern matched", 1, -1, false,
		func(m *panel, args []string) (tea.Cmd, error) { return nil, m.selectNames(args, true) }},
	{"unselect", "[PATTERN...]", "remove entries from the selection, all without arguments", 0, -1, false,
		func(m *panel, args []string) (tea.Cmd, error) {
			if len(args) == 0 {
				m.selected = map[string]bool{}
				return nil, nil
			}
			return nil, m.selectNames(args, false)
		}},
	{"preview", "on|off", "show the file under the cursor in the other panel; a single panel shows it itself", 1, 1, false,
		func(m *panel, args []string) (tea.Cmd, error) {
			if args[0] != "on" && args[0] != "off" {
				return nil, fmt.Errorf("%q: need on or off", args[0])
			}
			if m.start.single { // it shows the file in place of the list
				if args[0] == "on" {
					return m.viewHere(), nil
				}
				m.stopPreview()
				return nil, nil
			}
			if (args[0] == "on") != m.quick {
				m.toggleQuick()
			}
			return nil, nil
		}},
	{"focus", "", "give this panel the keyboard within its session", 0, 0, false,
		func(m *panel, _ []string) (tea.Cmd, error) { return m.focusSelf(), nil }},
}

func findCommand(name string) *command {
	for i := range commands {
		if commands[i].name == name {
			return &commands[i]
		}
	}
	return nil
}

func (c *command) check(args []string) error {
	if len(args) < c.min || c.max >= 0 && len(args) > c.max {
		return fmt.Errorf("usage: agfm %s %s", c.name, c.args)
	}
	return nil
}

func (m *panel) entryNamed(name string) int {
	names := make([]string, len(m.entries))
	for i, e := range m.entries {
		names[i] = e.name
	}
	return indexName(names, name)
}

// indexName prefers the exact spelling: some volumes keep й in both. Two others are no answer.
func indexName(names []string, name string) int {
	near, n := -1, 0
	nfc := ""
	if len(name) <= 1024 { // no file name is longer
		nfc = norm.NFC.String(name)
	}
	for i, s := range names {
		if s == name {
			return i
		}
		if nfc != "" && norm.NFC.String(s) == nfc {
			near, n = i, n+1
		}
	}
	if n > 1 {
		return -1
	}
	return near
}

func (m *panel) setCursor(name string) error {
	i := m.entryNamed(name)
	if i < 0 {
		return m.noEntry(name)
	}
	m.cursor, m.told = i, m.entries[i].name
	return nil
}

func (m *panel) noEntry(name string) error {
	hint := ""
	if !m.view.Hidden && strings.HasPrefix(name, ".") {
		hint = " (hidden files are off)"
	}
	return fmt.Errorf("no %q in %s%s", name, m.title(), hint)
}

var errSlow = errors.New("too many or too complex patterns")

// selectNames changes nothing if there is an error. What a pattern matches is a secret from the
// caller, or it could list the directory: no match is no error, and state leaves the entries out.
func (m *panel) selectNames(patterns []string, on bool) error {
	quiet := map[string]bool{} // name -> matched by a pattern only
	exact := map[string]bool{}
	for _, e := range m.entries {
		exact[e.name] = e.name != ".."
	}
	start := time.Now()
	for _, p := range patterns {
		if exact[p] {
			quiet[p] = false
			continue
		}
		if time.Since(start) > time.Second/2 {
			return errSlow
		}
		if i := m.entryNamed(p); i >= 0 && p != ".." {
			quiet[m.entries[i].name] = false
			continue
		}
		if !strings.ContainsAny(p, `*?[\`) {
			return m.noEntry(p)
		}
		for _, e := range m.entries {
			if time.Since(start) > time.Second/2 { // the panel stands still meanwhile
				return errSlow
			}
			ok, _ := filepath.Match(p, e.name) // whether it finds a mistake may depend on the name
			if _, known := quiet[e.name]; ok && !known && e.name != ".." {
				quiet[e.name] = true
			}
		}
	}
	for name, q := range quiet {
		if !on {
			delete(m.selected, name)
		} else if !m.selected[name] || !q {
			m.selected[name], m.quiet[name] = true, q
		}
	}
	return nil
}

// panelState is the JSON of "agfm state".
type panelState struct {
	Session  string   `json:"session"`
	Window   string   `json:"window,omitempty"`
	PaneID   string   `json:"pane_id"`
	Role     string   `json:"role"`
	Side     string   `json:"side,omitempty"` // filled by the client: panels can be swapped
	Active   bool     `json:"active"`         // the same
	Path     string   `json:"path"`           // may lead into an archive
	Dir      string   `json:"dir"`            // the real directory
	Archive  bool     `json:"archive"`
	Cursor   string   `json:"cursor"`   // empty when neither the user nor the caller has put it there
	Selected []string `json:"selected"` // by the user or by exact name
	Busy     bool     `json:"busy"`
	Status   string   `json:"status,omitempty"`
	Showing  bool     `json:"showing"` // a file is shown instead of the list
	Preview  bool     `json:"preview"` // the other panel shows our file
}

func (m *panel) state() *panelState {
	s := &panelState{Session: m.a.session, Window: m.a.window, PaneID: m.a.paneID, Role: m.role, Path: m.dir, Dir: m.dir,
		Archive: m.arc != nil, Selected: []string{}, Busy: m.busy, Status: m.status, Preview: m.quick}
	if m.arc != nil {
		s.Path = filepath.Join(m.dir, m.arc.title, m.arc.inner)
	}
	if m.cursor < len(m.entries) {
		if n := m.entries[m.cursor].name; n == ".." || n == m.told {
			s.Cursor = n
		}
	}
	for _, e := range m.entries {
		if m.selected[e.name] && !m.quiet[e.name] {
			s.Selected = append(s.Selected, e.name)
		}
	}
	s.Showing = m.pv != nil
	return s
}

// ctlMsg is a command from another process. The answer goes to done when the command has ended.
type ctlMsg struct {
	req  request
	done chan reply // buffered
}

func (m *panel) control(msg ctlMsg) tea.Cmd {
	r := msg.req
	answer := func(err error) {
		rep := reply{Text: m.status, State: m.state()}
		if err != nil {
			rep.Error = err.Error()
		}
		msg.done <- rep
	}
	c := findCommand(r.Cmd)
	if c == nil {
		answer(fmt.Errorf("unknown command %q: is the panel of an older version?", r.Cmd))
		return nil
	}
	if err := c.check(r.Args); err != nil {
		answer(err)
		return nil
	}
	if m.busy && !c.busy {
		answer(errors.New("the panel is busy: a dialog, a program or an operation is open"))
		return nil
	}
	if c.busy { // queries leave the status line alone
		_, err := c.run(m, r.Args)
		answer(err)
		return nil
	}
	m.status, m.failed, m.outside = "", false, true
	cmd, err := c.run(m, r.Args)
	if err != nil {
		answer(err)
		return nil
	}
	if !m.busy {
		if m.failed {
			err = errors.New(m.status)
		}
		answer(err)
		return cmd
	}
	m.waiter = answer
	return cmd
}
