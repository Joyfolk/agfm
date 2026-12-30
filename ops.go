package main

import (
	"context"
	"errors"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strings"
	"syscall"
	"time"

	"golang.org/x/sys/unix"
)

// Decision is the answer to "the target already exists".
type Decision int

const (
	Skip Decision = iota
	Overwrite
	SkipAll
	OverwriteAll
	Cancel
	Merge
	MergeAll
)

var errCancelled = errors.New("cancelled")

// trash moves paths to the macOS Trash. Nothing in agfm deletes user files any other way.
// It is a variable so tests do not fill the real Trash.
var trash = func(paths ...string) error {
	out, err := exec.Command("/usr/bin/trash", append([]string{"-s"}, paths...)...).CombinedOutput()
	if err != nil {
		return fmt.Errorf("trash: %w: %s", err, strings.TrimSpace(string(out)))
	}
	return nil
}

// transfer copies or moves srcs into dstDir and returns how many were transferred completely.
type transfer struct {
	move     bool
	resolve  func(target string) Decision
	merge    func(target string) Decision // the same for two directories; without it resolve asks
	progress func(i, n int, name string)
	bytes    func(done, total int64) // for a file or directory that takes long

	files, dirs *Decision // the answers for all
}

func (t transfer) run(ctx context.Context, srcs []string, dstDir string) (int, error) {
	done := 0
	// The real directory: a symlink could lead elsewhere after the check.
	dstDir, err := filepath.EvalSymlinks(dstDir)
	if err == nil {
		err = notStaging(dstDir)
	}
	if err != nil {
		return 0, err
	}
	for i, src := range srcs {
		if t.progress != nil {
			t.progress(i+1, len(srcs), filepath.Base(src))
		}
		all, err := t.item(ctx, src, dstDir, false)
		if err != nil {
			return done, err
		}
		if all {
			done++
		}
	}
	return done, nil
}

// item transfers one source; all is false when the user has skipped it or a part of it. nested
// means a part of two directories that the user merges.
func (t *transfer) item(ctx context.Context, src, dstDir string, nested bool) (all bool, err error) {
	if ctx.Err() != nil {
		return false, errCancelled
	}
	name := filepath.Base(src)
	// The real parent: overwriting may take away a symlink that src leads through.
	parent, err := filepath.EvalSymlinks(filepath.Dir(src))
	if err != nil {
		return false, err
	}
	if nested && src != filepath.Join(parent, name) {
		return false, fmt.Errorf("%s now leads to another directory", filepath.Dir(src))
	}
	src = filepath.Join(parent, name)
	si, err := os.Lstat(src)
	if err != nil {
		return false, err
	}
	target := filepath.Join(dstDir, name)
	exists, err := check(src, dstDir, target)
	if err != nil {
		return false, err
	}
	d := Overwrite
	if exists {
		if nested && name == ".DS_Store" { // Finder's view settings are not worth a question
			return true, nil
		}
		if d, err = t.decide(si, target, nested); err != nil {
			return false, err
		}
		if d == Skip {
			return false, nil
		}
		if ctx.Err() != nil { // while the question was open
			return false, errCancelled
		}
	}
	// A question may have been open for long.
	if now, err := os.Lstat(src); err != nil {
		return false, err
	} else if !os.SameFile(now, si) {
		return false, fmt.Errorf("%s is now another file", name)
	}
	if now, err := filepath.EvalSymlinks(dstDir); err != nil {
		return false, err
	} else if now != dstDir {
		return false, fmt.Errorf("%s now leads to another directory", dstDir)
	}
	if err := notStaging(dstDir); err != nil {
		return false, err
	}
	if d == Merge {
		return t.mergeDirs(ctx, src, target)
	}
	return true, t.one(ctx, src, dstDir, target, exists)
}

// decide returns Skip, Overwrite or Merge.
func (t *transfer) decide(si os.FileInfo, target string, nested bool) (Decision, error) {
	ti, err := os.Lstat(target)
	if err != nil {
		return Cancel, err
	}
	both := t.merge != nil && si.IsDir() && ti.IsDir()
	if both && nested {
		return Merge, nil
	}
	answer, ask := &t.files, t.resolve
	if both {
		answer, ask = &t.dirs, t.merge
	}
	// "Overwrite all" was said about files: it does not replace a directory unasked.
	if a := *answer; a != nil && (both || *a == Skip || t.merge == nil || !si.IsDir() && !ti.IsDir()) {
		return *a, nil
	}
	d := ask(target)
	switch d {
	case SkipAll:
		d = Skip
		t.files, t.dirs = &d, &d
	case OverwriteAll:
		d = Overwrite
		t.files = &d
	case MergeAll:
		d = Merge
		t.dirs = &d
	case Skip, Overwrite, Merge:
	default:
		return Cancel, fmt.Errorf("%w: %s already exists", errCancelled, filepath.Base(target))
	}
	return d, nil
}

// mergeDirs puts the contents of src into the existing directory target.
func (t *transfer) mergeDirs(ctx context.Context, src, target string) (bool, error) {
	own, err := os.Lstat(src)
	if err != nil {
		return false, err
	}
	es, err := os.ReadDir(src)
	if err != nil {
		return false, err
	}
	all := true
	for _, e := range es {
		if now, err := os.Lstat(src); err != nil { // a question may have been open
			return false, err
		} else if !os.SameFile(now, own) {
			return false, fmt.Errorf("%s is now another directory", src)
		}
		ok, err := t.item(ctx, filepath.Join(src, e.Name()), target, true)
		if err != nil {
			return false, err
		}
		all = all && ok
	}
	if !t.move || !all {
		return all, nil
	}
	// Everything has moved, except perhaps .DS_Store. rmdir removes only an empty directory.
	if err := unix.Rmdir(src); errors.Is(err, unix.ENOTEMPTY) {
		if left, _ := os.ReadDir(src); len(left) == 1 && left[0].Name() == ".DS_Store" {
			return true, trash(src)
		}
		return false, nil // new files have appeared
	} else if err != nil {
		return false, err
	}
	return true, nil
}

// watch reports the progress of an operation that takes longer than a moment, until stop is called.
func watch(ctx context.Context, size func() (done, total int64), report func(done, total int64)) (stop func()) {
	if report == nil {
		return func() {}
	}
	ctx, cancel := context.WithCancel(ctx)
	ended := make(chan struct{})
	go func() {
		defer close(ended)
		pause := 500 * time.Millisecond
		for {
			select {
			case <-ctx.Done():
				return
			case <-time.After(pause):
			}
			start := time.Now()
			done, total := size()
			if ctx.Err() != nil {
				return
			}
			report(done, total)
			pause = max(500*time.Millisecond, 10*time.Since(start)) // counting must not slow the work down
		}
	}()
	return func() { cancel(); <-ended }
}

// grown compares a growing copy with its source.
func grown(ctx context.Context, src, tmp string) func() (int64, int64) {
	total := int64(-1)
	return func() (int64, int64) {
		if total < 0 {
			total, _, _ = dirSize(ctx, src)
		}
		done, _, _ := dirSize(ctx, tmp)
		return done, total
	}
}

func amount(done, total int64) string {
	if total <= 0 {
		return human(done)
	}
	return fmt.Sprintf("%s of %s, %d%%", human(done), human(total), min(100, int64(float64(done)/float64(total)*100)))
}

// check refuses transfers that would destroy their own source, and reports whether target exists.
func check(src, dstDir, target string) (exists bool, err error) {
	si, err := os.Lstat(src)
	if err != nil {
		return false, err
	}
	if si.IsDir() {
		in, err := inside(dstDir, si)
		if err != nil {
			return false, err
		}
		if in {
			return false, fmt.Errorf("%s: cannot put a directory into itself", filepath.Base(src))
		}
	}
	ti, err := os.Lstat(target)
	if errors.Is(err, os.ErrNotExist) {
		return false, nil
	}
	if err != nil {
		return false, err
	}
	if os.SameFile(si, ti) {
		return true, fmt.Errorf("%s: source and target are the same file", filepath.Base(src))
	}
	// Overwriting trashes the target, so the source must not live inside it.
	in, err := inside(filepath.Dir(src), ti)
	if err != nil {
		return true, err
	}
	if in {
		return true, fmt.Errorf("%s: the target directory contains the source", filepath.Base(src))
	}
	return true, nil
}

// inside reports whether dir is ancestor or lies under it. It compares inodes, not strings, so
// symlinks and case-insensitive names cannot fool it.
func inside(dir string, ancestor os.FileInfo) (bool, error) {
	at, err := filepath.EvalSymlinks(dir)
	if err != nil {
		return false, err
	}
	for {
		fi, err := os.Stat(at)
		if err != nil {
			return false, err
		}
		if os.SameFile(fi, ancestor) {
			return true, nil
		}
		up := filepath.Dir(at)
		if up == at {
			return false, nil
		}
		at = up
	}
}

func (t transfer) one(ctx context.Context, src, dstDir, target string, exists bool) error {
	install := func(from string) error {
		if exists {
			if err := trash(target); err != nil {
				return err
			}
		}
		err := renameExcl(from, target)
		if err != nil && exists {
			err = fmt.Errorf("%w; the old %s is in the Trash", err, filepath.Base(target))
		}
		return err
	}
	if t.move && sameDevice(src, dstDir) {
		return install(src)
	}
	// Copy to a private directory first: a failed or cancelled copy never touches the old target.
	st, err := newStaging(dstDir)
	if err != nil {
		return err
	}
	tmp := filepath.Join(st.dir, filepath.Base(target))
	// -c clones on APFS and falls back to a real copy; -P keeps symlinks as symlinks.
	stop := watch(ctx, grown(ctx, src, tmp), t.bytes)
	out, err := exec.CommandContext(ctx, "/bin/cp", "-cRPp", src, tmp).CombinedOutput()
	stop()
	if err != nil {
		err = fmt.Errorf("cp: %w: %s", err, strings.TrimSpace(string(out)))
	} else {
		err = sameNames(src, tmp)
	}
	if ctx.Err() != nil {
		err = errCancelled
	}
	if err != nil {
		st.remove()
		return err
	}
	err = install(tmp)
	st.remove()
	if err != nil {
		return err // the source is still there
	}
	if t.move {
		if ctx.Err() != nil {
			return fmt.Errorf("%w: copied, but the source stays", errCancelled)
		}
		if err := trash(src); err != nil {
			return fmt.Errorf("copied, but the source stays: %w", err)
		}
	}
	return nil
}

// staging is a directory of agfm's own next to the target, for unfinished files. It is locked while
// in use: panels do not enter it then and put nothing there, so it can be deleted. What a killed
// panel leaves behind is not locked and is an ordinary directory.
type staging struct {
	dir  string
	fi   os.FileInfo
	lock *os.File
}

func newStaging(parent string) (staging, error) { return newLocked(parent, ".agfm-*.partial") }

func newLocked(parent, pattern string) (staging, error) {
	dir, err := os.MkdirTemp(parent, pattern)
	if err != nil {
		return staging{}, err
	}
	s := staging{dir: dir}
	if s.lock, err = os.Open(dir); err == nil {
		s.fi, err = s.lock.Stat()
		_ = unix.Flock(int(s.lock.Fd()), unix.LOCK_EX|unix.LOCK_NB) // a volume without locks: only the odd name protects it
	}
	return s, err
}

func (s staging) remove() {
	if fi, err := os.Lstat(s.dir); err == nil && os.SameFile(fi, s.fi) { // still ours
		removeTree(s.dir)
	}
	s.lock.Close()
}

// notStaging refuses a directory in which an operation is running.
func notStaging(dir string) error {
	at, err := filepath.EvalSymlinks(dir)
	if err != nil {
		return err
	}
	for ; at != "/" && at != "."; at = filepath.Dir(at) {
		if !strings.HasPrefix(strings.ToLower(filepath.Base(at)), ".agfm-") {
			continue
		}
		f, err := os.OpenFile(at, os.O_RDONLY|unix.O_DIRECTORY|unix.O_NONBLOCK, 0)
		if errors.Is(err, unix.ENOTDIR) {
			continue
		}
		if err != nil {
			return err
		}
		err = unix.Flock(int(f.Fd()), unix.LOCK_SH|unix.LOCK_NB)
		f.Close()
		if errors.Is(err, unix.EWOULDBLOCK) {
			return errors.New("this is a temporary directory in use; agfm will delete it")
		}
	}
	return nil
}

// sameNames checks that a copy has every name of the source. On a volume that ignores case, or
// that spells й in one way only, cp puts "Report" and "report" into one file.
func sameNames(src, dst string) error {
	fi, err := os.Lstat(src)
	if err != nil || !fi.IsDir() {
		return err
	}
	from, err := os.ReadDir(src)
	if err != nil {
		return err
	}
	to, err := os.ReadDir(dst)
	if err != nil {
		return err
	}
	own := map[string]bool{}
	for _, e := range from {
		own[e.Name()] = true
	}
	n := 0
	for _, e := range to {
		if own[e.Name()] || !strings.HasPrefix(e.Name(), "._") { // ._x holds attributes on FAT
			n++
		}
	}
	if n < len(from) {
		return fmt.Errorf("%s has names that are the same on the target volume; nothing was changed", filepath.Base(src))
	}
	for _, e := range from {
		if e.IsDir() {
			if err := sameNames(filepath.Join(src, e.Name()), filepath.Join(dst, e.Name())); err != nil {
				return err
			}
		}
	}
	return nil
}

func sameDevice(a, b string) bool {
	ai, err1 := os.Lstat(a)
	bi, err2 := os.Stat(b)
	if err1 != nil || err2 != nil {
		return false
	}
	return ai.Sys().(*syscall.Stat_t).Dev == bi.Sys().(*syscall.Stat_t).Dev
}

// renameExcl renames without ever replacing an existing file.
func renameExcl(from, to string) error {
	err := unix.RenamexNp(from, to, unix.RENAME_EXCL)
	if errors.Is(err, unix.ENOTSUP) || errors.Is(err, unix.EINVAL) {
		err = renameReserved(from, to)
	}
	if err != nil {
		return &os.LinkError{Op: "rename", Old: from, New: to, Err: err}
	}
	return nil
}

// renameReserved is for volumes without an exclusive rename (exFAT, some network ones). It takes
// the name with an empty file or directory of its own, which fails if the name exists, and then
// renames over that. rename(2) replaces a directory only when it is empty. A program that writes to
// the new file in the moment between the check and the rename would lose; there is no better way there.
func renameReserved(from, to string) error {
	fi, err := os.Lstat(from)
	if err != nil {
		return err
	}
	if fi.IsDir() {
		err = os.Mkdir(to, 0o700)
	} else {
		var f *os.File
		if f, err = os.OpenFile(to, os.O_CREATE|os.O_EXCL|os.O_WRONLY, 0o600); err == nil {
			err = f.Close()
		}
	}
	if err != nil {
		return err
	}
	own, err := os.Lstat(to)
	if err != nil {
		return err
	}
	if !fi.IsDir() && own.Size() != 0 {
		return os.ErrExist // someone else writes there already
	}
	if err = unix.Rename(from, to); err != nil { // os.Rename refuses any existing directory
		if now, serr := os.Lstat(to); serr == nil && os.SameFile(now, own) && (fi.IsDir() || now.Size() == 0) {
			os.Remove(to) // the placeholder; a directory goes only if it is empty
		}
	}
	return err
}

// rename gives an entry a new name in the same directory.
func rename(dir, from, to string) error {
	if err := validName(to); err != nil {
		return err
	}
	src, dst := filepath.Join(dir, from), filepath.Join(dir, to)
	// On a case-insensitive volume a case-only change names the same file. Elsewhere it may be a
	// second name (hard link) of the file, and rename(2) would do nothing.
	if strings.EqualFold(from, to) && !listed(dir, to) {
		si, err := os.Lstat(src)
		if err != nil {
			return err
		}
		if di, err := os.Lstat(dst); err == nil && os.SameFile(si, di) {
			return os.Rename(src, dst)
		}
	}
	return renameExcl(src, dst)
}

func listed(dir, name string) bool {
	es, _ := os.ReadDir(dir)
	return slices.ContainsFunc(es, func(e os.DirEntry) bool { return e.Name() == name })
}

func validName(n string) error {
	if n == "" || n == "." || n == ".." || strings.ContainsAny(n, "/\x00") {
		return fmt.Errorf("invalid name %q", n)
	}
	return nil
}
