package main

import (
	"bufio"
	"context"
	"errors"
	"fmt"
	"io/fs"
	"maps"
	"net/url"
	"os"
	"path"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"sync/atomic"
	"syscall"
	"time"
	"unicode"

	tea "github.com/charmbracelet/bubbletea"
	"github.com/charmbracelet/x/ansi"
	"golang.org/x/text/unicode/norm"
)

type entry struct {
	name  string
	dir   bool // a directory or a symlink to one
	link  bool
	exec  bool
	mode  fs.FileMode
	uid   uint32
	size  int64
	mtime time.Time
}

type (
	tickMsg     struct{}
	refreshMsg  struct{}
	viewMsg     struct{} // view.json changed
	quitMsg     struct{}
	peerQuitMsg struct{ done chan bool } // buffered
	cdMsg       struct{ dir string }
	// statusMsg ends a background action when done is set.
	statusMsg struct {
		text   string
		err    error
		done   bool
		cursor string          // entry to put the cursor on
		clear  bool            // drop the selection
		arc    *archive        // enter it
		dir    string          // where it lies, if that is not the current directory
		cd     string          // go there
		view   *viewState      // use it
		two    bool            // a second panel has started
		marks  map[string]bool // select these
	}
	progressMsg string
	sortMsg     string
	goToMsg     string
)

type panel struct {
	a    agterm
	role string
	send func(tea.Msg)

	dir      string
	dirTime  time.Time
	arc      *archive // set inside an archive; dir is then where the outermost one lies
	entries  []entry
	cursor   int
	top      int
	selected map[string]bool
	quiet    map[string]bool // selected by a pattern from outside: not for state
	told     string          // the name state may give for the cursor
	outside  bool            // another process has moved us, not a key

	cfg     config
	cfgTime time.Time
	view    viewState
	st      styles

	pv        *preview // set while this panel shows the other panel's file
	quick     bool     // the other panel shows our file
	quickBusy bool
	quickKey  string
	quickGen  atomic.Int64 // changes when quick does
	quickMu   sync.Mutex   // keeps the preview requests in order
	viewGen   int          // changes when a preview in this panel ends

	searching bool
	search    string

	w, h    int
	focused bool
	status  string
	failed  bool

	busy    bool // a dialog, an overlay or a file operation is running
	cancel  context.CancelFunc
	toShell bool
	ready   bool            // the start path is open
	fault   string          // why it is not
	life    context.Context // ends with the panel
	end     context.CancelFunc
	work    sync.WaitGroup // operations and previews
	closing bool           // tells the other panel that its quit request is real
	waiter  func(error)    // the command line waits for the operation
	start   panelOptions
	pick    *picker // set when the panel only chooses files
	prog    *tea.Program

	clicked   string // the last clicked entry
	clickedAt time.Time

	mu     sync.Mutex // guards shared, which the socket goroutine reads
	shared reply
}

func newPanel(a agterm, role, dir string) *panel {
	m := &panel{a: a, role: role, dir: dir, selected: map[string]bool{}, quiet: map[string]bool{},
		focused: role != "right", outside: true, view: loadView()}
	m.life, m.end = context.WithCancel(context.Background())
	m.loadConfig()
	return m
}

func (m *panel) loadConfig() {
	c, t, err := loadConfig()
	m.cfgTime = t
	if err != nil {
		m.fail(err)
		if m.cfg.Files != nil {
			return // keep the settings that worked
		}
	}
	m.cfg, m.st = c, newStyles(c.Colors)
}

// handle answers the other panel. It runs outside the UI goroutine.
func (m *panel) handle(r request) reply {
	m.mu.Lock()
	s := m.shared
	m.mu.Unlock()
	long := func(s string) bool { return len(s) > 4096 }
	if len(r.Args) > 10_000 || len(r.Lines) > previewLines+10 || slices.ContainsFunc(r.Args, long) || long(r.Dir) {
		return reply{Error: "the request is too long"}
	}
	switch r.Op {
	case "do":
		done := make(chan reply, 1)
		m.send(ctlMsg{r, done})
		return <-done
	case "state":
	case "refresh":
		m.send(refreshMsg{})
	case "view":
		m.send(viewMsg{})
	case "preview":
		m.send(previewReqMsg(r))
	case "quick-off":
		m.send(quickOffMsg{})
	case "cd":
		if s.Busy {
			s.Error = "the other panel is busy"
		} else {
			m.send(cdMsg{r.Dir})
		}
	case "quit": // any process can write here, so ask the other panel
		if p, err := call(m.a.session, otherRole(m.role), request{Op: "state"}); err != nil || !p.Leaving {
			s.Error = "only the other panel can close this one"
		} else {
			done := make(chan bool, 1)
			m.send(peerQuitMsg{done})
			if !<-done {
				s.Error = "the other panel is busy"
			}
		}
	default:
		s.Error = "unknown request " + r.Op
	}
	return s
}

func (m *panel) share() {
	m.mu.Lock()
	m.shared = reply{Dir: m.dir, Busy: m.busy, Archive: m.arc != nil, Ready: m.ready, Fault: m.fault, Leaving: m.closing}
	if m.arc != nil && m.arc.parent == nil {
		m.shared.File, m.shared.Inner = m.arc.file, m.arc.inner
	}
	m.mu.Unlock()
}

// load reads the directory again and puts the cursor on the named entry, or keeps it in place.
func (m *panel) load(on string) error {
	if on != "" {
		m.told = on
	} else if m.cursor < len(m.entries) {
		on = m.entries[m.cursor].name
	}
	es, mt, err := readDir(m.dir, m.view.Hidden, m.view.DirsFirst, m.view.Sort)
	if err != nil {
		return err
	}
	if m.arc != nil {
		es = m.arc.list(m.arc.inner, m.view.Hidden, m.view.DirsFirst, m.view.Sort)
	}
	if m.pick != nil {
		es = slices.DeleteFunc(es, func(e entry) bool { return !m.pick.shows(e) })
	}
	m.entries, m.dirTime = es, mt
	alive := map[string]bool{}
	for i, e := range es {
		if m.selected[e.name] {
			alive[e.name] = true
		}
		if e.name == on {
			m.cursor = i
		}
	}
	m.selected = alive
	maps.DeleteFunc(m.quiet, func(n string, _ bool) bool { return !alive[n] })
	m.cursor = max(0, min(m.cursor, len(es)-1))
	m.share()
	return nil
}

func readDir(dir string, hidden, dirsFirst bool, sort string) ([]entry, time.Time, error) {
	di, err := os.Stat(dir)
	if err != nil {
		return nil, time.Time{}, err
	}
	des, err := os.ReadDir(dir)
	if err != nil {
		return nil, time.Time{}, err
	}
	var es []entry
	for _, de := range des {
		if !hidden && strings.HasPrefix(de.Name(), ".") {
			continue
		}
		fi, err := de.Info()
		if err != nil {
			continue // removed meanwhile
		}
		e := entry{name: de.Name(), dir: fi.IsDir(), size: fi.Size(), mtime: fi.ModTime(),
			mode: fi.Mode(), link: fi.Mode()&fs.ModeSymlink != 0, exec: fi.Mode().IsRegular() && fi.Mode()&0o111 != 0}
		if st, ok := fi.Sys().(*syscall.Stat_t); ok {
			e.uid = st.Uid
		}
		if e.link {
			if t, err := os.Stat(filepath.Join(dir, e.name)); err == nil {
				e.dir = t.IsDir()
			}
		}
		es = append(es, e)
	}
	sortEntries(es, dirsFirst, sort)
	if dir != "/" {
		es = slices.Insert(es, 0, entry{name: "..", dir: true})
	}
	return es, di.ModTime(), nil
}

func (m *panel) chdir(dir, on string) {
	if err := notStaging(dir); err != nil {
		m.fail(err)
		return
	}
	old, oldArc, oldEntries, oldCursor, oldSel := m.dir, m.arc, m.entries, m.cursor, m.selected
	m.arc = nil
	m.dir, m.entries, m.cursor, m.top, m.selected = dir, nil, 0, 0, map[string]bool{}
	if m.pick != nil {
		m.recallPicks()
	}
	if err := m.load(on); err != nil {
		m.dir, m.arc, m.entries, m.cursor, m.selected = old, oldArc, oldEntries, oldCursor, oldSel
		m.fail(err)
		return
	}
	go oldArc.closeAll()
	m.status = ""
	m.endSearch()
	m.remember()
	m.announceDir()
}

// remember adds the directory to the recent ones, when the user went there to work.
func (m *panel) remember() {
	if m.pick == nil && !m.outside {
		addHistory(m.dir)
	}
}

// inArchive moves within an archive, into a nested one or back out to its parent.
func (m *panel) inArchive(a *archive, inner, on string) {
	m.arc, a.inner = a, inner
	m.entries, m.cursor, m.top, m.selected, m.status = nil, 0, 0, map[string]bool{}, ""
	m.endSearch()
	m.reload(on)
}

// title is the place the panel shows.
func (m *panel) title() string {
	if m.arc == nil {
		return shortDir(m.dir)
	}
	return clean(filepath.Join(shortDir(m.dir), m.arc.title, m.arc.inner))
}

func (m *panel) up() {
	if a := m.arc; a != nil {
		switch {
		case a.inner != "":
			m.inArchive(a, parentOf(a.inner), path.Base(a.inner))
		case a.parent != nil:
			go a.close()
			m.inArchive(a.parent, a.parent.inner, path.Base(a.member))
		default:
			m.chdir(m.dir, filepath.Base(a.file))
		}
		return
	}
	if m.dir != "/" {
		m.chdir(filepath.Dir(m.dir), filepath.Base(m.dir))
	}
}

// announceDir tells agterm the directory (OSC 7), so new sessions and the scratch start in it.
func (m *panel) announceDir() {
	host, _ := os.Hostname()
	u := url.URL{Scheme: "file", Host: host, Path: m.dir}
	fmt.Fprint(os.Stdout, "\x1b]7;"+u.String()+"\x1b\\")
}

func (m *panel) fail(err error) { m.status, m.failed = clean(err.Error()), true }
func (m *panel) say(s string)   { m.status, m.failed = clean(s), false }

func (m *panel) Init() tea.Cmd {
	m.announceDir()
	if m.pick == nil {
		addHistory(m.dir)
	}
	cmds := []tea.Cmd{m.mouse(), tick(), tea.SetWindowTitle("agfm")}
	if m.start.at != m.dir {
		cmds = append(cmds, func() tea.Msg { return goToMsg(m.start.at) })
	}
	return tea.Batch(cmds...)
}

func tick() tea.Cmd {
	return tea.Tick(time.Second, func(time.Time) tea.Msg { return tickMsg{} })
}

func (m *panel) Update(msg tea.Msg) (tea.Model, tea.Cmd) {
	cmd := m.update(msg)
	return m, tea.Batch(cmd, m.syncQuick())
}

func (m *panel) update(msg tea.Msg) tea.Cmd {
	switch msg := msg.(type) {
	case tea.WindowSizeMsg:
		m.w, m.h = msg.Width, msg.Height
		m.placePicture()
	case tea.FocusMsg:
		m.focused = true
	case tea.BlurMsg:
		m.focused = false
	case tickMsg:
		// Changes made by other programs show up within a second.
		if fi, err := os.Stat(m.dir); err != nil && m.busy { //nolint:revive // nothing to do is the point
			// The operation was started for this directory.
		} else if err != nil {
			dir := m.dir
			for err != nil && dir != "/" { // the directory is gone: go to the nearest one left
				dir = filepath.Dir(dir)
				_, err = os.Stat(dir)
			}
			m.chdir(dir, "")
		} else if !fi.ModTime().Equal(m.dirTime) {
			m.reload("")
		}
		if fi, err := os.Stat(configPath()); err == nil && !fi.ModTime().Equal(m.cfgTime) ||
			errors.Is(err, os.ErrNotExist) && !m.cfgTime.IsZero() {
			m.status = ""
			m.loadConfig()
		}
		return tea.Batch(tick(), m.reopen())
	case refreshMsg:
		m.reload("")
		return m.reopen()
	case tea.MouseMsg:
		return m.click(msg)
	case viewMsg:
		own := m.view.Sort
		m.view = loadView()
		m.status = ""
		m.loadConfig()
		m.view.Sort = own
		m.reload("")
		return m.mouse()
	case goToMsg:
		cmd := m.goTo(string(msg))
		if !m.busy {
			m.started(m.failed)
		}
		return cmd
	case ctlMsg:
		return m.control(msg)
	case sortMsg:
		m.view.Sort = string(msg)
		m.reload("")
		// Remember it for the next start; the other panel keeps its own.
		if m.pick == nil {
			if err := m.view.save(); err != nil {
				m.fail(err)
			}
		}
	case previewReqMsg:
		if msg.gen != 0 && msg.gen != m.viewGen { // stopped meanwhile
			return nil
		}
		return m.startPreview(msg)
	case previewMsg:
		if msg.of == m.pv {
			m.pv.lines, m.pv.wrap, m.pv.width = msg.lines, msg.wrap, 0
			m.pv.setPicture(msg.pic)
			m.placePicture()
		}
	case startPreviewMsg:
		return func() tea.Msg {
			if err := m.waitPeer(); err != nil {
				return statusMsg{err: err}
			}
			return quickOnMsg{}
		}
	case quickOnMsg:
		if !m.quick {
			m.toggleQuick()
		}
	case quickOffMsg:
		m.quick = false
		m.quickGen.Add(1)
	case quickSentMsg:
		m.quickBusy = false
		if msg.err != nil && m.quick && msg.gen == m.quickGen.Load() {
			m.quick = false
			m.fail(msg.err)
		}
	case cdMsg:
		if !m.busy && filepath.IsAbs(msg.dir) {
			m.outside = true
			m.chdir(filepath.Clean(msg.dir), "")
		}
	case quitMsg:
		return tea.Quit // runPanel waits for a running operation
	case peerQuitMsg:
		msg.done <- !m.busy
		if !m.busy {
			return tea.Quit
		}
	case progressMsg:
		m.say(string(msg))
	case statusMsg:
		if msg.done {
			m.busy, m.cancel = false, nil
			m.share()
			if msg.view != nil {
				m.view = *msg.view
			}
			if msg.two {
				m.start.single = false
			}
			if msg.clear {
				m.selected = map[string]bool{}
			}
			if msg.marks != nil {
				m.selected, m.quiet = msg.marks, map[string]bool{}
			}
			switch {
			case msg.arc != nil:
				if msg.arc.parent == nil {
					go m.arc.closeAll()
				}
				m.quickKey = "" // the preview may show the old contents
				if msg.dir != "" {
					m.dir = msg.dir
					m.remember()
					m.announceDir()
				}
				m.inArchive(msg.arc, msg.arc.inner, msg.cursor)
			case msg.cd != "":
				m.chdir(msg.cd, "")
			default:
				m.reload(msg.cursor)
			}
		}
		switch {
		case errors.Is(msg.err, errCancelled):
			m.say(msg.err.Error())
		case msg.err != nil:
			m.fail(msg.err)
		case msg.text != "" || msg.done:
			m.say(msg.text)
		}
		if msg.done {
			m.started(msg.err != nil)
			if m.waiter != nil {
				m.waiter(msg.err)
				m.waiter = nil
			}
			return m.mouse() // a program may have had the terminal
		}
	case tea.KeyMsg:
		// Only a key that moves the cursor, marks or previews says that the user means this file.
		here := func() string {
			if m.cursor < len(m.entries) {
				return m.title() + "\x00" + m.entries[m.cursor].name
			}
			return ""
		}
		was, place, inList := m.outside, here(), m.pv == nil && !m.searching && !m.busy
		shown := m.pv != nil // the keys are for the preview, the list is not visible
		m.outside = false
		defer func() {
			if shown || here() == place && (!inList || !slices.Contains([]string{" ", "insert", "3", "f3", "ctrl+q", "f15"}, msg.String())) {
				m.outside = was
			} else if m.cursor < len(m.entries) {
				m.told = m.entries[m.cursor].name
			}
		}()
		if msg.Type != tea.KeyRunes || msg.Paste {
			return m.key(msg)
		}
		// Fast typing arrives as one message with several runes.
		var cmds []tea.Cmd
		for _, r := range msg.Runes {
			cmds = append(cmds, m.key(tea.KeyMsg{Type: tea.KeyRunes, Runes: []rune{r}, Alt: msg.Alt}))
		}
		return tea.Batch(cmds...)
	}
	return nil
}

// started tells the waiting command line that the start path is open, or why it is not.
func (m *panel) started(failed bool) {
	if !m.ready {
		m.ready = true
		if failed {
			m.fault = m.status
		}
	}
	m.share()
}

func (m *panel) waitPeer() error {
	for range 100 {
		if _, err := call(m.a.session, otherRole(m.role), request{Op: "state"}); err == nil {
			return nil
		}
		time.Sleep(50 * time.Millisecond)
	}
	return errors.New("the other panel did not start")
}

func (m *panel) reload(on string) {
	if err := m.load(on); err != nil {
		m.fail(err)
	}
}

func (m *panel) endSearch() { m.searching, m.search = false, "" }

// Digits work as function keys, because macOS keeps F1-F12 for itself by default.
var digits = map[string]string{"1": "f1", "2": "f2", "3": "f3", "4": "f4", "5": "f5", "6": "f6",
	"7": "f7", "8": "f8", "9": "f9", "0": "f10"}

func (m *panel) key(k tea.KeyMsg) tea.Cmd {
	s := k.String()
	if k.Paste {
		return nil // pasted text must not run commands
	}
	if m.busy {
		if s == "esc" && m.cancel != nil {
			m.cancel()
		}
		return nil
	}
	if m.searching {
		switch {
		case k.Type == tea.KeyRunes && !k.Alt, k.Type == tea.KeySpace:
			if m.find(m.search+string(k.Runes)) || k.String() != " " {
				return nil
			}
			// A space that fits no name marks the found file.
			m.endSearch()
			return m.key(k)
		case s == "backspace":
			if m.search == "" {
				m.endSearch()
			} else {
				r := []rune(m.search)
				m.search = string(r[:len(r)-1])
			}
			return nil
		case s == "esc":
			m.endSearch()
			return nil
		}
		m.endSearch()
	}
	if f, ok := digits[s]; ok {
		s = f
	}
	if m.pick != nil && m.pv == nil {
		if cmd, done := m.pickKey(s); done {
			return cmd
		}
	}
	if m.pv != nil && !slices.Contains([]string{"tab", "f1", "f10", "ctrl+u", "ctrl+d", "ctrl+o"}, s) || m.pv != nil && m.start.single {
		return m.previewKey(s)
	}
	if m.arc != nil && slices.Contains([]string{"f2", "f18", "f4", "f6", "f7", "+"}, s) {
		m.fail(errReadOnly)
		return nil
	}
	page := max(1, m.rows()-1)
	switch s {
	case "up":
		m.move(-1)
	case "down":
		m.move(1)
	case "pgup", "left":
		m.move(-page)
	case "pgdown", "right":
		m.move(page)
	case "home":
		m.move(-len(m.entries))
	case "end":
		m.move(len(m.entries))
	case "enter":
		return m.enter()
	case "backspace":
		m.up()
	case "tab":
		if m.a.inOverlay {
			m.fail(errors.New("there is one panel here"))
			return nil
		}
		if m.start.single {
			dir := m.dir
			return m.background("", func(context.Context) statusMsg {
				self, err := os.Executable()
				if err == nil {
					err = m.a.openSplit(self, dir)
				}
				if err == nil {
					err = m.waitPeer()
				}
				return statusMsg{err: err, two: err == nil}
			})
		}
		return m.background("", func(context.Context) statusMsg { return statusMsg{err: m.a.focusOther()} })
	case " ", "insert":
		if e, ok := m.current(); ok {
			if m.selected[e.name] {
				delete(m.selected, e.name)
			} else {
				m.selected[e.name] = true
			}
			delete(m.quiet, e.name)
		}
		m.move(1)
	case "*":
		clear(m.quiet)
		for _, e := range m.entries {
			if e.name == ".." {
				continue
			}
			if m.selected[e.name] {
				delete(m.selected, e.name)
			} else {
				m.selected[e.name] = true
			}
		}
	case "esc":
		m.selected = map[string]bool{}
		m.status = ""
	case "/":
		m.searching = true
	case ".":
		m.view.Hidden = !m.view.Hidden
		return m.saveView()
	case "+":
		return m.compare()
	case "!":
		return m.menu(m.targetEntries())
	case ",":
		return m.fields()
	case ";":
		return m.sorting()
	case "ctrl+e", "f12":
		return m.settings()
	case "ctrl+q", "f15": // f15 is Shift+F3
		if m.start.single {
			return m.viewHere()
		}
		m.toggleQuick()
	case "ctrl+u":
		return m.background("", func(context.Context) statusMsg {
			_, err := m.a.ctl("", "session", "swap", "--target", m.a.session)
			return statusMsg{err: err}
		})
	case "~":
		if h, err := os.UserHomeDir(); err == nil {
			m.chdir(h, "")
		}
	case "=":
		dir := m.dir
		return m.background("", func(context.Context) statusMsg {
			_, err := call(m.a.session, otherRole(m.role), request{Op: "cd", Dir: dir})
			return statusMsg{err: err}
		})
	case "f1":
		return m.help()
	case "f2", "f18": // f18 is Shift+F6
		return m.rename()
	case "f3":
		return m.viewFile()
	case "f4":
		return m.edit()
	case "f5":
		return m.transfer(false)
	case "f6":
		return m.transfer(true)
	case "f7":
		return m.mkdir()
	case "f8", "delete":
		return m.trash()
	case "f9":
		return m.history()
	case "f10":
		return m.quit()
	case "ctrl+d":
		m.toShell = true
		if m.quick {
			m.toggleQuick()
		}
		return tea.Quit
	case "ctrl+o":
		return m.background("", func(context.Context) statusMsg {
			_, err := m.a.ctl("", "session", "scratch", "on", "--target", m.a.session)
			return statusMsg{err: err}
		})
	default:
		if k.Type == tea.KeyRunes && !k.Alt && unicode.IsLetter(k.Runes[0]) {
			m.searching = true
			m.find(string(k.Runes))
		}
	}
	return nil
}

func (m *panel) move(d int) { m.cursor = max(0, min(m.cursor+d, len(m.entries)-1)) }

// find moves to the first name that starts with q, or else contains it. A letter that matches
// nothing is not accepted. NFC matters: macOS often stores й as two code points.
func (m *panel) find(q string) bool {
	q = strings.ToLower(norm.NFC.String(q))
	for _, match := range []func(string, string) bool{strings.HasPrefix, strings.Contains} {
		for i, e := range m.entries {
			if match(strings.ToLower(norm.NFC.String(e.name)), q) {
				m.cursor, m.search = i, q
				return true
			}
		}
	}
	return false
}

// current is the entry under the cursor, except "..".
func (m *panel) current() (entry, bool) {
	if m.cursor >= len(m.entries) || m.entries[m.cursor].name == ".." {
		return entry{}, false
	}
	return m.entries[m.cursor], true
}

// targets are the selected entries, or the one under the cursor.
func (m *panel) targets() []string {
	var ps []string
	for _, e := range m.entries {
		if m.selected[e.name] {
			ps = append(ps, filepath.Join(m.dir, e.name))
		}
	}
	if e, ok := m.current(); ok && ps == nil {
		ps = []string{filepath.Join(m.dir, e.name)}
	}
	return ps
}

func describe(paths []string) string {
	if len(paths) == 1 {
		return filepath.Base(paths[0])
	}
	return fmt.Sprintf("%d items", len(paths))
}

// background runs f outside the UI goroutine; until it ends the panel ignores keys except Esc.
func (m *panel) background(status string, f func(context.Context) statusMsg) tea.Cmd {
	ctx, cancel := context.WithCancel(m.life)
	m.busy, m.cancel = true, cancel
	m.share()
	if status != "" {
		m.say(status)
	}
	return m.tracked(func() tea.Msg {
		defer cancel()
		r := f(ctx)
		r.done = true
		return r
	})
}

// tracked makes the panel wait for f before the process ends.
func (m *panel) tracked(f func() tea.Msg) tea.Cmd {
	return func() tea.Msg {
		m.work.Add(1)
		defer m.work.Done()
		return f()
	}
}

// finish stops operations and previews and waits until they have cleaned up. A dialog may never
// end, so there is a limit.
func (m *panel) finish() {
	m.end()
	done := make(chan struct{})
	go func() { m.work.Wait(); close(done) }()
	select {
	case <-done:
	case <-time.After(10 * time.Second):
	}
	m.arc.closeAll()
}

// tellPeer sends a request whose answer does not matter; no peer is fine.
func (m *panel) tellPeer(r request) { _, _ = call(m.a.session, otherRole(m.role), r) }

func (m *panel) notifyPeer() {
	m.tellPeer(request{Op: "refresh"})
}

func (m *panel) enter() tea.Cmd {
	if m.cursor >= len(m.entries) {
		return nil
	}
	e := m.entries[m.cursor]
	switch {
	case e.name == "..":
		m.up()
	case e.dir && m.arc != nil:
		m.inArchive(m.arc, m.arc.path(e.name), "")
	case e.dir:
		m.chdir(filepath.Join(m.dir, e.name), "")
	default:
		return m.program(e, func(r rule) string { return r.Open })
	}
	return nil
}

// copyOut is F5 inside an archive.
func (m *panel) copyOut() tea.Cmd {
	es := m.targetEntries()
	if es == nil {
		return nil
	}
	a, files, dir := m.arc, m.files(es), m.dir
	var size int64
	for _, p := range files.members {
		n, _ := a.size(p)
		size += n
	}
	return m.background("", func(ctx context.Context) statusMsg {
		dst, err := m.peerDir(dir)
		if err != nil {
			return statusMsg{err: err}
		}
		if !m.start.single {
			if ok, err := m.a.confirm("Copy "+describeEntries(es)+" out of the archive?", human(size)+" to "+dst, "Copy"); err != nil || !ok {
				return statusMsg{err: err}
			}
		}
		m.send(progressMsg("Unpacking " + describeEntries(es) + " (Esc cancels)"))
		n, err := a.copyOut(ctx, files.members, dst, m.copier("Unpack", false))
		m.notifyPeer()
		text := fmt.Sprintf("copied %d of %d", n, len(es))
		if errors.Is(err, errCancelled) {
			return statusMsg{text: err.Error() + ", " + text}
		}
		return statusMsg{text: text, err: err, clear: err == nil}
	})
}

func (m *panel) transfer(move bool) tea.Cmd {
	if m.arc != nil {
		return m.copyOut()
	}
	srcs := m.targets()
	if srcs == nil {
		return nil
	}
	verb, past := "Copy", "copied"
	if move {
		verb, past = "Move", "moved"
	}
	dir := m.dir
	return m.background("", func(ctx context.Context) statusMsg {
		if !m.start.single {
			if p, err := call(m.a.session, otherRole(m.role), request{Op: "state"}); err == nil && p.Archive {
				return m.addToArchive(ctx, p.File, p.Inner, srcs, move)
			}
		}
		dst, err := m.peerDir(dir)
		if err != nil {
			return statusMsg{err: err}
		}
		if !m.start.single { // otherwise the user has just typed the directory
			if ok, err := m.a.confirm(verb+" "+describe(srcs)+"?", "to "+dst, verb); err != nil || !ok {
				return statusMsg{err: err}
			}
		}
		n, err := m.copier(verb, move).run(ctx, srcs, dst)
		m.notifyPeer()
		text := fmt.Sprintf("%s %d of %d", past, n, len(srcs))
		if errors.Is(err, errCancelled) {
			return statusMsg{text: err.Error() + ", " + text}
		}
		if err != nil {
			err = fmt.Errorf("%w (%s)", err, text)
		}
		return statusMsg{text: text, err: err, clear: err == nil}
	})
}

func (m *panel) trash() tea.Cmd {
	if m.arc != nil {
		return m.removeFromArchive()
	}
	ps := m.targets()
	if ps == nil {
		return nil
	}
	return m.background("", func(context.Context) statusMsg {
		ok, err := m.a.confirm("Move "+describe(ps)+" to the Trash?", "from "+filepath.Dir(ps[0]), "Trash")
		if err != nil || !ok {
			return statusMsg{err: err}
		}
		err = trash(ps...)
		m.notifyPeer()
		return statusMsg{text: describe(ps) + " moved to the Trash", err: err}
	})
}

func (m *panel) mkdir() tea.Cmd {
	dir := m.dir
	return m.background("", func(context.Context) statusMsg {
		name, ok, err := m.a.input("New directory", "")
		if err != nil || !ok {
			return statusMsg{err: err}
		}
		if err = validName(name); err == nil {
			err = os.Mkdir(filepath.Join(dir, name), 0o755)
		}
		m.notifyPeer()
		return statusMsg{err: err, cursor: name}
	})
}

func (m *panel) rename() tea.Cmd {
	if len(m.selected) > 1 {
		return m.renameMany()
	}
	e, ok := m.current()
	if !ok {
		return nil
	}
	dir := m.dir
	return m.background("", func(context.Context) statusMsg {
		name, ok, err := m.a.input("Rename "+e.name, e.name)
		if err != nil || !ok || name == e.name {
			return statusMsg{err: err}
		}
		err = rename(dir, e.name, name)
		m.notifyPeer()
		return statusMsg{err: err, cursor: name}
	})
}

func (m *panel) viewFile() tea.Cmd {
	e, ok := m.current()
	if !ok {
		return nil
	}
	if e.dir && m.arc != nil {
		size, files := m.arc.size(m.arc.path(e.name))
		m.say(fmt.Sprintf("%s: %s in %d files", e.name, human(size), files))
		return nil
	}
	full := filepath.Join(m.dir, e.name)
	if e.dir {
		return m.background("counting "+e.name+" (Esc cancels)", func(ctx context.Context) statusMsg {
			size, files, err := dirSize(ctx, full)
			return statusMsg{text: fmt.Sprintf("%s: %s in %d files", e.name, human(size), files), err: err}
		})
	}
	if m.pick != nil { // it runs no programs
		return m.viewHere()
	}
	return m.program(e, func(r rule) string { return r.View })
}

func (m *panel) edit() tea.Cmd {
	e, ok := m.current()
	if !ok || e.dir {
		return nil
	}
	return m.program(e, func(r rule) string { return r.Edit })
}

// program runs what the config sets for this file name.
func (m *panel) program(e entry, field func(rule) string) tea.Cmd {
	files, dir, cfg := m.files([]entry{e}), m.dir, m.cfg
	command := cfg.lookup(e.name, field)
	if command == "@menu" {
		return m.menu([]entry{e})
	}
	return m.background("", func(ctx context.Context) statusMsg {
		return m.run(ctx, cfg, command, false, dir, files)
	})
}

// settings opens the config in the editor and applies it when the editor closes.
func (m *panel) settings() tea.Cmd {
	cfg := m.cfg
	return m.background("", func(ctx context.Context) statusMsg {
		p, err := ensureConfig()
		if err != nil {
			return statusMsg{err: err}
		}
		edit := cfg.lookup(filepath.Base(p), func(r rule) string { return r.Edit })
		st := m.run(ctx, cfg, edit, false, filepath.Dir(p), fileSet{paths: []string{p}, members: []string{p}})
		if st.err == nil {
			if _, _, st.err = loadConfig(); st.err == nil {
				st.text = "settings applied"
			}
			m.send(viewMsg{}) // reads both the config and the columns
			m.tellPeer(request{Op: "view"})
		}
		return st
	})
}

func (m *panel) focusSelf() tea.Cmd {
	return m.background("", func(context.Context) statusMsg {
		all, err := m.a.surfaces()
		if err == nil {
			_, err = m.a.ctl("", "session", "focus", all[m.a.paneID].Kind, "--target", m.a.session)
		}
		if err != nil && strings.Contains(err.Error(), "has no split") {
			err = nil // a single panel has the keyboard anyway
		}
		return statusMsg{err: err}
	})
}

func (m *panel) history() tea.Cmd {
	return m.background("", func(context.Context) statusMsg {
		dir, err := m.a.pickDir(readHistory())
		if err != nil || dir == "" {
			return statusMsg{err: err}
		}
		if rest, ok := strings.CutPrefix(dir, "~"); ok {
			if h, err := os.UserHomeDir(); err == nil {
				dir = h + rest
			}
		}
		if !filepath.IsAbs(dir) {
			return statusMsg{err: fmt.Errorf("%s: need an absolute path", dir)}
		}
		if _, err := os.ReadDir(dir); err != nil {
			return statusMsg{err: err}
		}
		return statusMsg{cd: filepath.Clean(dir)}
	})
}

func (m *panel) quit() tea.Cmd {
	m.closing = true
	m.share()
	if _, err := call(m.a.session, otherRole(m.role), request{Op: "quit"}); err != nil && strings.Contains(err.Error(), "busy") {
		m.closing = false
		m.share()
		m.fail(err)
		return nil
	}
	return tea.Quit
}

func (m *panel) help() tea.Cmd {
	if m.a.inOverlay {
		text := helpText
		if m.pick != nil {
			text = pickText
		}
		return m.startPreview(previewReqMsg(request{Title: "Help", Lines: strings.Split(text, "\n"), local: true}))
	}
	return m.background("", func(context.Context) statusMsg {
		dir, err := cacheDir()
		p := filepath.Join(dir, "help.md")
		if err == nil {
			err = os.WriteFile(p, []byte(helpText), 0o600)
		}
		if err == nil {
			err = m.a.overlay(false, "--markdown="+p, "--size-percent", "70")
		}
		return statusMsg{err: err}
	})
}

func dirSize(ctx context.Context, root string) (size int64, files int, err error) {
	if resolved, err := filepath.EvalSymlinks(root); err == nil {
		root = resolved
	}
	err = filepath.WalkDir(root, func(_ string, d fs.DirEntry, err error) error {
		if ctx.Err() != nil {
			return errCancelled
		}
		if err != nil || d.IsDir() {
			return nil // unreadable parts are not counted
		}
		if fi, err := d.Info(); err == nil {
			size += fi.Size()
			files++
		}
		return nil
	})
	return size, files, err
}

// History: one directory per line, newest last. Both panels append to it.

func historyPath() string {
	d, err := os.UserConfigDir()
	if err != nil {
		return ""
	}
	return filepath.Join(d, "agfm", "history")
}

func addHistory(dir string) {
	p := historyPath()
	if p == "" || hasControl(dir) || os.MkdirAll(filepath.Dir(p), 0o700) != nil {
		return
	}
	if f, err := os.OpenFile(p, os.O_APPEND|os.O_CREATE|os.O_WRONLY, 0o600); err == nil {
		fmt.Fprintln(f, dir)
		f.Close()
	}
}

func readHistory() []string {
	f, err := os.Open(historyPath())
	if err != nil {
		return nil
	}
	defer f.Close()
	var all, out []string
	for sc := bufio.NewScanner(f); sc.Scan(); {
		all = append(all, sc.Text())
	}
	seen := map[string]bool{}
	for _, d := range slices.Backward(all) {
		if len(out) == 200 {
			break
		}
		if !seen[d] {
			seen[d] = true
			out = append(out, d)
		}
	}
	return out
}

func shortDir(dir string) string {
	if h, err := os.UserHomeDir(); err == nil {
		if rest, ok := strings.CutPrefix(dir, h); ok && (rest == "" || rest[0] == '/') {
			dir = "~" + rest
		}
	}
	return clean(dir)
}

// fit pads or cuts s to exactly w cells. keepEnd cuts the beginning, which suits paths.
func fit(s string, w int, keepEnd bool) string {
	n := ansi.StringWidth(s)
	if n > w {
		if keepEnd {
			s = ansi.TruncateLeft(s, n-w+1, "…")
		} else {
			s = ansi.Truncate(s, w, "…")
		}
		n = ansi.StringWidth(s)
	}
	return s + strings.Repeat(" ", max(0, w-n))
}

// clean makes a file name safe to print: a name may hold escape sequences.
func clean(s string) string {
	return strings.Map(func(r rune) rune {
		if unicode.IsControl(r) {
			return '?'
		}
		return r
	}, norm.NFC.String(s))
}

func hasControl(s string) bool { return strings.ContainsFunc(s, unicode.IsControl) }

func human(n int64) string {
	if n < 1024 {
		return fmt.Sprintf("%d", n)
	}
	f, i := float64(n), -1
	for f >= 1024 && i < 5 {
		f /= 1024
		i++
	}
	if f < 10 {
		return fmt.Sprintf("%.1f%c", f, "KMGTPE"[i])
	}
	return fmt.Sprintf("%.0f%c", f, "KMGTPE"[i])
}
