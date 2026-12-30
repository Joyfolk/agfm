package main

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"io"
	"maps"
	"os"
	"os/exec"
	"path"
	"path/filepath"
	"regexp"
	"slices"
	"strings"
	"syscall"

	tea "github.com/charmbracelet/bubbletea"
	"golang.org/x/sys/unix"
	"golang.org/x/text/unicode/norm"
)

// Operations on several files, beside copying and the Trash.

// copier is a transfer that asks and reports in this panel.
func (m *panel) copier(verb string, move bool) transfer {
	label := verb
	return transfer{move: move, resolve: m.a.conflict, merge: m.a.conflictDirs,
		progress: func(i, n int, name string) {
			label = fmt.Sprintf("%s %d/%d %s", verb, i, n, name)
			m.send(progressMsg(label + " (Esc cancels)"))
		},
		bytes: func(done, total int64) { m.bytes(label)(done, total) }}
}

func (m *panel) bytes(label string) func(done, total int64) {
	return func(done, total int64) { m.send(progressMsg(label + ": " + amount(done, total) + " (Esc cancels)")) }
}

// ended is the result of an operation that did n of all.
func ended(past string, n, all int, err error) statusMsg {
	text := fmt.Sprintf("%s %d of %d", past, n, all)
	if errors.Is(err, errCancelled) {
		return statusMsg{text: err.Error() + ", " + text}
	}
	return statusMsg{text: text, err: err, clear: err == nil}
}

// addToArchive is F5 and F6 when the other panel is in an archive.
func (m *panel) addToArchive(ctx context.Context, file, inner string, srcs []string, move bool) statusMsg {
	if file == "" {
		return statusMsg{err: errors.New("the other panel is in an archive inside another archive, which cannot be changed")}
	}
	verb, past := "Copy", "copied"
	if move {
		verb, past = "Move", "moved"
	}
	to := path.Join(file, inner)
	if ok, err := m.a.confirm(verb+" "+describe(srcs)+" into the archive?", "to "+to+" (the old archive goes to the Trash)", verb); err != nil || !ok {
		return statusMsg{err: err}
	}
	m.send(progressMsg("Reading the archive (Esc cancels)"))
	var left []string // skipped by the user
	c := arcChange{file: file, inner: inner, srcs: srcs, report: m.bytes("Writing the archive"), resolve: m.a.conflict,
		skipped: func(src string) { left = append(left, src) }}
	var before map[string]os.FileInfo
	if move {
		var err error
		if before, err = snapshot(ctx, srcs); err != nil {
			return statusMsg{err: err}
		}
	}
	n, err := c.run(ctx)
	if err == nil && move && n > 0 {
		var now map[string]os.FileInfo
		now, err = snapshot(ctx, srcs)
		if err == nil && !maps.EqualFunc(before, now, sameState) {
			err = errors.New("files have changed meanwhile")
		}
		if err == nil {
			err = trash(slices.DeleteFunc(slices.Clone(srcs), func(s string) bool { return slices.Contains(left, s) })...)
		}
		if err != nil {
			err = fmt.Errorf("copied, but the source stays: %w", err)
		}
	}
	m.notifyPeer()
	return ended(past, n, len(srcs), err)
}

// snapshot is the state of the files under srcs.
func snapshot(ctx context.Context, srcs []string) (map[string]os.FileInfo, error) {
	all := map[string]os.FileInfo{}
	for _, s := range srcs {
		err := filepath.WalkDir(s, func(p string, d os.DirEntry, err error) error {
			if ctx.Err() != nil {
				return errCancelled
			}
			if err != nil {
				return err
			}
			all[p], err = d.Info()
			return err
		})
		if err != nil {
			return nil, err
		}
	}
	return all, nil
}

// removeFromArchive is F8 inside an archive.
func (m *panel) removeFromArchive() tea.Cmd {
	es := m.targetEntries()
	if es == nil {
		return nil
	}
	if m.arc.parent != nil {
		m.fail(errors.New("an archive inside another archive cannot be changed"))
		return nil
	}
	c := arcChange{file: m.arc.file, seen: m.arc.fi, remove: m.files(es).members, report: m.bytes("Writing the archive")}
	return m.background("", func(ctx context.Context) statusMsg {
		ok, err := m.a.confirm("Delete "+describeEntries(es)+" from the archive?", "The old archive goes to the Trash", "Delete")
		if err != nil || !ok {
			return statusMsg{err: err}
		}
		m.send(progressMsg("Reading the archive (Esc cancels)"))
		n, err := c.run(ctx)
		m.notifyPeer()
		return ended("deleted", n, len(es), err)
	})
}

// reopen reads the archive of the panel again after a change on the disk.
func (m *panel) reopen() tea.Cmd {
	if m.arc == nil || m.busy {
		return nil
	}
	root := m.arc
	for root.parent != nil {
		root = root.parent
	}
	fi, err := os.Stat(root.file)
	if err != nil || sameState(fi, root.fi) {
		return nil
	}
	inner, on, text, limit, dir := root.inner, "", m.status, m.cfg.bigArchive, m.dir
	if m.failed {
		text = ""
	}
	if e, ok := m.current(); ok {
		on = e.name
	}
	return m.background("", func(ctx context.Context) statusMsg {
		a, err := openArchive(ctx, root.file, root.title, limit)
		if err != nil {
			return statusMsg{err: fmt.Errorf("the archive has changed: %w", err), cd: dir} // not the old list
		}
		for a.inner = inner; a.inner != "" && (a.nodes[a.inner] == nil || !a.nodes[a.inner].dir); {
			a.inner = parentOf(a.inner)
		}
		return statusMsg{arc: a, cursor: on, text: text}
	})
}

// compress is the action @compress: a new archive in the same directory.
func (m *panel) compress(ctx context.Context, dir string, paths []string) statusMsg {
	name := filepath.Base(dir)
	if len(paths) == 1 || name == "/" {
		name = filepath.Base(paths[0])
	}
	name, ok, err := m.a.input("Compress to (.zip, .tar, .tar.gz)", name+".zip")
	if err != nil || !ok {
		return statusMsg{err: errors.Join(err, errCancelled)}
	}
	m.send(progressMsg("Compressing (Esc cancels)"))
	return statusMsg{err: compress(ctx, paths, dir, name, m.bytes("Compressing")), cursor: name, clear: true}
}

var modeRE = regexp.MustCompile(`^([0-7]{3,4}|[ugoa]*[-+=][rwxXst]*(,[ugoa]*[-+=][rwxXst]*)*)$`)

// chmod is the action @chmod. It changes the files themselves, not what is in the directories.
func (m *panel) chmod(ctx context.Context, paths []string) statusMsg {
	old := ""
	for i, p := range paths {
		fi, err := os.Lstat(p)
		if err != nil {
			return statusMsg{err: err}
		}
		if fi.Mode()&os.ModeSymlink != 0 {
			return statusMsg{err: fmt.Errorf("%s is a link: change the file it leads to", filepath.Base(p))}
		}
		mode := fmt.Sprintf("%03o", fi.Sys().(*syscall.Stat_t).Mode&0o7777)
		if i == 0 {
			old = mode
		} else if mode != old {
			old = "" // the loop goes on: it also looks for links
		}
	}
	mode, ok, err := m.a.input("Permissions of "+describe(paths)+", like 644 or u+x", old)
	if err != nil || !ok {
		return statusMsg{err: errors.Join(err, errCancelled)}
	}
	if !modeRE.MatchString(mode) {
		return statusMsg{err: fmt.Errorf("%q is not a mode like 644 or u+x", mode)}
	}
	// -h: a file that became a link meanwhile is not followed.
	out, err := exec.CommandContext(ctx, "/bin/chmod", append([]string{"-h", "--", mode}, paths...)...).CombinedOutput()
	if err != nil {
		err = fmt.Errorf("%w: %s", err, strings.TrimSpace(string(out)))
	}
	return statusMsg{err: err}
}

// renameMany opens the names of the selected files in the editor, one per line.
func (m *panel) renameMany() tea.Cmd {
	var from []string
	for _, e := range m.entries {
		if m.selected[e.name] {
			if hasControl(e.name) {
				m.fail(fmt.Errorf("%s has control characters: rename it alone", e.name))
				return nil
			}
			from = append(from, e.name)
		}
	}
	dir, cfg := m.dir, m.cfg
	return m.background("", func(ctx context.Context) statusMsg {
		to, err := m.editNames(ctx, cfg, dir, from)
		if err != nil {
			return statusMsg{err: err}
		}
		n, err := renameAll(dir, from, to)
		m.notifyPeer()
		if n == 0 && err == nil {
			return statusMsg{text: "no name was changed"}
		}
		return statusMsg{text: fmt.Sprintf("renamed %d", n), err: err, clear: err == nil}
	})
}

func (m *panel) editNames(ctx context.Context, cfg config, dir string, names []string) ([]string, error) {
	tmp, err := newLocked("", ".agfm-names-*") // no panel puts files there meanwhile
	if err != nil {
		return nil, err
	}
	list := filepath.Join(tmp.dir, "names.txt")
	defer func() { // only what belongs here: anything else stays, with the directory
		os.Remove(list)
		os.Remove(list + "~")
		_ = unix.Rmdir(tmp.dir)
		tmp.lock.Close()
	}()
	if err := os.WriteFile(list, []byte(strings.Join(names, "\n")+"\n"), 0o600); err != nil {
		return nil, err
	}
	edit := cfg.lookup("names.txt", func(r rule) string { return r.Edit })
	if strings.HasPrefix(edit, "!") || strings.HasPrefix(edit, "@") {
		edit = "vim" // a GUI program returns before the user has finished
	}
	if st := m.run(ctx, cfg, edit, false, dir, fileSet{paths: []string{list}, members: []string{list}}); st.err != nil {
		return nil, st.err
	}
	b, err := os.ReadFile(list)
	if err != nil {
		return nil, err
	}
	return strings.Split(strings.TrimRight(strings.ReplaceAll(string(b), "\r\n", "\n"), "\n"), "\n"), nil
}

// renameAll renames from[i] to to[i]. It checks everything first, and renames in an order in which
// no name is taken; names that change places go through a temporary one.
func renameAll(dir string, from, to []string) (int, error) {
	if len(from) != len(to) {
		return 0, fmt.Errorf("%d lines instead of %d; nothing was renamed", len(to), len(from))
	}
	key := func(s string) string { return strings.ToLower(norm.NFC.String(s)) } // as most volumes compare
	es, err := os.ReadDir(dir)
	if err != nil {
		return 0, err
	}
	taken := map[string]bool{}
	for _, e := range es {
		if !slices.Contains(from, e.Name()) {
			taken[key(e.Name())] = true
		}
	}
	type step struct{ from, to string }
	count := 0
	var todo []step
	for i := range to {
		if err := validName(to[i]); err != nil {
			return 0, fmt.Errorf("line %d: %w; nothing was renamed", i+1, err)
		}
		if hasControl(to[i]) {
			return 0, fmt.Errorf("line %d has control characters; nothing was renamed", i+1)
		}
		if from[i] != to[i] {
			if taken[key(to[i])] {
				return 0, fmt.Errorf("line %d: %s is already taken; nothing was renamed", i+1, to[i])
			}
			todo = append(todo, step{from[i], to[i]})
			count++
		}
		taken[key(to[i])] = true
	}
	var made []step
	undo := func(err error) (int, error) {
		for _, s := range slices.Backward(made) {
			if uerr := rename(dir, s.to, s.from); uerr != nil {
				err = fmt.Errorf("%w; %s could not get its name %s back", err, s.to, s.from)
			}
		}
		return 0, fmt.Errorf("%w; nothing was renamed", err)
	}
	for len(todo) > 0 {
		busy := map[string]bool{}
		for _, s := range todo {
			busy[key(s.from)] = true
		}
		i := slices.IndexFunc(todo, func(s step) bool { return !busy[key(s.to)] || key(s.to) == key(s.from) })
		if i < 0 { // a circle
			tmp := fmt.Sprintf(".agfm-rename-%d-%s", os.Getpid(), key(todo[0].from))
			if len(tmp) > 200 {
				tmp = fmt.Sprintf(".agfm-rename-%d-%d", os.Getpid(), len(todo))
			}
			if err := rename(dir, todo[0].from, tmp); err != nil {
				return undo(err)
			}
			made = append(made, step{todo[0].from, tmp})
			todo[0].from = tmp
			continue
		}
		if err := rename(dir, todo[i].from, todo[i].to); err != nil {
			return undo(err)
		}
		made = append(made, todo[i])
		todo = slices.Delete(todo, i, i+1)
	}
	return count, nil
}

// compare selects what the other panel lacks or has in another version.
func (m *panel) compare() tea.Cmd {
	if m.start.single {
		m.fail(errors.New("comparing needs two panels"))
		return nil
	}
	es, dir := slices.Clone(m.entries), m.dir
	return m.background("Comparing (Esc cancels)", func(ctx context.Context) statusMsg {
		other, err := m.peerDir(dir)
		if err != nil {
			return statusMsg{err: err}
		}
		marks := map[string]bool{}
		for _, e := range es {
			if e.name == ".." {
				continue
			}
			same, err := sameEntry(ctx, filepath.Join(dir, e.name), filepath.Join(other, e.name))
			if err != nil {
				return statusMsg{err: err}
			}
			if !same {
				marks[e.name] = true
			}
		}
		text := "" // the info line counts the marks
		if len(marks) == 0 {
			text = "the other panel has all of these; directories are compared by name"
		}
		return statusMsg{text: text, marks: marks}
	})
}

const dataless = 0x40000000 // SF_DATALESS: in the cloud, not on the disk

// sameEntry compares names and types, and for files the size and then the date or the contents.
func sameEntry(ctx context.Context, a, b string) (bool, error) {
	ai, err := os.Lstat(a)
	if err != nil {
		return true, nil // removed meanwhile
	}
	bi, err := os.Lstat(b)
	if errors.Is(err, os.ErrNotExist) {
		return false, nil
	}
	if err != nil {
		return false, err
	}
	switch {
	case ai.Mode().Type() != bi.Mode().Type():
		return false, nil
	case ai.Mode()&os.ModeSymlink != 0:
		at, err1 := os.Readlink(a)
		bt, err2 := os.Readlink(b)
		return at == bt, errors.Join(err1, err2)
	case !ai.Mode().IsRegular():
		return true, nil
	case ai.Size() != bi.Size():
		return false, nil
	case ai.ModTime().Equal(bi.ModTime()) || os.SameFile(ai, bi):
		return true, nil
	}
	for _, fi := range []os.FileInfo{ai, bi} {
		if fi.Sys().(*syscall.Stat_t).Flags&dataless != 0 {
			return false, nil // reading would download it
		}
	}
	return sameContents(ctx, a, b)
}

func sameContents(ctx context.Context, a, b string) (bool, error) {
	af, err := os.OpenFile(a, os.O_RDONLY|unix.O_NONBLOCK, 0)
	if err != nil {
		return false, err
	}
	defer af.Close()
	bf, err := os.OpenFile(b, os.O_RDONLY|unix.O_NONBLOCK, 0)
	if err != nil {
		return false, err
	}
	defer bf.Close()
	x, y := make([]byte, 1<<18), make([]byte, 1<<18)
	for {
		if ctx.Err() != nil {
			return false, errCancelled
		}
		n, err1 := io.ReadFull(af, x)
		k, err2 := io.ReadFull(bf, y)
		if n != k || !bytes.Equal(x[:n], y[:k]) {
			return false, nil
		}
		if err1 != nil || err2 != nil {
			end := func(e error) bool { return errors.Is(e, io.EOF) || errors.Is(e, io.ErrUnexpectedEOF) }
			if end(err1) && end(err2) {
				return true, nil
			}
			return false, errors.Join(err1, err2)
		}
	}
}
