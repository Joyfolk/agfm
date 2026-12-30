package main

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"testing"
)

// setup replaces the Trash with a temporary directory and returns a work dir.
func setup(t *testing.T) (dir, bin string) {
	t.Helper()
	dir, bin = t.TempDir(), t.TempDir()
	old := trash
	trash = func(paths ...string) error {
		for _, p := range paths {
			if err := os.Rename(p, filepath.Join(bin, filepath.Base(p))); err != nil {
				return err
			}
		}
		return nil
	}
	t.Cleanup(func() { trash = old })
	return dir, bin
}

func write(t *testing.T, path, body string) string {
	t.Helper()
	if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(path, []byte(body), 0o644); err != nil {
		t.Fatal(err)
	}
	return path
}

func want(t *testing.T, path, body string) {
	t.Helper()
	b, err := os.ReadFile(path)
	if err != nil || string(b) != body {
		t.Fatalf("%s = %q, %v; want %q", path, b, err, body)
	}
}

func gone(t *testing.T, path string) {
	t.Helper()
	if _, err := os.Lstat(path); !errors.Is(err, os.ErrNotExist) {
		t.Fatalf("%s still exists (%v)", path, err)
	}
}

func always(d Decision) func(string) Decision { return func(string) Decision { return d } }

func TestCopyAndMove(t *testing.T) {
	dir, _ := setup(t)
	write(t, dir+"/a/sub/-odd name й", "x")
	if err := os.Symlink("nowhere", dir+"/a/link"); err != nil {
		t.Fatal(err)
	}
	os.Mkdir(dir+"/b", 0o755)
	os.Mkdir(dir+"/c", 0o755)
	if n, err := (transfer{resolve: always(Cancel)}).run(context.Background(), []string{dir + "/a/sub", dir + "/a/link"}, dir+"/b"); n != 2 || err != nil {
		t.Fatal(n, err)
	}
	want(t, dir+"/b/sub/-odd name й", "x")
	want(t, dir+"/a/sub/-odd name й", "x")
	if l, _ := os.Readlink(dir + "/b/link"); l != "nowhere" {
		t.Fatalf("link = %q", l)
	}
	if n, err := (transfer{move: true, resolve: always(Cancel)}).run(context.Background(), []string{dir + "/a/sub"}, dir+"/c"); n != 1 || err != nil {
		t.Fatal(n, err)
	}
	want(t, dir+"/c/sub/-odd name й", "x")
	gone(t, dir+"/a/sub")
}

func TestConflicts(t *testing.T) {
	for _, move := range []bool{false, true} {
		dir, bin := setup(t)
		src := write(t, dir+"/a/f", "new")
		write(t, dir+"/b/f", "old")
		if n, err := (transfer{move: move, resolve: always(Skip)}).run(context.Background(), []string{src}, dir+"/b"); n != 0 || err != nil {
			t.Fatal(n, err)
		}
		want(t, dir+"/b/f", "old")
		want(t, src, "new")
		if _, err := (transfer{move: move, resolve: always(Cancel)}).run(context.Background(), []string{src}, dir+"/b"); !errors.Is(err, errCancelled) {
			t.Fatal(err)
		}
		if n, err := (transfer{move: move, resolve: always(Overwrite)}).run(context.Background(), []string{src}, dir+"/b"); n != 1 || err != nil {
			t.Fatal(n, err)
		}
		want(t, dir+"/b/f", "new")
		want(t, bin+"/f", "old") // the replaced file is recoverable
	}
}

func TestAnswerForAllIsAskedOnce(t *testing.T) {
	dir, _ := setup(t)
	srcs := []string{write(t, dir+"/a/1", "n"), write(t, dir+"/a/2", "n")}
	write(t, dir+"/b/1", "o")
	write(t, dir+"/b/2", "o")
	asked := 0
	tr := transfer{resolve: func(string) Decision { asked++; return OverwriteAll }}
	if n, err := tr.run(context.Background(), srcs, dir+"/b"); n != 2 || err != nil || asked != 1 {
		t.Fatal(n, err, asked)
	}
	want(t, dir+"/b/2", "n")
}

func TestRefusesToDestroySource(t *testing.T) {
	dir, _ := setup(t)
	write(t, dir+"/x/x/f", "keep")
	os.Symlink(dir+"/x", dir+"/alias")
	cases := map[string][2]string{
		"same directory":         {dir + "/x", dir},
		"into itself":            {dir + "/x", dir + "/x"},
		"into its child":         {dir + "/x", dir + "/x/x"},
		"into itself by symlink": {dir + "/x", dir + "/alias/x"},
		"target holds source":    {dir + "/x/x", dir},
	}
	for name, c := range cases {
		for _, move := range []bool{false, true} {
			if n, err := (transfer{move: move, resolve: always(OverwriteAll)}).run(context.Background(), []string{c[0]}, c[1]); err == nil || n != 0 {
				t.Errorf("%s (move=%v): not refused", name, move)
			}
			want(t, dir+"/x/x/f", "keep")
		}
	}
}

func TestCancelledCopyLeavesNothing(t *testing.T) {
	dir, _ := setup(t)
	src := write(t, dir+"/a/f", "new")
	write(t, dir+"/b/f", "old")
	ctx, cancel := context.WithCancel(context.Background())
	tr := transfer{resolve: func(string) Decision { cancel(); return Overwrite }}
	if _, err := tr.run(ctx, []string{src}, dir+"/b"); !errors.Is(err, errCancelled) {
		t.Fatal(err)
	}
	want(t, dir+"/b/f", "old")
	if es, _ := os.ReadDir(dir + "/b"); len(es) != 1 {
		t.Fatalf("leftovers: %v", es)
	}
}

func TestRename(t *testing.T) {
	dir, _ := setup(t)
	write(t, dir+"/a", "a")
	write(t, dir+"/b", "b")
	if err := rename(dir, "a", "b"); err == nil {
		t.Fatal("rename replaced an existing file")
	}
	want(t, dir+"/b", "b")
	if err := rename(dir, "a", "A"); err != nil {
		t.Fatal("case-only rename:", err)
	}
	if err := rename(dir, "b", "../c"); err == nil {
		t.Fatal("rename left the directory")
	}
}
