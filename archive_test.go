package main

import (
	"archive/tar"
	"context"
	"errors"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"

	"golang.org/x/sys/unix"
	"golang.org/x/text/unicode/norm"
)

const big = 1 << 20

var weird = []string{"f*[1]?.txt", "fx1y.txt", "a -> b.txt", "new\nline", `back\slash`, "-dash", "йод и ёж.txt"}

func makeArchive(t *testing.T, args ...string) {
	t.Helper()
	if out, err := exec.Command("/usr/bin/tar", args...).CombinedOutput(); err != nil {
		t.Fatalf("tar: %s", out)
	}
}

func open(t *testing.T, file string, limit int64) *archive {
	t.Helper()
	a, err := openArchive(context.Background(), file, filepath.Base(file), limit)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(a.close)
	return a
}

func TestArchiveFormats(t *testing.T) {
	for _, name := range []string{"a.tar", "a.tar.gz", "a.tar.xz", "a.7z", "a.zip"} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			dir := t.TempDir()
			for _, n := range weird {
				write(t, filepath.Join(dir, "src/sub", n), "body of "+n)
			}
			os.Symlink("sub", dir+"/src/link")
			file := dir + "/" + name
			makeArchive(t, "-acf", file, "-C", dir+"/src", ".")
			a := open(t, file, big)
			var top, sub []string
			for _, e := range a.list("", true, true, "name") {
				top = append(top, e.name)
			}
			for _, e := range a.list("sub", true, true, "name")[1:] {
				sub = append(sub, e.name)
			}
			if !slices.Equal(top, []string{"..", "sub", "link"}) || a.nodes["link"].target != "sub" {
				t.Fatalf("top: %q", top)
			}
			if len(sub) != len(weird) {
				t.Fatalf("sub: %q", sub)
			}
			for _, n := range weird {
				if name == "a.zip" && strings.Contains(n, `\`) {
					continue // zip has no backslash in names
				}
				// tar on macOS stores й as two code points
				i := slices.IndexFunc(sub, func(s string) bool { return norm.NFC.String(s) == n })
				if i < 0 {
					t.Errorf("%q is not in the list", n)
					continue
				}
				member := "sub/" + sub[i]
				f, err := a.extract(context.Background(), member)
				if err != nil {
					t.Errorf("%q: %v", n, err)
					continue
				}
				want(t, f, "body of "+n)
				if time.Since(a.nodes[member].mtime) > time.Hour*24 {
					t.Errorf("%q: time %v", n, a.nodes[member].mtime)
				}
			}
			if _, err := a.extract(context.Background(), "link"); err == nil {
				t.Error("extracted a symlink")
			}
			tmp := a.tmp.dir
			a.close()
			gone(t, tmp)
		})
	}
}

func TestCopyOut(t *testing.T) {
	dir, bin := setup(t)
	write(t, dir+"/src/d/one", "new")
	write(t, dir+"/src/d/in/two", "2")
	write(t, dir+"/src/other", "no")
	makeArchive(t, "-czf", dir+"/a.tgz", "-C", dir+"/src", ".")
	a := open(t, dir+"/a.tgz", big)
	write(t, dir+"/dst/d/one", "old")
	if n, err := a.copyOut(context.Background(), []string{"d"}, dir+"/dst", transfer{resolve: always(Skip)}); n != 0 || err != nil {
		t.Fatal(n, err)
	}
	want(t, dir+"/dst/d/one", "old")
	if n, err := a.copyOut(context.Background(), []string{"d"}, dir+"/dst", transfer{resolve: always(Overwrite)}); n != 1 || err != nil {
		t.Fatal(n, err)
	}
	want(t, dir+"/dst/d/in/two", "2")
	want(t, bin+"/d/one", "old")
	if es, _ := os.ReadDir(dir + "/dst"); len(es) != 1 {
		t.Fatalf("leftovers: %v", es)
	}
}

func TestHostileArchive(t *testing.T) {
	dir, _ := setup(t)
	f, _ := os.Create(dir + "/evil.tar")
	w := tar.NewWriter(f)
	for _, h := range []tar.Header{
		{Name: "../../escape", Typeflag: tar.TypeReg, Size: 4, Mode: 0o644},
		{Name: "out", Typeflag: tar.TypeSymlink, Linkname: dir + "/victim"},
		{Name: "out/planted", Typeflag: tar.TypeReg, Size: 4, Mode: 0o644},
	} {
		w.WriteHeader(&h)
		if h.Size > 0 {
			w.Write([]byte("evil"))
		}
	}
	w.Close()
	f.Close()
	os.Mkdir(dir+"/victim", 0o755)
	os.MkdirAll(dir+"/x/y/dst", 0o755)
	a := open(t, dir+"/evil.tar", big)
	if a.nodes["escape"] == nil {
		t.Fatal("the name was not cleaned")
	}
	a.copyOut(context.Background(), []string{"escape", "out"}, dir+"/x/y/dst", transfer{resolve: always(Cancel)})
	gone(t, dir+"/x/escape")
	gone(t, dir+"/x/y/escape")
	gone(t, dir+"/victim/planted")
}

func TestBigArchives(t *testing.T) {
	dir := t.TempDir()
	write(t, dir+"/src/f", "text")
	for name, can := range map[string]struct{ list, extract bool }{"a.zip": {true, true}, "a.7z": {true, false}, "a.tar.gz": {false, false}} {
		makeArchive(t, "-acf", dir+"/"+name, "-C", dir+"/src", "f")
		a, err := openArchive(context.Background(), dir+"/"+name, name, 10) // every archive is over 10 bytes
		if (err == nil) != can.list {
			t.Errorf("%s: list: %v", name, err)
		}
		if err != nil {
			continue
		}
		if _, err := a.extract(context.Background(), "f"); (err == nil) != can.extract {
			t.Errorf("%s: extract: %v", name, err)
		}
		if _, err := a.copyOut(context.Background(), []string{"f"}, t.TempDir(), transfer{resolve: always(Cancel)}); (err == nil) != can.extract {
			t.Errorf("%s: copyOut: %v", name, err)
		}
		a.close()
	}
	a := open(t, dir+"/a.zip", 3) // the file inside is over the limit
	if _, err := a.extract(context.Background(), "f"); err == nil {
		t.Error("extracted a file over the limit")
	}
}

func TestPasswordDoesNotHang(t *testing.T) {
	dir := t.TempDir()
	write(t, dir+"/f", "secret")
	if out, err := exec.Command("/usr/bin/zip", "-jqP", "pw", dir+"/a.zip", dir+"/f").CombinedOutput(); err != nil {
		t.Fatal(string(out))
	}
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	if f, err := open(t, dir+"/a.zip", big).extract(ctx, "f"); err == nil || errors.Is(err, errCancelled) {
		t.Fatal(f, err)
	} else {
		t.Log(err)
	}
	if _, err := openArchive(ctx, dir+"/f", "f", big); err == nil {
		t.Fatal("opened a text file")
	}
}

func TestQuarantineIsPassedOn(t *testing.T) {
	dir, _ := setup(t)
	write(t, dir+"/src/f", "x")
	makeArchive(t, "-cf", dir+"/a.tar", "-C", dir+"/src", "f")
	const attr, mark = "com.apple.quarantine", "0081;00000000;Test;"
	if err := unix.Setxattr(dir+"/a.tar", attr, []byte(mark), 0); err != nil {
		t.Skip(err)
	}
	a := open(t, dir+"/a.tar", big)
	f, err := a.extract(context.Background(), "f")
	if err != nil {
		t.Fatal(err)
	}
	os.Mkdir(dir+"/dst", 0o755)
	if _, err := a.copyOut(context.Background(), []string{"f"}, dir+"/dst", transfer{resolve: always(Cancel)}); err != nil {
		t.Fatal(err)
	}
	for _, p := range []string{f, dir + "/dst/f"} {
		b := make([]byte, 100)
		if n, err := unix.Getxattr(p, attr, b); err != nil || !strings.HasPrefix(string(b[:n]), "00") {
			t.Errorf("%s: %q %v", p, b[:max(n, 0)], err)
		}
	}
}

func TestParseSize(t *testing.T) {
	for s, want := range map[string]int64{"200M": 200 << 20, "1.5g": 3 << 29, "10": 10, "0": 0} {
		if got, err := parseSize(s); got != want || err != nil {
			t.Errorf("%s: %d %v", s, got, err)
		}
	}
	for _, s := range []string{"", "M", "x", "-1M", "NaN"} {
		if _, err := parseSize(s); err == nil {
			t.Errorf("accepted %q", s)
		}
	}
}
