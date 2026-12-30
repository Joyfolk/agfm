package main

import (
	"cmp"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"os/exec"
	"slices"
	"strings"
	"time"
)

// agterm drives the terminal through agtermctl, scoped to one session.
type agterm struct {
	session, window, paneID, socket string
	inOverlay                       bool
}

// currentSession is the session of the shell, or of the key binding that started us.
func currentSession() string {
	return cmp.Or(os.Getenv("AGTERM_SESSION_ID"), os.Getenv("AGT_SESSION_ID"))
}

func newAgterm() agterm {
	sock := os.Getenv("AGTERM_SOCKET")
	if sock == "" {
		sock = os.Getenv("AGT_SOCKET") // set for commands started from keymap.conf
	}
	return agterm{
		session: os.Getenv("AGTERM_SESSION_ID"),
		window:  os.Getenv("AGTERM_WINDOW_ID"),
		paneID:  os.Getenv("AGTERM_PANE_ID"),
		socket:  sock,
	}
}

func ctlPath() string {
	if p := os.Getenv("AGFM_AGTERMCTL"); p != "" {
		return p
	}
	if p, err := exec.LookPath("agtermctl"); err == nil {
		return p
	}
	return "/Applications/agterm.app/Contents/MacOS/agtermctl"
}

// ctl runs agtermctl and returns its stdout. stdout is returned with an error too: ask and pick
// print their JSON result and exit non-zero when the user cancels.
func (a agterm) ctl(stdin string, args ...string) (string, error) {
	if a.socket != "" {
		args = append(args, "--socket", a.socket)
	}
	cmd := exec.Command(ctlPath(), args...)
	cmd.Stdin = strings.NewReader(stdin)
	var errOut strings.Builder
	cmd.Stderr = &errOut
	out, err := cmd.Output()
	if err != nil {
		if msg := strings.TrimSpace(errOut.String()); msg != "" {
			err = errors.New(msg)
		}
	}
	return strings.TrimSpace(string(out)), err
}

type answer struct {
	Result string `json:"result"`
	ID     string `json:"id"`
	Text   string `json:"text"`
	Query  string `json:"query"`

	Selected []string `json:"selected"`
}

func (a agterm) dialog(stdin string, args ...string) (answer, error) {
	out, err := a.ctl(stdin, args...)
	var r answer
	if json.Unmarshal([]byte(out), &r) != nil || r.Result == "" {
		if err == nil {
			err = fmt.Errorf("unexpected answer %q", out)
		}
		return r, err
	}
	return r, nil
}

func (a agterm) askArgs(title string) []string {
	if a.inOverlay { // a terminal dialog would appear under the overlay
		args := []string{"ask", "open", clean(title), "--style", "gui"}
		if a.window != "" {
			args = append(args, "--window", a.window)
		}
		return args
	}
	args := []string{"ask", "open", clean(title), "--target", a.session}
	if a.paneID != "" {
		args = append(args, "--pane-id", a.paneID)
	}
	return args
}

// confirm asks a yes/no question; Return means yes, Esc means no.
func (a agterm) confirm(title, message, yes string) (bool, error) {
	r, err := a.dialog("", append(a.askArgs(title), "--message="+clean(message),
		"--button", "yes="+yes, "--button", "no=Cancel", "--default", "yes", "--cancel", "no")...)
	return r.Result == "answered" && r.ID == "yes", err
}

// input asks for a line of text; ok is false when the user cancels.
func (a agterm) input(title, value string) (text string, ok bool, err error) {
	r, err := a.dialog("", append(a.askArgs(title), "--input", "line", "--value="+value)...)
	return r.Text, r.Result == "answered", err
}

type choice struct {
	id, label string
	on        bool
}

// choose shows a list, with checkboxes when multiple is set.
func (a agterm) choose(title string, multiple bool, items []choice) (ids []string, ok bool, err error) {
	args := append(a.askArgs(title), "--button", "ok=OK", "--button", "cancel=Cancel", "--cancel", "cancel")
	if multiple {
		args = append(args, "--multiple")
	}
	for _, c := range items {
		args = append(args, "--choice="+c.id+"="+c.label)
		if c.on {
			args = append(args, "--checked="+c.id)
		}
	}
	r, err := a.dialog("", args...)
	return r.Selected, r.Result == "answered" && r.ID == "ok", err
}

// conflict asks what to do with an existing target. Any failure means Cancel.
func (a agterm) conflict(target string) Decision {
	r, err := a.dialog("", append(a.askArgs("Already exists"), "--message="+clean(target)+" (the old one goes to the Trash)",
		"--button", "o=Overwrite", "--button", "s=Skip", "--button", "oa=Overwrite all", "--button", "sa=Skip all",
		"--button", "c=Cancel", "--hotkey", "o=o", "--hotkey", "s=s", "--default", "s", "--cancel", "c")...)
	if err != nil || r.Result != "answered" {
		return Cancel
	}
	switch r.ID {
	case "o":
		return Overwrite
	case "s":
		return Skip
	case "oa":
		return OverwriteAll
	case "sa":
		return SkipAll
	}
	return Cancel
}

// conflictDirs asks the same about two directories.
func (a agterm) conflictDirs(target string) Decision {
	r, err := a.dialog("", append(a.askArgs("Directory already exists"),
		"--message="+clean(target)+" (Merge asks about files that exist in both; Replace sends the old directory to the Trash)",
		"--button", "m=Merge", "--button", "s=Skip", "--button", "ma=Merge all", "--button", "sa=Skip all",
		"--button", "r=Replace", "--button", "c=Cancel", "--hotkey", "m=m", "--hotkey", "s=s", "--default", "m", "--cancel", "c")...)
	if err != nil || r.Result != "answered" {
		return Cancel
	}
	switch r.ID {
	case "m":
		return Merge
	case "ma":
		return MergeAll
	case "s":
		return Skip
	case "sa":
		return SkipAll
	case "r":
		return Overwrite
	}
	return Cancel
}

// pickDir offers recent directories; a typed path is accepted too.
func (a agterm) pickDir(items []string) (string, error) {
	args := []string{"pick", "open", "--prompt", "Go to directory", "--allow-custom"}
	if a.window != "" {
		args = append(args, "--window", a.window)
	}
	r, err := a.dialog(strings.Join(items, "\n"), args...)
	if r.Result == "custom" {
		return r.Query, err
	}
	return r.ID, err
}

func (a agterm) focusOther() error {
	_, err := a.ctl("", "session", "focus", "other", "--target", a.session)
	return err
}

// overlay covers the session with a program or a page. block waits for a program to exit.
func (a agterm) overlay(block bool, args ...string) error {
	args = append([]string{"session", "overlay", "open", "--target", a.session}, args...)
	if block {
		args = append(args, "--block")
	}
	_, err := a.ctl("", args...)
	if block && err != nil && strings.Contains(err.Error(), "no overlay result") {
		return nil // the user closed it with Cmd+W
	}
	return err
}

// openOverlay runs a panel over the session.
func (a agterm) openOverlay(size int, args ...string) error {
	self, err := os.Executable()
	if err != nil {
		return err
	}
	line := shQuote(self) + " panel"
	for _, s := range args {
		line += " " + shQuote(s)
	}
	opts := []string{line}
	if size < 100 {
		opts = append(opts, "--size-percent", fmt.Sprint(size))
	}
	return a.overlay(false, opts...)
}

// notifyIfAway tells a user who looks at another session. It is only a help, so errors do not matter.
func (a agterm) notifyIfAway(title, text string) {
	all, err := a.sessions()
	for _, s := range all {
		if strings.EqualFold(s.ID, a.session) && s.Active {
			return
		}
	}
	if err == nil {
		_, _ = a.ctl("", "notify", clean(text), "--title", clean(title), "--target", a.session)
	}
}

type surface struct {
	PaneID string `json:"paneID"`
	Kind   string `json:"kind"` // left, right, scratch, ...
	Active bool   `json:"active"`
}

type sessionNode struct {
	ID       string    `json:"id"`
	Active   bool      `json:"active"`
	HasSplit bool      `json:"hasSplit"`
	Surfaces []surface `json:"surfaces"`
}

func (a agterm) sessions() ([]sessionNode, error) {
	args := []string{"tree", "--json"}
	if a.window != "" {
		args = append(args, "--window", a.window)
	}
	out, err := a.ctl("", args...)
	if err != nil {
		return nil, err
	}
	var t struct {
		Result struct {
			Tree struct {
				Workspaces []struct {
					Sessions []sessionNode `json:"sessions"`
				} `json:"workspaces"`
			} `json:"tree"`
		} `json:"result"`
	}
	if err := json.Unmarshal([]byte(out), &t); err != nil {
		return nil, err
	}
	var all []sessionNode
	for _, w := range t.Result.Tree.Workspaces {
		all = append(all, w.Sessions...)
	}
	return all, nil
}

// node is this session in the tree.
func (a agterm) node() (sessionNode, error) {
	all, err := a.sessions()
	for _, s := range all {
		if strings.EqualFold(s.ID, a.session) {
			return s, nil
		}
	}
	return sessionNode{}, cmp.Or(err, errors.New("this session is not in the agterm tree"))
}

// surfaces are the panes of the window by their stable id.
func (a agterm) surfaces() (map[string]surface, error) {
	all, err := a.sessions()
	out := map[string]surface{}
	for _, s := range all {
		for _, f := range s.Surfaces {
			out[f.PaneID] = f
		}
	}
	return out, err
}

var errHasSplit = errors.New("this session already has a split")

// openSplit opens the second pane and starts a panel in it. An existing split is left alone: it may
// run something of the user's.
func (a agterm) openSplit(self, dir string) error {
	if hasControl(self + dir) {
		return errors.New("control characters in the path cannot be typed into a shell")
	}
	s, err := a.node()
	if err != nil {
		return err
	}
	if s.HasSplit {
		return errHasSplit
	}
	if _, err := a.ctl("", "session", "split", "on", "--axis", "vertical", "--target", a.session); err != nil {
		return err
	}
	// agterm has no "split with a command", so type it into the new shell. The leading space keeps
	// it out of the shell history.
	line := fmt.Sprintf(" exec %s panel --role right --at=%s\n", shQuote(self), shQuote(dir))
	for deadline := time.Now().Add(5 * time.Second); ; time.Sleep(100 * time.Millisecond) {
		// By its stable id: the user may swap the panes meanwhile.
		if s, err = a.node(); err == nil {
			i := slices.IndexFunc(s.Surfaces, func(f surface) bool {
				return (f.Kind == "left" || f.Kind == "right") && f.PaneID != a.paneID && f.PaneID != ""
			})
			err = errors.New("the new pane did not appear")
			if i >= 0 {
				if _, err = a.ctl(line, "session", "type", "--stdin", "--pane-id", s.Surfaces[i].PaneID, "--target", a.session); err == nil {
					break
				}
			}
		}
		if time.Now().After(deadline) {
			return err
		}
	}
	_, err = a.ctl("", "session", "focus", "left", "--target", a.session)
	return err
}

func shQuote(s string) string { return "'" + strings.ReplaceAll(s, "'", `'\''`) + "'" }
