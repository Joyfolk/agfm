// agfm is a two-panel file manager on top of an agterm split: each pane runs one panel.
package main

import (
	"encoding/json"
	"errors"
	"flag"
	"fmt"
	"net"
	"os"
	"os/signal"
	"path/filepath"
	"slices"
	"strings"
	"syscall"

	tea "github.com/charmbracelet/bubbletea"
)

func main() {
	err := run(os.Args[1:])
	if err == nil {
		return
	}
	var silent silentError
	if !errors.As(err, &silent) && !errors.Is(err, errUserCancelled) {
		for _, l := range strings.Split("agfm: "+err.Error(), "\n") {
			fmt.Fprintln(os.Stderr, clean(l)) // it may hold a file name
		}
	}
	var usage usageError
	switch {
	case errors.As(err, &usage):
		os.Exit(2)
	case errors.Is(err, errUserCancelled):
		os.Exit(3)
	}
	os.Exit(1)
}

type panelOptions struct {
	role      string
	at, other string // paths for this and the other panel
	single    bool   // no split
	pick      *picker
	pickID    string
	pickFor   int
	preview   bool // start with the preview on
}

func run(args []string) error {
	if len(args) > 0 && args[0] == "panel" { // internal: what runs in a pane
		var o panelOptions
		fs := flag.NewFlagSet("panel", flag.ContinueOnError)
		fs.StringVar(&o.role, "role", "left", "left or right")
		fs.StringVar(&o.at, "at", "", "start path")
		fs.StringVar(&o.other, "other", "", "start path of the other panel")
		fs.BoolVar(&o.single, "single", false, "no split")
		fs.BoolVar(&o.preview, "preview", false, "start with the preview on")
		fs.IntVar(&o.pickFor, "pick-for", 0, "process that gets the answer")
		fs.StringVar(&o.pickID, "pick-id", "", "socket name for the answer")
		pick := fs.String("pick", "{}", "pickOptions as JSON")
		if err := fs.Parse(args[1:]); err != nil {
			return err
		}
		if !slices.Contains([]string{"left", "right", "overlay", "pick"}, o.role) {
			return errors.New("--role must be left, right, overlay or pick")
		}
		if o.role == "pick" {
			o.pick = &picker{}
			if err := json.Unmarshal([]byte(*pick), &o.pick.pickOptions); err != nil {
				return err
			}
		}
		return runPanel(o)
	}
	// Inside a shell that a panel turned into (Ctrl+D): become a panel again.
	if s := os.Getenv("AGFM_SESSION"); len(args) == 0 && s != "" && s == os.Getenv("AGTERM_SESSION_ID") {
		return runPanel(panelOptions{role: os.Getenv("AGFM_ROLE")})
	}
	return runCLI(args)
}

// ensureConfig creates the config from the template if there is none.
func ensureConfig() (string, error) {
	p := configPath()
	if err := os.MkdirAll(filepath.Dir(p), 0o755); err != nil {
		return p, err
	}
	f, err := os.OpenFile(p, os.O_CREATE|os.O_EXCL|os.O_WRONLY, 0o644)
	if err == nil {
		_, err = f.WriteString(defaultConfig)
		err = errors.Join(err, f.Close())
	} else if errors.Is(err, os.ErrExist) {
		err = nil
	}
	return p, err
}

func runPanel(o panelOptions) error {
	a, role := newAgterm(), o.role
	a.inOverlay = role == "overlay" || role == "pick"
	o.single = o.single || a.inOverlay
	if a.session == "" {
		return errors.New("a panel runs only inside an agterm session")
	}
	if o.at == "" {
		wd, err := os.Getwd()
		if err != nil {
			return err
		}
		o.at = wd
	}
	if o.other == "" {
		o.other = nearestDir(o.at)
	}
	self, err := os.Executable()
	if err != nil {
		return err
	}

	dir := nearestDir(o.at)
	if err := notStaging(dir); err != nil {
		return err
	}
	m := newPanel(a, role, dir)
	m.start, m.pick, m.ready = o, o.pick, o.at == m.dir
	if err := m.load(""); err != nil {
		return err
	}
	p := tea.NewProgram(m, tea.WithAltScreen(), tea.WithReportFocus(), tea.WithoutSignalHandler())
	m.send, m.prog = p.Send, p
	var l net.Listener
	if m.pick != nil {
		deliver, err := servePick(o.pickID, o.pickFor, func() { p.Send(quitMsg{}) })
		if err != nil {
			return err
		}
		defer func() {
			if m.pick.answer == nil {
				m.pick.answer = &pickReply{Cancelled: true}
			}
			deliver(*m.pick.answer)
		}()
	} else {
		if l, err = serve(a.session, role, m.handle); err != nil {
			return err
		}
		defer l.Close()
	}
	if role == "left" && !o.single {
		go func() {
			if hasControl(o.other) {
				o.other = "/" // control characters must not be typed into a shell
			}
			if err := a.openSplit(self, o.other); err != nil && err != errHasSplit {
				p.Send(statusMsg{err: err})
				return
			}
			if o.preview {
				p.Send(startPreviewMsg{})
			}
		}()
	}
	// The pane or the overlay was closed: stop the operation and clean up. Ctrl+C is for a program
	// that runs in this terminal, not for the panel.
	sigs := make(chan os.Signal, 1)
	signal.Notify(sigs, syscall.SIGHUP, syscall.SIGTERM, syscall.SIGINT)
	go func() {
		for s := range sigs {
			if s != syscall.SIGINT {
				p.Send(quitMsg{})
			}
		}
	}()
	_, err = p.Run()
	m.finish()
	if err != nil {
		return err
	}
	if !m.toShell {
		return nil
	}
	l.Close() // exec skips deferred calls
	return becomeShell(a.session, role, m.dir, filepath.Dir(self), m.cfg.Shell)
}

// becomeShell replaces the panel with the user's shell in the panel's directory.
func becomeShell(session, role, dir, bin, sh string) error {
	if err := os.Chdir(dir); err != nil {
		return err
	}
	os.Setenv("AGFM_SESSION", session)
	os.Setenv("AGFM_ROLE", role)
	os.Setenv("PATH", os.Getenv("PATH")+":"+bin)
	return syscall.Exec(sh, []string{sh, "-l"}, os.Environ())
}
