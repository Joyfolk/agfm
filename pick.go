package main

import (
	"crypto/rand"
	"encoding/hex"
	"encoding/json"
	"errors"
	"flag"
	"fmt"
	"io"
	"net"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"time"

	tea "github.com/charmbracelet/bubbletea"
	"golang.org/x/sys/unix"
)

// "agfm pick" asks the user to choose files. The panel runs in an overlay and answers the waiting
// process over a socket of its own. That process learns only the chosen paths. The panel takes no
// commands from outside, so the choice is always the user's, and it changes no files.

type pickOptions struct {
	Title string `json:"title"`
	Type  string `json:"type"`  // any, file, dir
	Match string `json:"match"` // pattern; other files are not shown
	One   bool   `json:"one"`
}

type pickReply struct {
	Paths     []string `json:"paths"`
	Cancelled bool     `json:"cancelled"`
}

type picker struct {
	pickOptions
	chosen []string // paths from all visited directories, in order
	answer *pickReply
}

func (p *picker) accepts(e entry) error {
	switch {
	case p.Type == "file" && e.dir:
		return errors.New("choose files, not directories")
	case p.Type == "dir" && !e.dir:
		return errors.New("choose directories, not files")
	}
	return nil
}

// shows tells whether the list has the entry. Directories stay, they lead further.
func (p *picker) shows(e entry) bool {
	return e.dir || p.Match == "" || matches([]string{p.Match}, e.name)
}

// remember brings chosen in line with the marks of the current directory.
func (m *panel) rememberPicks() {
	for _, e := range m.entries {
		if e.name == ".." { // it is an entry of another directory
			continue
		}
		path := filepath.Join(m.dir, e.name)
		i := slices.Index(m.pick.chosen, path)
		if m.selected[e.name] && i < 0 {
			m.pick.chosen = append(m.pick.chosen, path)
		} else if !m.selected[e.name] && i >= 0 {
			m.pick.chosen = slices.Delete(m.pick.chosen, i, i+1)
		}
	}
}

func (m *panel) recallPicks() {
	m.selected = map[string]bool{}
	for _, p := range m.pick.chosen {
		if filepath.Dir(p) == m.dir {
			m.selected[filepath.Base(p)] = true
		}
	}
}

// pickKey handles the keys that differ while the user chooses; done is false for the common ones.
func (m *panel) pickKey(s string) (cmd tea.Cmd, done bool) {
	mark := func() {
		e, ok := m.current()
		if !ok {
			return
		}
		if err := m.pick.accepts(e); err != nil {
			m.fail(err)
			return
		}
		m.status = ""
		if m.pick.One && !m.selected[e.name] {
			m.pick.chosen, m.selected = nil, map[string]bool{}
		}
		if m.selected[e.name] {
			delete(m.selected, e.name)
		} else {
			m.selected[e.name] = true
		}
		m.rememberPicks()
		m.move(1)
	}
	switch s {
	case " ", "insert":
		mark()
	case "*":
		if !m.pick.One {
			for _, e := range m.entries {
				if e.name != ".." && m.pick.accepts(e) == nil {
					m.selected[e.name] = !m.selected[e.name]
					if !m.selected[e.name] {
						delete(m.selected, e.name)
					}
				}
			}
			m.rememberPicks()
		}
	case "esc":
		m.pick.chosen, m.selected, m.status = nil, map[string]bool{}, ""
	case "enter":
		if m.cursor < len(m.entries) && m.entries[m.cursor].dir {
			return nil, false // go in
		}
		return m.finishPick(), true
	case "f5":
		return m.finishPick(), true
	case "f10":
		m.pick.answer = &pickReply{Cancelled: true}
		return tea.Quit, true
	case "f1", "f3", "f9", "ctrl+q", "f15", ".", ",", ";", "/", "~", "backspace",
		"up", "down", "left", "right", "pgup", "pgdown", "home", "end":
		return nil, false
	default:
		if r := []rune(s); len(r) == 1 && !strings.ContainsAny(s, "!=+") {
			return nil, false // letters find
		}
		m.fail(errors.New("not here: this window only chooses files"))
	}
	return nil, true
}

func (m *panel) finishPick() tea.Cmd {
	paths := m.pick.chosen
	if len(paths) == 0 {
		e, ok := m.current()
		if !ok {
			return nil
		}
		if err := m.pick.accepts(e); err != nil {
			m.fail(err)
			return nil
		}
		paths = []string{filepath.Join(m.dir, e.name)}
	}
	for _, p := range paths {
		// It may have changed since it was marked.
		fi, err := os.Stat(p)
		if err != nil {
			fi, err = os.Lstat(p) // a broken symlink
		}
		if err == nil {
			err = m.pick.accepts(entry{dir: fi.IsDir()})
		}
		if err != nil {
			m.fail(fmt.Errorf("%s: %w", filepath.Base(p), err))
			return nil
		}
	}
	m.pick.answer = &pickReply{Paths: paths}
	return tea.Quit
}

func pickSocket(id string) (string, error) { return socketPath("pick-"+id, "pick") }

// servePick waits for the asking process, known by its pid, and gives it the answer. When that process goes away,
// nobody needs the choice, and gone is called.
func servePick(id string, pid int, gone func()) (deliver func(pickReply), err error) {
	path, err := pickSocket(id)
	if err != nil {
		return nil, err
	}
	l, err := listen(path)
	if err != nil {
		return nil, err
	}
	conns := make(chan net.Conn, 1)
	go func() {
		var c net.Conn
		for {
			var err error
			if c, err = l.Accept(); err != nil {
				return
			}
			if peerPID(c) == pid {
				break
			}
			c.Close()
		}
		l.Close() // one asker
		conns <- c
		_, _ = io.Copy(io.Discard, c) // returns when the other side closes
		gone()
	}()
	return func(r pickReply) {
		select {
		case c := <-conns:
			_ = c.SetDeadline(time.Now().Add(2 * time.Second))
			_ = json.NewEncoder(c).Encode(r)
			c.Close()
		case <-time.After(time.Second):
		}
		l.Close()
	}, nil
}

func peerPID(c net.Conn) (pid int) {
	if raw, err := c.(*net.UnixConn).SyscallConn(); err == nil {
		_ = raw.Control(func(fd uintptr) { pid, _ = unix.GetsockoptInt(int(fd), unix.SOL_LOCAL, unix.LOCAL_PEERPID) })
	}
	return pid
}

func pickCommand(args []string) error {
	fs := flag.NewFlagSet("pick", flag.ContinueOnError)
	var o pickOptions
	fs.StringVar(&o.Title, "title", "", "")
	fs.StringVar(&o.Type, "type", "any", "")
	fs.StringVar(&o.Match, "match", "", "")
	fs.BoolVar(&o.One, "one", false, "")
	session := fs.String("session", currentSession(), "")
	size := fs.Int("size", 85, "")
	timeout := fs.Int("timeout", 0, "")
	asJSON := fs.Bool("json", false, "")
	null := fs.Bool("0", false, "")
	paths, err := parseArgs(fs, args)
	if errors.Is(err, flag.ErrHelp) {
		fmt.Print(pickText)
		return nil
	}
	if err != nil {
		return err
	}
	if len(paths) > 1 || !slices.Contains([]string{"any", "file", "dir"}, o.Type) || *size < 1 || *size > 100 || *timeout < 0 {
		return usageError{errors.New("wrong arguments; see: agfm help pick")}
	}
	if _, err := filepath.Match(o.Match, ""); err != nil {
		return usageError{fmt.Errorf("bad pattern %q", o.Match)}
	}
	if *session == "" {
		return usageError{errors.New("not in an agterm session, give --session")}
	}
	at, err := absPath(append(paths, ".")[0])
	if err != nil {
		return err
	}
	if _, err := os.Stat(at); err != nil {
		return err
	}
	b := make([]byte, 8)
	rand.Read(b)
	id := hex.EncodeToString(b)
	opts, err := json.Marshal(o)
	if err != nil {
		return err
	}
	a := newAgterm()
	a.session = *session
	if err := a.openOverlay(*size, "--role", "pick", "--at="+at, "--pick-id="+id, fmt.Sprintf("--pick-for=%d", os.Getpid()), "--pick="+string(opts)); err != nil {
		return err
	}
	a.notifyIfAway("agfm", "Choose files: "+o.Title)

	sock, err := pickSocket(id)
	if err != nil {
		return err
	}
	var c net.Conn
	for deadline := time.Now().Add(8 * time.Second); ; time.Sleep(50 * time.Millisecond) {
		if c, err = net.Dial("unix", sock); err == nil {
			break
		}
		if time.Now().After(deadline) {
			return errors.New("the window did not start")
		}
	}
	defer c.Close()
	if *timeout > 0 {
		_ = c.SetReadDeadline(time.Now().Add(time.Duration(*timeout) * time.Second))
	}
	var r pickReply
	if err := json.NewDecoder(c).Decode(&r); errors.Is(err, os.ErrDeadlineExceeded) {
		return fmt.Errorf("no answer in %d seconds", *timeout) // closing the connection closes the window
	} else if err != nil {
		r = pickReply{Cancelled: true} // closed with Cmd+W
	}
	if r.Paths == nil {
		r.Paths = []string{}
	}
	if *asJSON {
		if err := printJSON(r); err != nil {
			return err
		}
	} else {
		end := "\n"
		if *null {
			end = "\x00"
		}
		_, tty := unix.IoctlGetTermios(1, unix.TIOCGETA)
		for _, p := range r.Paths {
			if tty == nil {
				p = clean(p) // a name may hold escape sequences
			}
			fmt.Print(p, end)
		}
	}
	if r.Cancelled {
		return errUserCancelled
	}
	return nil
}
