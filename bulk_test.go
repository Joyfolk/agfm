package main

import (
	"archive/tar"
	"archive/zip"
	"context"
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	tea "github.com/charmbracelet/bubbletea"
	"golang.org/x/sys/unix"
)

func asked(d Decision, n *int) func(string) Decision {
	return func(string) Decision { *n++; return d }
}

func TestMergeDirectories(t *testing.T) {
	for _, move := range []bool{false, true} {
		dir, bin := setup(t)
		for _, f := range []string{"src/d/new", "src/d/same", "src/d/sub/new", "src/d/sub/same", "src/d/.DS_Store", "dst/d/same", "dst/d/sub/same", "dst/d/old", "dst/d/.DS_Store"} {
			write(t, dir+"/"+f, f)
		}
		files, dirs := 0, 0
		tr := transfer{move: move, resolve: asked(OverwriteAll, &files), merge: asked(Merge, &dirs)}
		n, err := tr.run(context.Background(), []string{dir + "/src/d"}, dir+"/dst")
		if n != 1 || err != nil || files != 1 || dirs != 1 {
			t.Fatal(n, err, files, dirs)
		}
		for _, f := range []string{"new", "same", "sub/new", "sub/same"} {
			want(t, dir+"/dst/d/"+f, "src/d/"+f)
		}
		want(t, dir+"/dst/d/old", "dst/d/old")
		want(t, bin+"/same", "dst/d/sub/same") // the test Trash keeps the last one of a name
		if move {
			gone(t, dir+"/src/d")
		} else {
			want(t, dir+"/src/d/sub/new", "src/d/sub/new")
		}
	}
}

func TestMergeKeepsWhatIsSkipped(t *testing.T) {
	dir, _ := setup(t)
	for _, f := range []string{"src/d/new", "src/d/same", "dst/d/same"} {
		write(t, dir+"/"+f, f)
	}
	tr := transfer{move: true, resolve: always(Skip), merge: always(MergeAll)}
	if n, err := tr.run(context.Background(), []string{dir + "/src/d"}, dir+"/dst"); n != 0 || err != nil {
		t.Fatal(n, err)
	}
	want(t, dir+"/src/d/same", "src/d/same")
	want(t, dir+"/dst/d/same", "dst/d/same")
	want(t, dir+"/dst/d/new", "src/d/new")
}

func TestOverwriteAllAsksAboutDirectories(t *testing.T) {
	dir, _ := setup(t)
	for _, f := range []string{"src/a", "src/b/x", "src/c/x", "dst/a", "dst/b", "dst/c/y"} {
		write(t, dir+"/"+f, f)
	}
	files, dirs := 0, 0
	tr := transfer{resolve: asked(OverwriteAll, &files), merge: asked(Skip, &dirs)}
	n, err := tr.run(context.Background(), []string{dir + "/src/a", dir + "/src/b", dir + "/src/c"}, dir+"/dst")
	if n != 2 || err != nil || files != 2 || dirs != 1 {
		t.Fatal(n, err, files, dirs)
	}
	want(t, dir+"/dst/c/y", "dst/c/y")
}

func members(t *testing.T, file string) []string {
	t.Helper()
	var ns []string
	if strings.HasSuffix(file, ".zip") {
		r, err := zip.OpenReader(file)
		if err != nil {
			t.Fatal(err)
		}
		defer r.Close()
		for _, f := range r.File {
			ns = append(ns, f.Name)
		}
		return ns
	}
	out, err := exec.Command("/bin/sh", "-c", `case "$1" in *gz) gzip -dc "$1";; *) cat "$1";; esac`, "sh", file).Output()
	if err != nil {
		t.Fatal(err)
	}
	for r := tar.NewReader(strings.NewReader(string(out))); ; {
		h, err := r.Next()
		if err == io.EOF {
			return ns
		}
		if err != nil {
			t.Fatal(err)
		}
		ns = append(ns, h.Name)
	}
}

func TestChangeArchives(t *testing.T) {
	for _, name := range []string{"a.zip", "a.tar", "a.tar.gz"} {
		t.Run(name, func(t *testing.T) {
			dir, bin := setup(t)
			ctx := context.Background()
			write(t, dir+"/src/йод/a*b", "star")
			write(t, dir+"/src/йод/axb", "x")
			write(t, dir+"/src/йод/gone/deep", "deep")
			write(t, dir+"/src/top", "old")
			os.Link(dir+"/src/top", dir+"/src/hard")
			os.Symlink("top", dir+"/src/link")
			var srcs []string
			for _, n := range []string{"йод", "top", "hard", "link"} {
				srcs = append(srcs, dir+"/src/"+n)
			}
			file := dir + "/" + name
			if err := compress(ctx, srcs, dir, name, nil); err != nil {
				t.Fatal(err)
			}
			if err := compress(ctx, srcs, dir, name, nil); err == nil {
				t.Error("overwrites an archive")
			}
			first := members(t, file)
			os.Chmod(file, 0o600)

			write(t, dir+"/new/top", "new top")
			write(t, dir+"/new/ёж", "hedgehog")
			c := arcChange{file: file, inner: "йод", srcs: []string{dir + "/new/ёж", dir + "/new/top"}, resolve: always(Cancel)}
			if n, err := c.run(ctx); n != 2 || err != nil {
				t.Fatal(n, err)
			}
			want(t, bin+"/"+name, readFile(t, bin+"/"+name)) // the old one is in the Trash
			if got := members(t, file); !slices.Equal(got, append(slices.Clone(first), "йод/ёж", "йод/top")) {
				t.Fatalf("%q", got) // the spelling of й stays
			}
			c = arcChange{file: file, srcs: []string{dir + "/new/top"}, resolve: always(Skip)}
			if n, err := c.run(ctx); n != 0 || err != nil {
				t.Fatal(n, err)
			}
			c.resolve = always(Overwrite)
			if n, err := c.run(ctx); n != 1 || err != nil {
				t.Fatal(n, err)
			}
			c = arcChange{file: file, remove: []string{"йод/a*b", "йод/gone"}}
			if n, err := c.run(ctx); n != 2 || err != nil {
				t.Fatal(n, err)
			}
			if fi, _ := os.Stat(file); fi.Mode().Perm() != 0o600 {
				t.Error(fi.Mode())
			}
			out := t.TempDir()
			makeArchive(t, "-xf", file, "-C", out)
			want(t, out+"/top", "new top")
			want(t, out+"/hard", "old")
			want(t, out+"/йод/top", "new top")
			want(t, out+"/йод/axb", "x")
			gone(t, out+"/йод/a*b")
			gone(t, out+"/йод/gone")
			if l, _ := os.Readlink(out + "/link"); l != "top" {
				t.Errorf("link %q", l)
			}
			es, _ := os.ReadDir(dir)
			for _, e := range es {
				if strings.HasPrefix(e.Name(), ".agfm-") {
					t.Error("left behind", e.Name())
				}
			}
			before := readFile(t, file)
			for _, c := range []arcChange{
				{file: file, srcs: []string{dir}},
				{file: file, srcs: []string{file}},
				{file: file, inner: "nowhere", srcs: []string{dir + "/new/top"}},
				{file: file, remove: []string{"йод", "top", "hard", "link"}},
				{file: file, srcs: []string{dir + "/new/top"}, resolve: always(Cancel)},
			} {
				if _, err := c.run(ctx); err == nil {
					t.Errorf("%+v", c)
				}
			}
			stopped, cancel := context.WithCancel(ctx)
			cancel()
			if _, err := (arcChange{file: file, remove: []string{"top"}}).run(stopped); err == nil {
				t.Error("cancelled, but done")
			}
			want(t, file, before)
		})
	}
}

func readFile(t *testing.T, p string) string {
	t.Helper()
	b, err := os.ReadFile(p)
	if err != nil {
		t.Fatal(err)
	}
	return string(b)
}

func TestLinkedMemberIsNotLost(t *testing.T) {
	dir, _ := setup(t)
	write(t, dir+"/s/a", "data")
	os.Link(dir+"/s/a", dir+"/s/b")
	makeArchive(t, "-cf", dir+"/a.tar", "-C", dir+"/s", "a", "b")
	if _, err := (arcChange{file: dir + "/a.tar", remove: []string{"a"}}).run(context.Background()); err == nil {
		t.Error("b has lost its data")
	}
}

func TestRenameAll(t *testing.T) {
	dir := t.TempDir()
	reset := func() {
		os.RemoveAll(dir + "/x")
		for _, n := range []string{"a", "b", "c", "other"} {
			write(t, dir+"/x/"+n, n)
		}
	}
	reset()
	if n, err := renameAll(dir+"/x", []string{"a", "b", "c"}, []string{"b", "a", "C"}); n != 3 || err != nil {
		t.Fatal(n, err)
	}
	want(t, dir+"/x/b", "a")
	want(t, dir+"/x/a", "b")
	if !listed(dir+"/x", "C") {
		t.Error("the case has not changed")
	}
	if es, _ := os.ReadDir(dir + "/x"); len(es) != 4 {
		t.Error(es)
	}
	reset()
	if n, err := renameAll(dir+"/x", []string{"a", "b"}, []string{"b", "d"}); n != 2 || err != nil {
		t.Fatal(n, err)
	}
	want(t, dir+"/x/b", "a")
	want(t, dir+"/x/d", "b")
	for _, bad := range [][]string{{"q"}, {"q", "q"}, {"q", "OTHER"}, {"q", "../y"}, {"q", ""}, {"q", "r", "s"}} {
		reset()
		if n, err := renameAll(dir+"/x", []string{"a", "b"}, bad); n != 0 || err == nil {
			t.Errorf("%q: %d %v", bad, n, err)
		}
		want(t, dir+"/x/a", "a")
		want(t, dir+"/x/b", "b")
	}
}

func TestSameEntry(t *testing.T) {
	dir := t.TempDir()
	then := time.Now().Add(-time.Hour)
	for _, c := range []struct {
		name, a, b string
		same       bool
	}{{"equal", "text", "text", true}, {"size", "text", "longer", false}, {"contents", "text", "tixt", false}, {"empty", "", "", true}} {
		a, b := write(t, dir+"/a/"+c.name, c.a), write(t, dir+"/b/"+c.name, c.b)
		os.Chtimes(b, then, then)
		if same, err := sameEntry(context.Background(), a, b); same != c.same || err != nil {
			t.Error(c.name, same, err)
		}
	}
	if same, _ := sameEntry(context.Background(), dir+"/a/equal", dir+"/b/none"); same {
		t.Error("a missing file is not the same")
	}
	if same, _ := sameEntry(context.Background(), dir+"/a", dir+"/b/equal"); same {
		t.Error("a directory is not a file")
	}
}

func TestMouse(t *testing.T) {
	m, dir := outsidePanel(t, "")
	for _, n := range []string{"d1/in", "d2/in", "d3/in"} {
		write(t, filepath.Join(dir, n), "")
	}
	m.reload("")
	m.View()
	click := func(x, y int) {
		m.Update(tea.MouseMsg{X: x, Y: y, Action: tea.MouseActionPress, Button: tea.MouseButtonLeft})
	}
	click(3, 4) // .., d1, d2
	if m.entries[m.cursor].name != "d2" || m.outside {
		t.Fatal(m.entries[m.cursor].name, m.outside)
	}
	click(3, 0)
	click(3, 15)
	if m.entries[m.cursor].name != "d2" {
		t.Fatal("a click beside the list moves the cursor")
	}
	click(3, 4)
	if m.dir != dir+"/d2" {
		t.Fatal("double click: ", m.dir)
	}
	m.Update(tea.MouseMsg{Action: tea.MouseActionPress, Button: tea.MouseButtonWheelDown})
	if m.cursor != len(m.entries)-1 {
		t.Error("wheel")
	}
	m.busy = true
	click(3, 2)
	if m.cursor == 0 {
		t.Error("a click during an operation")
	}
}

func TestProgressIsReported(t *testing.T) {
	got := make(chan int64, 10)
	stop := watch(context.Background(), func() (int64, int64) { return 5, 10 }, func(done, _ int64) { got <- done })
	if <-got != 5 {
		t.Error("wrong amount")
	}
	stop()
	if s := amount(512, 1024); s != "512 of 1.0K, 50%" {
		t.Error(s)
	}
}

func TestReopenAfterAChange(t *testing.T) {
	m, dir := outsidePanel(t, "")
	setup(t)
	write(t, dir+"/s/d/one", "1")
	if err := compress(context.Background(), []string{dir + "/s/d"}, dir, "a.zip", nil); err != nil {
		t.Fatal(err)
	}
	m.inArchive(open(t, dir+"/a.zip", 1<<20), "d", "one")
	if m.reopen() != nil {
		t.Fatal("nothing has changed")
	}
	if _, err := (arcChange{file: dir + "/a.zip", inner: "d", srcs: []string{dir + "/other.txt"}}).run(context.Background()); err != nil {
		t.Fatal(err)
	}
	cmd := m.reopen()
	if cmd == nil {
		t.Fatal("the change was not noticed")
	}
	m.Update(cmd())
	if len(m.entries) != 3 || m.arc.inner != "d" || m.entries[m.cursor].name != "one" || m.busy {
		t.Errorf("%+v %q", m.entries, m.arc.inner)
	}
}

func TestArchiveIsNeverMissing(t *testing.T) {
	dir, bin := setup(t)
	ctx := context.Background()
	write(t, dir+"/s/a", "a")
	write(t, dir+"/s/b", "b")
	if err := compress(ctx, []string{dir + "/s/a", dir + "/s/b"}, dir, "x.zip", nil); err != nil {
		t.Fatal(err)
	}
	before := readFile(t, dir+"/x.zip")
	works, swaps := trash, swap
	t.Cleanup(func() { trash, swap = works, swaps })
	for _, sw := range []func(a, b string) error{swaps, func(string, string) error { return unix.ENOTSUP }} {
		swap = sw
		trash = func(...string) error { return os.ErrPermission }
		c := arcChange{file: dir + "/x.zip", remove: []string{"a"}}
		if _, err := c.run(ctx); err == nil {
			t.Error("the Trash has failed")
		}
		want(t, dir+"/x.zip", before)
		trash = func(ps ...string) error {
			if got := members(t, dir+"/x.zip"); len(got) != 1 {
				t.Error("the new archive is not in place", got)
			}
			return works(ps...)
		}
		if n, err := c.run(ctx); n != 1 || err != nil {
			t.Fatal(n, err)
		}
		want(t, bin+"/x.zip", before)
		write(t, dir+"/x.zip", before)
	}
	fi, _ := os.Stat(dir + "/x.zip")
	os.Chtimes(dir+"/x.zip", time.Time{}, time.Now().Add(time.Hour))
	if _, err := (arcChange{file: dir + "/x.zip", seen: fi, remove: []string{"a"}}).run(ctx); err == nil {
		t.Error("changed an archive the user has not seen")
	}
}

func TestAttributeFiles(t *testing.T) {
	for _, name := range []string{"x.zip", "x.tar"} {
		dir, _ := setup(t)
		write(t, dir+"/s/report", "r")
		write(t, dir+"/s/._report", "the user's own")
		write(t, dir+"/s/photo", "p")
		write(t, dir+"/s/._photo", appleDouble+strings.Repeat("\x00", 40))
		write(t, dir+"/s/keep", "k")
		var srcs []string
		for _, n := range []string{"report", "._report", "photo", "._photo", "keep"} {
			srcs = append(srcs, dir+"/s/"+n)
		}
		if _, err := writeArchive(context.Background(), dir+"/"+name, writeFormat(name), "", nil, "", srcs, new(atomic.Int64)); err != nil {
			t.Fatal(err)
		}
		_, err := (arcChange{file: dir + "/" + name, remove: []string{"report", "photo"}}).run(context.Background())
		if got := members(t, dir+"/"+name); err != nil || !slices.Equal(got, []string{"._report", "keep"}) {
			t.Errorf("%s: %q %v", name, got, err)
		}
	}
}

func TestSourceReplacedDuringTheMergeQuestion(t *testing.T) {
	dir, _ := setup(t)
	write(t, dir+"/src/d/a", "a")
	write(t, dir+"/dst/d/b", "b")
	write(t, dir+"/private/secret", "s")
	swapped := func(string) Decision {
		os.Rename(dir+"/src/d", dir+"/away")
		os.Symlink(dir+"/private", dir+"/src/d")
		return Merge
	}
	if _, err := (transfer{move: true, resolve: always(Skip), merge: swapped}).run(context.Background(), []string{dir + "/src/d"}, dir+"/dst"); err == nil {
		t.Error("goes on")
	}
	want(t, dir+"/private/secret", "s")
}

func TestFailedRenamesAreUndone(t *testing.T) {
	dir := t.TempDir()
	for _, n := range []string{"a", "b", "c"} {
		write(t, dir+"/"+n, n)
	}
	unix.Chflags(dir+"/b", unix.UF_IMMUTABLE)
	defer unix.Chflags(dir+"/b", 0)
	if n, err := renameAll(dir, []string{"c", "a", "b"}, []string{"d", "b", "a"}); n != 0 || err == nil {
		t.Error(n, err)
	}
	for _, n := range []string{"a", "b", "c"} {
		want(t, dir+"/"+n, n)
	}
	if es, _ := os.ReadDir(dir); len(es) != 3 {
		t.Error(es)
	}
}

func TestRollbackSparesANewerFile(t *testing.T) {
	dir, _ := setup(t)
	write(t, dir+"/s/a", "a")
	write(t, dir+"/s/b", "b")
	if err := compress(context.Background(), []string{dir + "/s/a", dir + "/s/b"}, dir, "x.zip", nil); err != nil {
		t.Fatal(err)
	}
	trash = func(...string) error {
		os.Remove(dir + "/x.zip")
		write(t, dir+"/x.zip", "saved by another program")
		return os.ErrPermission
	}
	_, err := (arcChange{file: dir + "/x.zip", remove: []string{"a"}}).run(context.Background())
	want(t, dir+"/x.zip", "saved by another program")
	if old, _ := filepath.Glob(dir + "/.agfm-*/x.zip"); err == nil || len(old) != 1 || !strings.Contains(err.Error(), old[0]) {
		t.Error(err, old)
	}
}

func TestLastFileWithAttributes(t *testing.T) {
	dir, _ := setup(t)
	srcs := []string{write(t, dir+"/s/photo", "p"), write(t, dir+"/s/._photo", appleDouble+"rest")}
	if _, err := writeArchive(context.Background(), dir+"/x.zip", "zip", "", nil, "", srcs, new(atomic.Int64)); err != nil {
		t.Fatal(err)
	}
	if _, err := (arcChange{file: dir + "/x.zip", remove: []string{"photo"}}).run(context.Background()); err == nil {
		t.Error("the archive is empty")
	}
}

func TestSourceReplacedDuringAFileQuestion(t *testing.T) {
	dir, _ := setup(t)
	for _, f := range []string{"src/d/a", "src/d/b", "dst/d/a"} {
		write(t, dir+"/"+f, f)
	}
	swapped := func(string) Decision {
		os.Rename(dir+"/src/d", dir+"/away")
		write(t, dir+"/src/d/b", "unrelated")
		return Skip
	}
	if _, err := (transfer{move: true, resolve: swapped, merge: always(Merge)}).run(context.Background(), []string{dir + "/src/d"}, dir+"/dst"); err == nil {
		t.Error("goes on")
	}
	want(t, dir+"/src/d/b", "unrelated")
}
