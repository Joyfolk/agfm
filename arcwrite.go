package main

import (
	"archive/tar"
	"archive/zip"
	"bytes"
	"compress/gzip"
	"context"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"maps"
	"os"
	"os/exec"
	"path"
	"path/filepath"
	"slices"
	"strings"
	"sync/atomic"

	"golang.org/x/sys/unix"
	"golang.org/x/text/unicode/norm"
)

// Archives are written with the Go library: the system's tar would respell names like й in the
// members it only copies. Every change makes a new archive next to the old one, compares its list
// with what it must hold, and only then sends the old one to the Trash.

var errArchiveType = errors.New("agfm writes only .zip, .tar, .tar.gz and .tgz")

// writeFormat is "zip", "tar", "gz" (a compressed tar) or "".
func writeFormat(name string) string {
	name = strings.ToLower(name)
	switch {
	case strings.HasSuffix(name, ".zip"):
		return "zip"
	case strings.HasSuffix(name, ".tar"):
		return "tar"
	case strings.HasSuffix(name, ".tar.gz"), strings.HasSuffix(name, ".tgz"):
		return "gz"
	}
	return ""
}

// arcWriter writes one archive. Names are compared in NFC, as in the list of the panel.
type arcWriter struct {
	ctx  context.Context
	out  io.Writer
	done *atomic.Int64
	zip  *zip.Writer
	tar  *tar.Writer

	inner  string   // where new files go
	prefix string   // the same, as the archive spells it
	extra  []string // dropped attribute files
}

func (w *arcWriter) Write(b []byte) (int, error) {
	if w.ctx.Err() != nil {
		return 0, errCancelled
	}
	return w.out.Write(b)
}

func (w *arcWriter) Read(r io.Reader) io.Reader { return countReader{r, w.done} }

type countReader struct {
	r io.Reader
	n *atomic.Int64
}

func (c countReader) Read(b []byte) (int, error) {
	n, err := c.r.Read(b)
	c.n.Add(int64(n))
	return n, err
}

func memberPath(name string) string { return strings.TrimPrefix(path.Clean("/"+name), "/") }

// under reports whether p is one of the dirs or lies in one.
func under(p string, dirs map[string]bool) bool {
	for ; p != ""; p = parentOf(p) {
		if dirs[p] {
			return true
		}
	}
	return false
}

func dropped(name string, drop map[string]bool) bool {
	return under(norm.NFC.String(memberPath(name)), drop)
}

// attributesOf reports whether a member has the name of a file with the macOS attributes of a
// dropped one: ._name. Only the contents tell whether it is one.
func attributesOf(name string, drop map[string]bool) bool {
	p := norm.NFC.String(memberPath(name))
	own, ok := strings.CutPrefix(path.Base(p), "._")
	return ok && under(path.Join(parentOf(p), own), drop)
}

const appleDouble = "\x00\x05\x16\x07"

func startsAppleDouble(r io.Reader) (head []byte, yes bool) {
	head = make([]byte, len(appleDouble))
	n, _ := io.ReadFull(r, head)
	return head[:n], string(head[:n]) == appleDouble
}

// see learns how the archive spells the directory for new files.
func (w *arcWriter) see(name string) {
	p, n := memberPath(name), strings.Count(w.inner, "/")+1
	if parts := strings.Split(p, "/"); w.inner != "" && len(parts) >= n {
		if s := strings.Join(parts[:n], "/"); norm.NFC.String(s) == w.inner {
			w.prefix = s
		}
	}
}

func (w *arcWriter) copyZip(file string, drop map[string]bool) error {
	r, err := zip.OpenReader(file)
	if err != nil {
		return err
	}
	defer r.Close()
	if err := w.zip.SetComment(r.Comment); err != nil {
		return err
	}
	for _, f := range r.File {
		w.see(f.Name)
		skip := dropped(f.Name, drop)
		if !skip && attributesOf(f.Name, drop) {
			if c, err := f.Open(); err == nil {
				_, skip = startsAppleDouble(c)
				c.Close()
			}
			if skip {
				w.extra = append(w.extra, f.Name)
			}
		}
		if !skip {
			if err := w.zip.Copy(f); err != nil { // as it is, compressed
				return err
			}
		}
		w.done.Add(int64(f.CompressedSize64)) //nolint:gosec // only for the progress
	}
	return nil
}

func (w *arcWriter) copyTar(file string, gz bool, drop map[string]bool) error {
	f, err := os.Open(file)
	if err != nil {
		return err
	}
	defer f.Close()
	r := w.Read(f)
	if gz {
		if r, err = gzip.NewReader(r); err != nil {
			return err
		}
	}
	for tr := tar.NewReader(r); ; {
		h, err := tr.Next()
		if err == io.EOF {
			return nil
		}
		if err != nil {
			return err
		}
		if w.ctx.Err() != nil {
			return errCancelled
		}
		w.see(h.Name)
		if h.Typeflag != tar.TypeXGlobalHeader && dropped(h.Name, drop) {
			continue
		}
		if h.Typeflag == tar.TypeLink && dropped(h.Linkname, drop) {
			return fmt.Errorf("%s in the archive is only a link to %s: change them together", h.Name, h.Linkname)
		}
		body := io.Reader(tr)
		if h.Typeflag == tar.TypeReg && attributesOf(h.Name, drop) {
			head, skip := startsAppleDouble(tr)
			if skip {
				w.extra = append(w.extra, h.Name)
				continue
			}
			body = io.MultiReader(bytes.NewReader(head), tr)
		}
		if err := w.tar.WriteHeader(h); err != nil {
			return err
		}
		if _, err := io.Copy(w.tar, body); err != nil { //nolint:gosec // nothing is unpacked to the disk
			return err
		}
	}
}

// add writes a file or a directory with everything in it.
func (w *arcWriter) add(src string) error {
	top := path.Join(w.prefix, filepath.Base(src))
	return filepath.WalkDir(src, func(p string, d fs.DirEntry, err error) error {
		if err != nil {
			return err
		}
		if w.ctx.Err() != nil {
			return errCancelled
		}
		fi, err := d.Info()
		if err != nil {
			return err
		}
		rel, err := filepath.Rel(src, p)
		if err != nil {
			return err
		}
		return w.one(p, path.Join(top, rel), fi)
	})
}

func (w *arcWriter) one(file, name string, fi fs.FileInfo) error {
	var body io.Reader
	link := ""
	switch {
	case fi.IsDir():
		name += "/"
	case fi.Mode()&fs.ModeSymlink != 0:
		var err error
		if link, err = os.Readlink(file); err != nil {
			return err
		}
		body = strings.NewReader(link)
	case fi.Mode().IsRegular():
		f, err := os.Open(file)
		if err != nil {
			return err
		}
		defer f.Close()
		body = w.Read(f)
	default:
		return fmt.Errorf("%s is not a file, a directory or a link", file)
	}
	if w.zip != nil {
		h, err := zip.FileInfoHeader(fi)
		if err != nil {
			return err
		}
		h.Name = name
		if fi.Mode().IsRegular() {
			h.Method = zip.Deflate
		}
		to, err := w.zip.CreateHeader(h)
		if err == nil && body != nil {
			_, err = io.Copy(to, body)
		}
		return err
	}
	h, err := tar.FileInfoHeader(fi, link)
	if err != nil {
		return err
	}
	h.Name = name
	if err := w.tar.WriteHeader(h); err != nil {
		return err
	}
	if !fi.Mode().IsRegular() {
		return nil
	}
	n, err := io.Copy(w.tar, body)
	if err == nil && n != fi.Size() {
		err = fmt.Errorf("%s has changed meanwhile", file)
	}
	return err
}

// writeArchive makes the archive file from the members of old, if there is one, without those in
// drop, and from srcs. extra are the attribute files that went with the dropped ones.
func writeArchive(ctx context.Context, file, format, old string, drop map[string]bool, inner string, srcs []string, done *atomic.Int64) (extra []string, err error) {
	f, err := os.OpenFile(file, os.O_CREATE|os.O_EXCL|os.O_WRONLY, 0o666) // the umask applies
	if err != nil {
		return nil, err
	}
	defer func() { err = errors.Join(err, f.Close()) }()
	inner = norm.NFC.String(inner)
	w := &arcWriter{ctx: ctx, out: f, done: done, inner: inner, prefix: inner}
	var gz *gzip.Writer
	switch format {
	case "zip":
		w.zip = zip.NewWriter(w)
	case "gz":
		gz = gzip.NewWriter(w)
		w.tar = tar.NewWriter(gz)
	default:
		w.tar = tar.NewWriter(w)
	}
	switch {
	case old == "":
	case format == "zip":
		err = w.copyZip(old, drop)
	default:
		err = w.copyTar(old, format == "gz", drop)
	}
	if err != nil {
		return nil, err
	}
	for _, src := range srcs {
		if err := w.add(src); err != nil {
			return nil, err
		}
	}
	if w.zip != nil {
		return w.extra, w.zip.Close()
	}
	if err := w.tar.Close(); err != nil {
		return nil, err
	}
	if gz != nil {
		return w.extra, gz.Close()
	}
	return w.extra, nil
}

// contents maps the files of an archive to their sizes, -1 for what is no regular file.
func (a *archive) contents() map[string]int64 {
	all := map[string]int64{}
	for p, n := range a.nodes {
		switch {
		case n.dir:
		case n.mode.IsRegular():
			all[norm.NFC.String(p)] = n.size
		default:
			all[norm.NFC.String(p)] = -1
		}
	}
	return all
}

// addContents puts the files of src on the disk into all, as members of inner.
func addContents(ctx context.Context, all map[string]int64, inner, src string) (size int64, err error) {
	top := path.Join(inner, filepath.Base(src))
	err = filepath.WalkDir(src, func(p string, d fs.DirEntry, err error) error {
		if ctx.Err() != nil {
			return errCancelled
		}
		if err != nil || d.IsDir() {
			return err
		}
		fi, err := d.Info()
		if err != nil {
			return err
		}
		rel, err := filepath.Rel(src, p)
		if err != nil {
			return err
		}
		n := int64(-1)
		if fi.Mode().IsRegular() {
			n = fi.Size()
			size += n
		}
		all[norm.NFC.String(path.Join(top, rel))] = n
		return nil
	})
	return size, err
}

// verify compares the list of a new archive, as tar reads it, with what it must hold.
func verify(ctx context.Context, file string, need map[string]int64) error {
	if len(need) == 0 {
		return nil // tar takes an empty zip for damaged
	}
	a, err := openArchive(ctx, file, filepath.Base(file), 1<<62)
	if err != nil {
		return err
	}
	if got := a.contents(); !maps.Equal(got, need) {
		return fmt.Errorf("the new archive would hold %d files instead of %d, or other sizes; nothing was changed", len(got), len(need))
	}
	return nil
}

// compress makes a new archive in dir.
func compress(ctx context.Context, srcs []string, dir, name string, report func(done, total int64)) error {
	if err := validName(name); err != nil {
		return err
	}
	format, target := writeFormat(name), filepath.Join(dir, name)
	if format == "" {
		return errArchiveType
	}
	if _, err := os.Lstat(target); err == nil {
		return fmt.Errorf("%s already exists", name)
	}
	if err := notStaging(dir); err != nil {
		return err
	}
	need, total := map[string]int64{}, int64(0)
	for _, s := range srcs {
		n, err := addContents(ctx, need, "", s)
		if err != nil {
			return err
		}
		total += n
	}
	st, err := newStaging(dir)
	if err != nil {
		return err
	}
	defer st.remove()
	tmp := filepath.Join(st.dir, name)
	var done atomic.Int64
	stop := watch(ctx, func() (int64, int64) { return done.Load(), total }, report)
	_, err = writeArchive(ctx, tmp, format, "", nil, "", srcs, &done)
	stop()
	if err == nil {
		err = verify(ctx, tmp, need)
	}
	if err != nil {
		return err
	}
	return renameExcl(tmp, target)
}

var errLastFile = errors.New("the archive would hold no files: move the archive itself to the Trash instead")

// arcChange is a change of an existing archive: srcs go into inner, the members in remove go away.
type arcChange struct {
	file, inner string
	seen        os.FileInfo // what the user saw, if anything
	srcs        []string
	remove      []string
	resolve     func(target string) Decision
	skipped     func(src string)
	report      func(done, total int64)
}

// run returns how many of srcs, or of the members to remove, were done.
func (c arcChange) run(ctx context.Context) (int, error) {
	file, err := filepath.EvalSymlinks(c.file)
	if err != nil {
		return 0, err
	}
	name, dir := filepath.Base(file), filepath.Dir(file)
	format := writeFormat(name)
	if format == "" {
		return 0, errArchiveType
	}
	if err := notStaging(dir); err != nil {
		return 0, err
	}
	before, err := os.Stat(file)
	if err != nil {
		return 0, err
	}
	if c.seen != nil && !sameState(c.seen, before) {
		return 0, errors.New("the archive has changed: look at it again")
	}
	a, err := openArchive(ctx, file, name, 1<<62)
	if err != nil {
		return 0, err
	}
	drop := map[string]bool{}
	for _, p := range c.remove {
		drop[norm.NFC.String(p)] = true
	}
	srcs, err := c.settle(a, before, drop)
	if err != nil {
		return 0, err
	}
	n := len(srcs) + len(c.remove)
	if n == 0 {
		return 0, nil
	}
	need, total := a.contents(), before.Size()
	maps.DeleteFunc(need, func(p string, _ int64) bool { return dropped(p, drop) })
	for _, s := range srcs {
		size, err := addContents(ctx, need, norm.NFC.String(c.inner), s)
		if err != nil {
			return 0, err
		}
		total += size
	}
	if len(need) == 0 {
		return 0, errLastFile
	}
	st, err := newStaging(dir)
	if err != nil {
		return 0, err
	}
	keep := false
	defer func() {
		if keep {
			st.lock.Close()
		} else {
			st.remove()
		}
	}()
	tmp := filepath.Join(st.dir, name)
	var done atomic.Int64
	stop := watch(ctx, func() (int64, int64) { return done.Load(), total }, c.report)
	extra, err := writeArchive(ctx, tmp, format, file, drop, c.inner, srcs, &done)
	stop()
	if err == nil {
		for _, p := range extra {
			delete(need, norm.NFC.String(memberPath(p)))
		}
		if len(need) == 0 {
			return 0, errLastFile
		}
		err = verify(ctx, tmp, need)
	}
	if err != nil {
		return 0, err
	}
	keep, err = replace(ctx, tmp, file, before)
	return n, err
}

// settle leaves out the sources that the user skips, and drops the members they replace.
func (c arcChange) settle(a *archive, self os.FileInfo, drop map[string]bool) ([]string, error) {
	dir, ok := "", c.inner == ""
	for p, n := range a.nodes {
		if n.dir && norm.NFC.String(p) == norm.NFC.String(c.inner) {
			dir, ok = p, true
		}
	}
	if !ok {
		return nil, fmt.Errorf("%s is no longer in the archive", c.inner)
	}
	var srcs []string
	var all *Decision
	for _, s := range c.srcs {
		fi, err := os.Lstat(s)
		if err != nil {
			return nil, err
		}
		in := os.SameFile(fi, self)
		if fi.IsDir() {
			if in, err = inside(filepath.Dir(a.file), fi); err != nil {
				return nil, err
			}
		}
		if in {
			return nil, fmt.Errorf("%s: cannot put an archive into itself", filepath.Base(s))
		}
		base := norm.NFC.String(filepath.Base(s))
		i := slices.IndexFunc(a.kids[dir], func(k string) bool { return norm.NFC.String(path.Base(k)) == base })
		if i >= 0 {
			old := a.kids[dir][i]
			d := Cancel
			if all != nil {
				d = *all
			} else {
				d = c.resolve(filepath.Join(a.title, old))
			}
			switch d {
			case SkipAll, OverwriteAll:
				all = &d
			case Skip, Overwrite:
			default:
				return nil, errCancelled
			}
			if d == Skip || d == SkipAll {
				if c.skipped != nil {
					c.skipped(s)
				}
				continue
			}
			drop[norm.NFC.String(old)] = true
		}
		srcs = append(srcs, s)
	}
	return srcs, nil
}

// replace puts the new archive in the place of the old one, with its mode and quarantine mark. The
// name always leads to a whole archive. keep means that the old one is still in the directory of
// tmp, because neither the Trash nor its own place would take it.
func replace(ctx context.Context, tmp, file string, before os.FileInfo) (keep bool, err error) {
	mark, err := quarantineOf(file)
	if err == nil {
		err = quarantine(mark, tmp)
	}
	if err == nil {
		err = os.Chmod(tmp, before.Mode().Perm())
	}
	if err != nil {
		return false, err
	}
	old := tmp
	unchanged := func() error {
		now, err := os.Lstat(file)
		if err == nil && !sameState(now, before) {
			err = errors.New("another program has changed the archive; nothing was done")
		}
		if ctx.Err() != nil {
			err = errCancelled
		}
		return err
	}
	if err := unchanged(); err != nil {
		return false, err
	}
	err = swap(tmp, file)
	if errors.Is(err, unix.ENOTSUP) || errors.Is(err, unix.EINVAL) { // exFAT: keep a copy of the old one
		old = filepath.Join(filepath.Dir(tmp), "old", filepath.Base(file))
		if err = os.Mkdir(filepath.Dir(old), 0o700); err == nil {
			err = exec.CommandContext(ctx, "/bin/cp", "-p", file, old).Run()
		}
		if err == nil {
			err = unchanged()
		}
		if err == nil {
			err = os.Rename(tmp, file)
		}
	}
	if err != nil {
		return false, err
	}
	placed, err := os.Lstat(file)
	if err != nil {
		return true, err
	}
	if err := trash(old); err != nil {
		now, serr := os.Lstat(file)
		if serr != nil || !sameState(now, placed) { // another program has saved there
			return true, fmt.Errorf("%w; the old archive is %s", err, old)
		}
		if back := os.Rename(old, file); back != nil {
			return true, fmt.Errorf("%w; the old archive is %s", err, old)
		}
		return false, fmt.Errorf("%w; the archive is as before", err)
	}
	return false, nil
}

var swap = func(a, b string) error { return unix.RenamexNp(a, b, unix.RENAME_SWAP) }

func sameState(a, b os.FileInfo) bool {
	return os.SameFile(a, b) && a.Size() == b.Size() && a.ModTime().Equal(b.ModTime())
}
