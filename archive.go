package main

import (
	"bufio"
	"context"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"os"
	"os/exec"
	"path"
	"path/filepath"
	"regexp"
	"strconv"
	"strings"
	"sync"
	"syscall"
	"time"

	"golang.org/x/sys/unix"
)

// archive is an archive opened as a directory tree; arcwrite.go changes one. The system's tar (libarchive) reads
// it: zip, tar with any compression, 7z, rar, iso, xar (pkg), cpio, ar (deb).
//
// Nothing is unpacked as a whole. Single files are written to a private temporary directory when
// they are viewed, opened or are archives themselves.
type archive struct {
	file   string // real path
	fi     os.FileInfo
	title  string // what the user sees instead: "outer.zip/inner.tar"
	parent *archive
	member string // path of this archive in parent
	inner  string // current directory in the archive, "" is the root

	nodes map[string]*node // by clean path
	kids  map[string][]string
	names int // bytes of all paths
	limit int64
	solid bool // reading one file may unpack everything

	mu   sync.Mutex
	tmp  staging           // locked, so no panel enters it
	got  map[string]string // member -> extracted file
	keep bool              // an application may still use the extracted files
	shut bool              // left: extract nothing more
}

type node struct {
	entry
	raw    string // name for tar, before cleaning
	twice  bool   // the archive holds several versions
	target string // of a symlink
}

const (
	maxMembers = 500_000 // directories the archive does not list count too
	maxPath    = 4096
	maxNames   = 128 << 20 // bytes of all paths
)

var errReadOnly = errors.New("not inside an archive: F5 copies files out, F8 deletes them")

type archiveFormat int

const (
	formatStream archiveFormat = iota // even the list needs all the data to be unpacked
	formatSolid                       // the list is cheap, a file may need all the data
	formatRandom                      // the list and any file are cheap
)

func archiveFormatOf(file string) (archiveFormat, error) {
	f, err := os.Open(file)
	if err != nil {
		return formatStream, err
	}
	defer f.Close()
	b := make([]byte, 0x8006)
	n, err := io.ReadFull(f, b)
	if err != nil && err != io.ErrUnexpectedEOF && err != io.EOF {
		return formatStream, err
	}
	b = b[:n]
	at := func(i int, magic string) bool { return len(b) >= i+len(magic) && string(b[i:i+len(magic)]) == magic }
	switch {
	case at(0, "PK\x03\x04"), at(0, "PK\x05\x06"), at(257, "ustar"), at(0, "xar!"), at(0x8001, "CD001"), at(0, "!<arch>\n"):
		return formatRandom, nil
	case at(0, "7z\xbc\xaf\x27\x1c"), at(0, "Rar!"):
		return formatSolid, nil
	}
	return formatStream, nil
}

// tarCmd never asks for a password: it has no terminal to ask on, and a wrong one is given.
func tarCmd(ctx context.Context, args ...string) *exec.Cmd {
	cmd := exec.CommandContext(ctx, "/usr/bin/tar", append([]string{"--passphrase", "-"}, args...)...)
	cmd.Env = append(os.Environ(), "LC_ALL=en_US.UTF-8")
	cmd.SysProcAttr = &syscall.SysProcAttr{Setsid: true}
	cmd.WaitDelay = time.Second
	cmd.Cancel = func() error { return killGroup(cmd) }
	return cmd
}

// openArchive reads the list of files. limit is the size from which an archive is big: then only
// what needs no full unpacking is allowed.
func openArchive(ctx context.Context, file, title string, limit int64) (*archive, error) {
	fi, err := os.Stat(file)
	if err != nil {
		return nil, err
	}
	if !fi.Mode().IsRegular() {
		return nil, fmt.Errorf("%s is not a file", title)
	}
	format, err := archiveFormatOf(file)
	if err != nil {
		return nil, err
	}
	if format == formatStream && fi.Size() > limit {
		return nil, fmt.Errorf("big archive (%s): even its list needs full unpacking; the limit is big_archive in the settings", human(fi.Size()))
	}
	a := &archive{file: file, fi: fi, title: title, limit: limit, solid: format != formatRandom && fi.Size() > limit,
		nodes: map[string]*node{}, kids: map[string][]string{}, got: map[string]string{}}

	ctx, cancel := context.WithCancel(ctx)
	defer cancel()
	cmd := tarCmd(ctx, "--numeric-owner", "-tvf", file)
	var errOut limited
	cmd.Stderr = &errOut
	out, err := cmd.StdoutPipe()
	if err != nil {
		return nil, err
	}
	if err := cmd.Start(); err != nil {
		return nil, err
	}
	sc := bufio.NewScanner(out)
	sc.Buffer(nil, 1<<20)
	now := time.Now()
	for a.names <= maxNames && sc.Scan() && len(a.nodes) <= maxMembers {
		if nd, ok := parseMember(sc.Text(), now); ok && len(nd.raw) <= maxPath {
			a.names += len(nd.raw) + len(nd.target)
			a.add(nd)
		}
	}
	if err = sc.Err(); err == nil && (len(a.nodes) > maxMembers || a.names > maxNames) {
		err = errors.New("too many files in the archive")
	}
	cancelled := ctx.Err() != nil
	if err != nil {
		cancel()
	}
	werr := cmd.Wait()
	switch {
	case cancelled:
		return nil, errCancelled
	case err != nil:
		return nil, err
	case werr != nil && len(a.nodes) == 0:
		return nil, tarError(&errOut, werr)
	}
	return a, nil // a damaged archive still shows what could be read
}

func tarError(out *limited, err error) error {
	line, _, _ := strings.Cut(strings.TrimSpace(out.String()), "\n")
	if strings.Contains(line, "passphrase") {
		return errors.New("the archive is protected with a password")
	}
	if line == "" {
		return err
	}
	return errors.New(strings.TrimPrefix(line, "tar: "))
}

// mode, links, uid, gid, size (or device numbers), date, name
var memberRE = regexp.MustCompile(`^(\S{10})\S?\s+\d+\s+\S+\s+\S+\s+(\d+(?:,\s*\d+)?)\s+([A-Z][a-z]{2}\s+\d+\s+[\d:]+) (.+)$`)

func parseMember(line string, now time.Time) (*node, bool) {
	f := memberRE.FindStringSubmatch(line)
	if f == nil {
		return nil, false
	}
	nd := &node{}
	nd.size, _ = strconv.ParseInt(f[2], 10, 64)
	date := strings.Join(strings.Fields(f[3]), " ")
	if t, err := time.ParseInLocation("Jan 2 15:04 2006", date+" "+strconv.Itoa(now.Year()), time.Local); err == nil {
		if t.After(now.AddDate(0, 0, 1)) {
			t = t.AddDate(-1, 0, 0)
		}
		nd.mtime = t
	} else if t, err := time.ParseInLocation("Jan 2 2006", date, time.Local); err == nil {
		nd.mtime = t
	}
	name := f[4]
	switch f[1][0] {
	case 'd':
		nd.dir, nd.mode = true, fs.ModeDir
	case 'l':
		nd.link, nd.mode = true, fs.ModeSymlink
		if i := strings.LastIndex(name, " -> "); i >= 0 {
			name, nd.target = name[:i], unescape(name[i+4:])
		}
	case '-':
	case 'h':
		if i := strings.LastIndex(name, " link to "); i >= 0 {
			name = name[:i]
		}
	default:
		nd.mode = fs.ModeIrregular
	}
	for i, c := range f[1][1:10] {
		if c != '-' {
			nd.mode |= 1 << (8 - i)
		}
	}
	nd.exec = nd.mode.IsRegular() && nd.mode&0o111 != 0
	// Copies: a part of the line would keep all of it in memory.
	nd.raw, nd.target = strings.Clone(unescape(name)), strings.Clone(nd.target)
	return nd, true
}

// unescape undoes the way tar prints control characters and backslashes.
func unescape(s string) string {
	if !strings.Contains(s, `\`) {
		return s
	}
	var b strings.Builder
	for i := 0; i < len(s); i++ {
		if s[i] != '\\' || i+1 == len(s) {
			b.WriteByte(s[i])
			continue
		}
		i++
		if j := strings.IndexByte("abfnrtv", s[i]); j >= 0 {
			b.WriteByte("\a\b\f\n\r\t\v"[j])
		} else if i+2 < len(s) && s[i] >= '0' && s[i] <= '3' {
			if v, err := strconv.ParseUint(s[i:i+3], 8, 8); err == nil {
				b.WriteByte(byte(v))
				i += 2
			}
		} else {
			b.WriteByte(s[i])
		}
	}
	return b.String()
}

// add puts a member into the tree together with directories the archive does not list. Cleaning
// from the root means a name like ../../x cannot leave the tree.
func (a *archive) add(nd *node) {
	p := strings.TrimPrefix(path.Clean("/"+nd.raw), "/")
	if p == "" {
		return
	}
	nd.name = path.Base(p)
	if old, ok := a.nodes[p]; ok {
		if !old.dir || nd.dir {
			*old = *nd
			old.twice = !nd.dir
		}
		return
	}
	a.nodes[p] = nd
	a.names += len(p)
	dir := parentOf(p)
	a.kids[dir] = append(a.kids[dir], p)
	if _, ok := a.nodes[dir]; !ok && dir != "" {
		raw := strings.TrimRight(nd.raw, "/")
		raw = strings.TrimRight(raw[:strings.LastIndex(raw, "/")+1], "/")
		a.add(&node{entry: entry{dir: true, mode: fs.ModeDir | 0o755, mtime: nd.mtime}, raw: raw})
	}
}

func parentOf(p string) string {
	if d := path.Dir(p); d != "." {
		return d
	}
	return ""
}

// list returns the entries of a directory, like readDir.
func (a *archive) list(dir string, hidden, dirsFirst bool, sort string) []entry {
	es := []entry{}
	for _, p := range a.kids[dir] {
		if e := a.nodes[p].entry; hidden || !strings.HasPrefix(e.name, ".") {
			es = append(es, e)
		}
	}
	sortEntries(es, dirsFirst, sort)
	return append([]entry{{name: "..", dir: true}}, es...)
}

func (a *archive) path(name string) string { return path.Join(a.inner, name) }

func (a *archive) size(p string) (size int64, files int) {
	if n := a.nodes[p]; n != nil && !n.dir {
		return n.size, 1
	}
	for _, k := range a.kids[p] {
		s, f := a.size(k)
		size, files = size+s, files+f
	}
	return size, files
}

// pattern makes tar take a name literally.
var patternEscaper = strings.NewReplacer(`\`, `\\`, `*`, `\*`, `?`, `\?`, `[`, `\[`, `]`, `\]`)

func (a *archive) pattern(p string) string {
	return patternEscaper.Replace(strings.TrimRight(a.nodes[p].raw, "/"))
}

var errSolid = errors.New("big archive: taking a file out needs full unpacking; the limit is big_archive in the settings")

// extract writes one file to the temporary directory and returns its path. The content comes
// through a pipe, so the archive has no say in where the file goes.
func (a *archive) extract(ctx context.Context, p string) (string, error) {
	a.mu.Lock()
	defer a.mu.Unlock()
	if a.shut {
		return "", errCancelled
	}
	if f, ok := a.got[p]; ok {
		return f, nil
	}
	n := a.nodes[p]
	switch {
	case n == nil:
		return "", fs.ErrNotExist
	case n.link:
		return "", fmt.Errorf("symlink to %s", n.target)
	case n.dir || !n.mode.IsRegular():
		return "", errors.New("not a regular file")
	case n.twice: // tar would give the first one, F5 and the list show the last
		return "", errors.New("the archive holds several versions of this file; F5 copies the last one out")
	case a.solid:
		return "", errSolid
	case n.size > a.limit:
		return "", fmt.Errorf("%s is over big_archive in the settings; F5 copies the file out", human(n.size))
	}
	if a.tmp.dir == "" {
		tmp, err := newLocked("", ".agfm-arc-*")
		if err != nil {
			return "", err
		}
		a.tmp = tmp
	}
	// A directory per file keeps the original name, which programs show and choose the type by.
	dir, err := os.MkdirTemp(a.tmp.dir, "")
	if err != nil {
		return "", err
	}
	file := filepath.Join(dir, n.name)
	f, err := os.OpenFile(file, os.O_CREATE|os.O_EXCL|os.O_WRONLY, 0o400) // changes would be lost
	if err != nil {
		return "", err
	}
	mark, err := quarantineOf(a.file)
	if err != nil {
		f.Close()
		return "", err
	}
	run, cancel := context.WithCancel(ctx)
	defer cancel()
	cmd := tarCmd(run, "-xqOf", a.file, "--", a.pattern(p))
	var errOut limited
	cmd.Stderr = &errOut
	out, err := cmd.StdoutPipe()
	if err == nil {
		err = cmd.Start()
	}
	if err == nil {
		var got int64
		got, err = io.Copy(f, io.LimitReader(out, a.limit+1))
		if err == nil && got > a.limit { // the list lied about the size
			err = errors.New("the file is larger than the archive says")
		}
		if err != nil {
			cancel() // tar would wait for a reader forever
		}
		if werr := cmd.Wait(); err == nil && werr != nil {
			err = tarError(&errOut, werr)
		}
	}
	if err = errors.Join(err, f.Close()); err == nil {
		err = quarantine(mark, file)
	}
	if err != nil {
		os.RemoveAll(dir)
		if ctx.Err() != nil {
			err = errCancelled
		}
		return "", err
	}
	a.got[p] = file
	return file, nil
}

// copyOut unpacks the given members into a temporary directory in dstDir and moves them into place,
// so name conflicts are handled as in any other move.
func (a *archive) copyOut(ctx context.Context, members []string, dstDir string, t transfer) (int, error) {
	if a.solid {
		return 0, errSolid
	}
	var need int64
	var args []string
	for _, p := range members {
		size, _ := a.size(p)
		need += size
		args = append(args, a.pattern(p))
	}
	st, err := unpack(ctx, a.file, dstDir, "", need, t.bytes, args...)
	if err != nil {
		return 0, err
	}
	defer st.remove()
	srcs := make([]string, len(members))
	for i, p := range members {
		srcs[i] = filepath.Join(st.dir, filepath.FromSlash(p))
	}
	t.move = true
	return t.run(ctx, srcs, dstDir)
}

// spareDisk is what unpacking leaves free on the volume: a small archive may hold a huge file, and
// its list may lie about that.
const spareDisk = 1 << 30

func freeSpace(dir string) (int64, error) {
	var s unix.Statfs_t
	err := unix.Statfs(dir, &s)
	return int64(s.Bavail) * int64(s.Bsize), err //nolint:gosec // no volume has 2^63 blocks
}

// unpack extracts patterns, or everything, into a staging directory in dstDir, or into a new
// directory sub of it. need is the size as far as it is known.
func unpack(ctx context.Context, file, dstDir, sub string, need int64, report func(done, total int64), patterns ...string) (staging, error) {
	dstDir, err := filepath.EvalSymlinks(dstDir)
	if err == nil {
		err = notStaging(dstDir)
	}
	if err != nil {
		return staging{}, err
	}
	free, err := freeSpace(dstDir)
	if err != nil {
		return staging{}, err
	}
	if need > free {
		return staging{}, fmt.Errorf("needs %s, but only %s is free", human(need), human(free))
	}
	mark, err := quarantineOf(file)
	if err != nil {
		return staging{}, err
	}
	st, err := newStaging(dstDir)
	if err != nil {
		return st, err
	}
	into := filepath.Join(st.dir, sub)
	if sub != "" {
		if err := os.Mkdir(into, 0o777); err != nil { // the umask applies
			st.remove()
			return st, err
		}
	}
	defer watch(ctx, func() (int64, int64) {
		done, _, _ := dirSize(ctx, into)
		return done, need
	}, report)()
	run, cancel := context.WithCancelCause(ctx)
	defer cancel(nil)
	go func() {
		for t := time.NewTicker(100 * time.Millisecond); ; {
			select {
			case <-run.Done():
				t.Stop()
				return
			case <-t.C:
				// A volume that was nearly full from the start may be filled by half.
				if now, err := freeSpace(st.dir); err == nil && now < min(spareDisk, free/2) {
					cancel(errors.New("stopped: the disk is almost full"))
				}
			}
		}
	}()
	// Without -P tar refuses "..", absolute names and writing through symlinks.
	cmd := tarCmd(run, append([]string{"-xf", file, "-C", into, "--"}, patterns...)...)
	var errOut limited
	cmd.Stderr = &errOut
	if err = cmd.Run(); err != nil {
		err = tarError(&errOut, err)
	} else {
		err = quarantine(mark, into)
	}
	if ctx.Err() != nil {
		err = errCancelled
	} else if cause := context.Cause(run); cause != nil {
		err = cause
	}
	if err != nil {
		st.remove()
	}
	return st, err
}

// extractAll unpacks whole archives, each into a new directory named after it.
func extractAll(ctx context.Context, files []string, dstDir string, report func(done, total int64)) error {
	for _, f := range files {
		name := filepath.Base(f)
		name = strings.TrimSuffix(strings.TrimSuffix(name, filepath.Ext(name)), ".tar")
		if err := validName(name); err != nil {
			return err
		}
		target := filepath.Join(dstDir, name)
		if _, err := os.Lstat(target); err == nil {
			return fmt.Errorf("%s already exists", name)
		}
		st, err := unpack(ctx, f, dstDir, name, 0, report)
		if err != nil {
			return fmt.Errorf("%s: %w", filepath.Base(f), err)
		}
		err = renameExcl(filepath.Join(st.dir, name), target)
		st.remove()
		if err != nil {
			return err
		}
	}
	return nil
}

// removeTree deletes agfm's own temporary files, directories without write permission included.
func removeTree(dir string) {
	if os.RemoveAll(dir) == nil {
		return
	}
	_ = filepath.WalkDir(dir, func(p string, d fs.DirEntry, _ error) error {
		if d != nil && d.IsDir() {
			_ = os.Chmod(p, 0o700)
		}
		return nil
	})
	os.RemoveAll(dir)
}

const quarantineAttr = "com.apple.quarantine"

// quarantineOf reads the "downloaded from the internet" mark. An archive inside another one has got
// the mark when it was extracted.
func quarantineOf(file string) ([]byte, error) {
	b := make([]byte, 1024)
	n, err := unix.Getxattr(file, quarantineAttr, b)
	if errors.Is(err, unix.ENOATTR) || errors.Is(err, unix.ENOTSUP) {
		return nil, nil
	}
	if err != nil {
		return nil, fmt.Errorf("reading the quarantine mark: %w", err)
	}
	return b[:n], nil
}

// quarantine puts the mark of an archive on files from it, as Finder does; without it macOS would
// run a program from a downloaded archive unchecked.
func quarantine(mark []byte, root string) error {
	if mark == nil {
		return nil
	}
	return filepath.WalkDir(root, func(p string, d fs.DirEntry, err error) error {
		if err != nil {
			return err
		}
		if !d.IsDir() && !d.Type().IsRegular() {
			return nil
		}
		fi, err := d.Info()
		if err != nil {
			return err
		}
		locked := fi.Mode()&0o200 == 0 // setting it needs write permission
		if locked {
			if err := os.Chmod(p, fi.Mode()|0o200); err != nil {
				return err
			}
		}
		if err := unix.Lsetxattr(p, quarantineAttr, mark, 0); err != nil && !errors.Is(err, unix.ENOTSUP) {
			return fmt.Errorf("marking %s as downloaded: %w", d.Name(), err)
		}
		if locked {
			return os.Chmod(p, fi.Mode())
		}
		return nil
	})
}

// close deletes the extracted files, unless an application may still have them open; macOS clears
// its temporary directory by itself.
func (a *archive) close() {
	a.mu.Lock()
	defer a.mu.Unlock()
	a.shut = true
	if a.tmp.dir != "" && !a.keep {
		a.tmp.remove()
		a.tmp, a.got = staging{}, map[string]string{}
	}
}

func (a *archive) closeAll() {
	for ; a != nil; a = a.parent {
		a.close()
	}
}

// archiveLines is the preview of an archive.
func archiveLines(ctx context.Context, file string, limit int64) []string {
	a, err := openArchive(ctx, file, filepath.Base(file), limit)
	if err != nil {
		return []string{clean(err.Error())}
	}
	size, files := a.size("")
	lines := []string{fmt.Sprintf("%d files, %s unpacked", files, human(size)), ""}
	return a.tree(lines, "", "")
}

// tree adds the names under dir to lines, up to previewLines.
func (a *archive) tree(lines []string, dir, indent string) []string {
	for _, e := range a.list(dir, true, true, "name")[1:] {
		if len(lines) > previewLines {
			break
		}
		n := indent + clean(e.name)
		if e.dir {
			lines = a.tree(append(lines, n+"/"), path.Join(dir, e.name), indent+"  ")
		} else {
			lines = append(lines, n)
		}
	}
	return lines
}
