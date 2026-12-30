package main

import (
	"context"
	"os"
	"os/exec"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/charmbracelet/x/ansi"
)

func TestConfig(t *testing.T) {
	c, err := parseConfig(`
time_format = "2006"
[colors]
dir = "#ff0000"
[[files]]
match = ["*.go"]
edit = "!zed"
[[files]]
match = ["*.g*"]
edit = "never"
view = "v {} | less"
`)
	if err != nil {
		t.Fatal(err)
	}
	edit := func(r rule) string { return r.Edit }
	view := func(r rule) string { return r.View }
	if c.lookup("Main.GO", edit) != "!zed" || c.lookup("main.go", view) != "v {} | less" || c.lookup("a.md", view) != "@markdown" ||
		c.lookup("x", edit) == "" || c.Colors["dir"] != "#ff0000" || c.Colors["link"] != "6" {
		t.Fatalf("%+v", c)
	}
	if _, err := parseConfig(defaultConfig); err != nil {
		t.Fatal("template:", err)
	}
	// The commented examples of the template must work when uncommented.
	un := strings.ReplaceAll(strings.ReplaceAll(defaultConfig[strings.Index(defaultConfig, "# [[files]]"):], "# ", ""), "#\n", "\n")
	if c, err := parseConfig(un); err != nil || c.lookup("a.json", view) != "jq -C . {} | less -R" {
		t.Fatal("template examples:", err)
	}
	for _, bad := range []string{"unknown = 1", "[colors]\ndirs = \"1\"", "[colors]\ndir = \"red\"", "[[files]]\nview = \"x\"", "[[files]]\nmatch = [\"[\"]", "[[files]]\nkind = [\"pictures\"]", "[[files]]\nkind = [\"images\"]\nactions = [{name = \"x\"}]"} {
		if _, err := parseConfig(bad); err == nil {
			t.Errorf("accepted %q", bad)
		}
	}
}

func TestCommandGetsPathAsArgument(t *testing.T) {
	nasty := `a'b "$(touch pwned)"; {} й`
	for _, c := range []string{"printf %s", "printf %s {} | cat"} {
		args := shellArgs(c, "/", nasty)
		out, err := exec.Command(args[0], args[1:]...).Output()
		if err != nil || string(out) != nasty {
			t.Fatalf("%s: %q %v", c, out, err)
		}
	}
}

func TestPreviewIsSafeToDraw(t *testing.T) {
	dir := t.TempDir()
	f := write(t, dir+"/f", "a\x1b]0;title\x07\tb\x1b[31mred\r\nlast")
	lines, _, _ := loadPreview(context.Background(), f, "", false, true, 1<<20)
	if len(lines) != 2 || strings.ContainsAny(strings.Join(lines, ""), "\x1b\x07\t\r") {
		t.Fatalf("%q", lines)
	}
	lines, _, _ = loadPreview(context.Background(), f, "cat", false, true, 1<<20)
	if s := strings.Join(lines, ""); !strings.Contains(s, "\x1b[31mred") || strings.Contains(s, "\x1b]") {
		t.Fatalf("%q", lines)
	}
	if lines, _, _ = loadPreview(context.Background(), write(t, dir+"/bin", "\x00\x01"), "", false, true, 1<<20); !strings.HasPrefix(lines[0], "binary") {
		t.Fatalf("%q", lines)
	}
}

func TestSort(t *testing.T) {
	now := time.Now()
	es := []entry{{name: "b", size: 1, mtime: now}, {name: "a", size: 2, mtime: now.Add(-time.Hour)}, {name: "z", dir: true}}
	for by, want := range map[string]string{"name": "zab", "-name": "zba", "size": "zab", "-size": "zba", "mtime": "zba", "bogus": "zab"} {
		sortEntries(es, true, by)
		if got := es[0].name + es[1].name + es[2].name; got != want {
			t.Errorf("%s: %s, want %s", by, got, want)
		}
	}
}

func TestActions(t *testing.T) {
	c, err := parseConfig(`
[kinds]
mine = ["*.x"]
[[files]]
kind = ["mine", "images"]
open = "@menu"
actions = [{name = "One", run = "true"}, {name = "Quick Look", run = "own"}]
`)
	if err != nil {
		t.Fatal(err)
	}
	names := func(es ...entry) string {
		var ns []string
		for _, a := range c.actionsFor(es) {
			ns = append(ns, a.Name)
		}
		return strings.Join(ns, ",")
	}
	for got, want := range map[string]string{
		names(entry{name: "a.X"}):                            "One,Quick Look,Reveal in Finder,File type,Compress,Permissions",
		names(entry{name: "a.x"}, entry{name: "b.txt"}):      "Quick Look,Reveal in Finder,File type,Compress,Permissions",
		names(entry{name: "a.x", dir: true}):                 "Quick Look,Reveal in Finder,File type,Compress,Permissions",
		names(entry{name: "a.tar.gz"}, entry{name: "b.zip"}): "Extract to the other panel,Quick Look,Reveal in Finder,File type,Compress,Permissions",
	} {
		if got != want {
			t.Errorf("got %s, want %s", got, want)
		}
	}
	if c.actionsFor([]entry{{name: "a.x"}})[1].Run != "own" || c.lookup("p.png", func(r rule) string { return r.Open }) != "@menu" {
		t.Error("the user's rules do not go first")
	}
}

func TestExtractNeverOverwrites(t *testing.T) {
	dir := t.TempDir()
	write(t, dir+"/src/f", "new")
	arc := dir + "/it's $(x).tar.gz"
	makeArchive(t, "-czf", arc, "-C", dir+"/src", "f")
	os.Mkdir(dir+"/dst", 0o755)
	if err := extractAll(context.Background(), []string{arc}, dir+"/dst", nil); err != nil {
		t.Fatal(err)
	}
	f := dir + "/dst/it's $(x)/f"
	want(t, f, "new")
	write(t, f, "mine")
	if err := extractAll(context.Background(), []string{arc}, dir+"/dst", nil); err == nil {
		t.Error("no error for an existing directory")
	}
	want(t, f, "mine")
}

func TestPictureLinesFit(t *testing.T) {
	if c, r := fitCells(40, 40, 14, 32, 100, 50); c != 3 || r != 2 {
		t.Errorf("small: %dx%d", c, r)
	}
	if c, r := fitCells(1200, 600, 10, 20, 60, 50); c != 60 || r != 15 {
		t.Errorf("wide: %dx%d", c, r)
	}
	p := &picture{id: 300, cols: 7, rows: 3}
	for _, l := range p.lines(10) {
		if ansi.StringWidth(l) != 8 || ansi.Truncate(l, 10, "") != l { // the renderer truncates too
			t.Errorf("width %d", ansi.StringWidth(l))
		}
	}
}

func TestKindColors(t *testing.T) {
	c, err := parseConfig("[colors]\nmine = \"#123456\"\ncode = \"\"\n[kinds]\nmine = [\"todo*\"]")
	if err != nil {
		t.Fatal(err)
	}
	for name, want := range map[string]string{"TODO.md": "#123456", "a.md": "3", "a.go": "", "Makefile": "109", ".zshrc": "109",
		"a.PNG": "5", "a.zip": "1", "a.dylib": "2", "whatever": ""} {
		if got := c.kindColor(name); got != want {
			t.Errorf("%s: %q, want %q", name, got, want)
		}
	}
	for k := range defaultKinds {
		if defaultColors[k] == "" || !slices.Contains(orderKinds(nil), k) {
			t.Errorf("kind %s has no color or no place in the order", k)
		}
	}
}
