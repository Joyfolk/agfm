package main

import (
	"bytes"
	"context"
	"encoding/hex"
	"fmt"
	"image"
	_ "image/gif"
	_ "image/jpeg"
	_ "image/png"
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"strings"
	"sync"
	"syscall"
	"time"

	tea "github.com/charmbracelet/bubbletea"
	"github.com/charmbracelet/x/ansi"
)

const (
	previewBytes = 512 << 10
	previewLines = 5000
	sfDataless   = 0x40000000 // <sys/stat.h>: the content is in the cloud, reading downloads it
)

// preview is the content of the other panel's current file, shown instead of this panel's list.
type preview struct {
	path   string
	title  string
	lines  []string
	wrap   bool
	width  int      // width the wrapped lines were made for
	out    []string // lines as drawn
	top    int
	cancel context.CancelFunc
	pic    *picture
}

func (p *preview) setPicture(pic *picture) {
	if p.pic != nil {
		os.Stdout.WriteString(p.pic.remove())
	}
	p.pic = pic
}

// placePicture sends the picture to the terminal, or resizes it. One Write call cannot mix with the
// renderer's output: os.File serializes them.
func (m *panel) placePicture() {
	if m.pv != nil && m.pv.pic != nil && m.w > 0 {
		os.Stdout.WriteString(m.pv.pic.place(m.w, m.h-4)) // path, blank line, info, bottom line
		m.pv.width = 0
	}
}

type (
	previewReqMsg request // from the other panel; without a title it ends the preview
	previewMsg    struct {
		of    *preview
		lines []string
		wrap  bool
		pic   *picture
	}
	quickOffMsg     struct{}
	quickOnMsg      struct{}
	startPreviewMsg struct{} // the other panel is being started
	quickSentMsg    struct {
		err error
		gen int64
	}
)

func (m *panel) startPreview(r previewReqMsg) tea.Cmd {
	if r.Title == "" {
		m.stopPreview()
		return nil
	}
	old := m.pv
	if old != nil {
		old.cancel()
	}
	if r.Dir != "" && !filepath.IsAbs(r.Dir) {
		return nil
	}
	m.endSearch() // its keys now scroll the preview
	ctx, cancel := context.WithTimeout(m.life, 5*time.Second)
	path := r.Dir
	pv := &preview{path: path, title: r.Title, cancel: cancel}
	if old != nil && old.title == r.Title { // the same file changed: keep the place
		pv.top, pv.lines, pv.wrap, pv.pic = old.top, old.lines, old.wrap, old.pic
	} else if old != nil {
		old.setPicture(nil)
	}
	m.pv = pv
	command := r.Cmd
	if !r.local && !ownPreview(command) {
		command = safePreview(filepath.Base(path)) // the socket does not choose what runs
	}
	hidden, first, big := m.view.Hidden, m.view.DirsFirst, m.cfg.bigArchive
	return m.tracked(func() tea.Msg {
		defer cancel()
		if len(r.Lines) > 0 {
			return previewMsg{pv, textLines(strings.Join(r.Lines, "\n"), true), !r.Cut, nil}
		}
		if path == "" {
			return previewMsg{pv, nil, true, nil}
		}
		lines, wrap, pic := loadPreview(ctx, path, command, hidden, first, big)
		return previewMsg{pv, lines, wrap, pic}
	})
}

// builtin are the settings without the user's file. Its preview commands only print a file.
var builtin = sync.OnceValue(builtinConfig)

func safePreview(name string) string {
	return builtin().lookup(name, func(r rule) string { return r.Preview })
}

// ownPreview tells the previews made by agfm itself from commands.
func ownPreview(c string) bool { return c == "" || c == "@picture" || c == "@archive" }

// previewCommand is what shows a file. A command from the user's settings runs only when the user
// has moved the cursor there: another process must not start it.
func (m *panel) previewCommand(name string) string {
	c := m.cfg.lookup(name, func(r rule) string { return r.Preview })
	if (m.outside || m.pick != nil) && !ownPreview(c) {
		return safePreview(name)
	}
	return c
}

func (m *panel) stopPreview() {
	m.viewGen++
	if m.pv != nil {
		m.pv.cancel()
		m.pv.setPicture(nil)
		m.pv = nil
	}
}

func (p *preview) layout(w int) []string {
	if p.width == w {
		return p.out
	}
	p.width, p.out = w, nil
	if p.pic != nil {
		p.out = append(p.pic.lines(w), "")
	}
	for _, l := range p.lines {
		if p.wrap {
			p.out = append(p.out, strings.Split(ansi.Hardwrap(l, w, true), "\n")...)
		} else {
			p.out = append(p.out, ansi.Truncate(l, w, "…")+"\x1b[m")
		}
	}
	return p.out
}

func loadPreview(ctx context.Context, path, command string, hidden, dirsFirst bool, big int64) (lines []string, wrap bool, pic *picture) {
	fi, err := os.Stat(path)
	if err != nil {
		return []string{clean(err.Error())}, true, nil
	}
	if fi.IsDir() {
		es, _, err := readDir(path, hidden, dirsFirst, "name")
		if err != nil {
			return []string{clean(err.Error())}, true, nil
		}
		for _, e := range es {
			if e.name == ".." {
				continue
			}
			n := clean(e.name)
			if e.dir {
				n += "/"
			}
			lines = append(lines, n)
		}
		if lines == nil {
			lines = []string{"(empty directory)"}
		}
		return lines, false, nil
	}
	if !fi.Mode().IsRegular() {
		return []string{"not a regular file: " + fi.Mode().String()}, true, nil
	}
	if st, ok := fi.Sys().(*syscall.Stat_t); ok && st.Flags&sfDataless != 0 {
		return []string{"not downloaded from the cloud"}, true, nil
	}
	if fi.Size() == 0 {
		return []string{"(empty file)"}, true, nil
	}
	info := human(fi.Size()) + ", " + fi.ModTime().Format("2006-01-02 15:04")
	if command == "@archive" {
		return archiveLines(ctx, path, big), false, nil
	}
	if command == "@picture" {
		if pic, err := thumbnail(ctx, path); err == nil {
			return []string{info}, true, pic
		}
		command = "" // no thumbnail: show what the file is
	}
	f, err := os.Open(path)
	if err != nil {
		return []string{clean(err.Error())}, true, nil
	}
	defer f.Close()
	head, err := io.ReadAll(io.LimitReader(f, previewBytes))
	if err != nil {
		return []string{clean(err.Error())}, true, nil
	}
	binary := bytes.IndexByte(head[:min(len(head), 8192)], 0) >= 0
	// A command set for a type (an archive lister) also gets binary files; bat, the default, does not.
	if command != "" && fi.Size() <= previewBytes*20 && (!binary || !strings.HasPrefix(command, "bat ")) &&
		(!strings.HasPrefix(command, "bat ") || fi.Size() <= previewBytes) {
		args := shellArgs(command, filepath.Dir(path), path)
		cmd := exec.CommandContext(ctx, args[0], args[1:]...)
		var out limited
		cmd.Stdout = &out
		if err := runQuiet(cmd, false); err == nil && out.String() != "" {
			return textLines(out.String(), true), false, nil
		}
	}
	if binary {
		if c, kind, err := image.DecodeConfig(bytes.NewReader(head)); err == nil {
			return []string{fmt.Sprintf("%s image, %d×%d", kind, c.Width, c.Height), info}, true, nil
		}
		return append([]string{"binary, " + info, ""}, textLines(hex.Dump(head[:min(len(head), 4096)]), false)...), false, nil
	}
	lines = textLines(string(head), false)
	if fi.Size() > int64(len(head)) {
		lines = append(lines, "", "… the first "+human(int64(len(head)))+" of "+human(fi.Size()))
	}
	return lines, true, nil
}

var sgrRE = regexp.MustCompile("\x1b\\[[0-9;:]*m")

// textLines makes content safe to draw. With colors it keeps color sequences and nothing else.
func textLines(s string, colors bool) []string {
	s = strings.ToValidUTF8(strings.ReplaceAll(s, "\r\n", "\n"), "?")
	s = strings.ReplaceAll(strings.TrimSuffix(s, "\n"), "\t", "    ")
	lines := strings.Split(s, "\n")
	if len(lines) > previewLines {
		lines = append(lines[:previewLines], "…")
	}
	for i, l := range lines {
		if !colors {
			lines[i] = clean(l)
			continue
		}
		var b strings.Builder
		at := 0
		for _, r := range sgrRE.FindAllStringIndex(l, -1) {
			b.WriteString(clean(l[at:r[0]]) + l[r[0]:r[1]])
			at = r[1]
		}
		lines[i] = b.String() + clean(l[at:])
	}
	return lines
}

// syncQuick tells the other panel what to show. One request runs at a time; when it returns the
// newest cursor position is sent, so holding an arrow key does not queue up work.
func (m *panel) syncQuick() tea.Cmd {
	if !m.quick || m.quickBusy || m.cursor >= len(m.entries) {
		return nil
	}
	e := m.entries[m.cursor]
	dir, title := m.dir, m.title()
	if e.name != ".." {
		title = filepath.Join(title, e.name)
		dir = filepath.Join(dir, e.name)
	}
	command := m.previewCommand(e.name)
	key := title + "\x00" + e.mtime.String() + "\x00" + command
	if key == m.quickKey {
		return nil
	}
	m.quickKey, m.quickBusy = key, true
	req := request{Op: "preview", Dir: dir, Title: title, Cmd: command}
	own := !ownPreview(command) && command != safePreview(e.name) // the other panel would not run it
	hidden, first, big := m.view.Hidden, m.view.DirsFirst, m.cfg.bigArchive
	gen := m.quickGen.Load()
	arc, member := m.arc, ""
	if arc != nil {
		member = arc.inner
		if e.name != ".." {
			member = arc.path(e.name)
		}
	}
	return m.tracked(func() tea.Msg {
		if arc != nil {
			req.Dir, req.Lines = arc.preview(m.life, member)
		}
		if own && len(req.Lines) == 0 {
			ctx, cancel := context.WithTimeout(m.life, 5*time.Second)
			defer cancel()
			lines, wrap, _ := loadPreview(ctx, req.Dir, command, hidden, first, big)
			req.Lines, req.Cut = lines, !wrap
		}
		m.quickMu.Lock()
		defer m.quickMu.Unlock()
		if m.quickGen.Load() != gen { // turned off meanwhile
			return quickSentMsg{gen: gen}
		}
		_, err := call(m.a.session, otherRole(m.role), req)
		return quickSentMsg{err, gen}
	})
}

// preview extracts a file for the other panel, or describes what cannot be shown as a file.
func (a *archive) preview(ctx context.Context, member string) (file string, lines []string) {
	if n := a.nodes[member]; n == nil || n.dir {
		lines = a.tree(nil, member, "")
		if lines == nil {
			lines = []string{"(empty directory)"}
		}
		return "", lines[:min(len(lines), 500)]
	}
	ctx, cancel := context.WithTimeout(ctx, 10*time.Second)
	defer cancel()
	file, err := a.extract(ctx, member)
	if err != nil {
		return "", []string{clean(err.Error())}
	}
	return file, nil
}

// viewHere shows the file under the cursor in this panel, when there is no other one.
func (m *panel) viewHere() tea.Cmd {
	e, ok := m.current()
	if !ok {
		return nil
	}
	req := request{Dir: filepath.Join(m.dir, e.name), Title: filepath.Join(m.title(), e.name), Cmd: m.previewCommand(e.name), local: true}
	m.viewGen++
	req.gen = m.viewGen
	arc, member := m.arc, ""
	if arc != nil {
		member = arc.path(e.name)
	}
	return m.tracked(func() tea.Msg {
		if arc != nil {
			req.Dir, req.Lines = arc.preview(m.life, member)
		}
		return previewReqMsg(req)
	})
}

func (m *panel) toggleQuick() {
	m.quick, m.quickKey = !m.quick, ""
	m.quickGen.Add(1)
	if !m.quick {
		m.endPeerPreview()
	}
}

func (m *panel) endPeerPreview() {
	gen := m.quickGen.Load()
	go func() {
		m.quickMu.Lock()
		defer m.quickMu.Unlock()
		if m.quickGen.Load() == gen {
			call(m.a.session, otherRole(m.role), request{Op: "preview"})
		}
	}()
}

func (m *panel) previewKey(s string) tea.Cmd {
	page := max(1, m.h-3)
	switch s {
	case "up":
		m.pv.top--
	case "down", "enter":
		m.pv.top++
	case "pgup", "left":
		m.pv.top -= page
	case "pgdown", "right", " ":
		m.pv.top += page
	case "home":
		m.pv.top = 0
	case "end":
		m.pv.top = 1 << 30
	case "esc", "ctrl+q", "f15", "f3", "f10", "backspace":
		m.stopPreview()
		go call(m.a.session, otherRole(m.role), request{Op: "quick-off"})
	}
	return nil
}

func (m *panel) previewView() string {
	rows := max(1, m.h-2)
	out := m.pv.layout(m.w)
	m.pv.top = max(0, min(m.pv.top, len(out)-rows))
	var b strings.Builder
	b.WriteString(m.header(clean(m.pv.title)) + "\n")
	for i := m.pv.top; i < m.pv.top+rows; i++ {
		if i < len(out) {
			b.WriteString(out[i])
		}
		b.WriteByte('\n')
	}
	pos := ""
	if len(out) > rows {
		pos = fmt.Sprintf("  %d%%", (m.pv.top+rows)*100/len(out))
	}
	b.WriteString(dimStyle.Render(fit("view"+pos+"  Esc: back to files", m.w, false)))
	return b.String()
}
