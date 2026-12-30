package main

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"syscall"
	"testing"
	"time"

	tea "github.com/charmbracelet/bubbletea"
)

// Tests for the promises in README: what another process can and cannot do, and what is never lost.

func outsidePanel(t *testing.T, config string) (*panel, string) {
	t.Helper()
	home := t.TempDir()
	t.Setenv("HOME", home)
	t.Setenv("XDG_CONFIG_HOME", home)
	if config != "" {
		write(t, home+"/agfm/config.toml", config)
	}
	dir := t.TempDir()
	write(t, dir+"/secret-plan.txt", "x")
	write(t, dir+"/other.txt", "y")
	m := newPanel(agterm{session: "S"}, "left", dir)
	m.w, m.h = 80, 20
	if err := m.load(""); err != nil {
		t.Fatal(err)
	}
	return m, dir
}

func ask(t *testing.T, m *panel, cmd string, args ...string) (reply, string) {
	t.Helper()
	done := make(chan reply, 1)
	m.Update(ctlMsg{request{Op: "do", Cmd: cmd, Args: args}, done})
	r := <-done
	b, _ := json.Marshal(r)
	return r, string(b)
}

func TestOutsideCannotListADirectory(t *testing.T) {
	m, _ := outsidePanel(t, "")
	for _, c := range [][]string{{"select", "*"}, {"select", "s*"}, {"select", "zzz*"}, {"state"}, {"unselect", "o*"}, {"select", "s*["}, {"select", "z*["}} {
		r, all := ask(t, m, c[0], c[1:]...)
		if r.Error != "" || strings.Contains(all, "secret") || strings.Contains(all, "other.txt") {
			t.Errorf("%v: %s", c, all)
		}
	}
	if !m.selected["secret-plan.txt"] || m.selected["other.txt"] {
		t.Errorf("the selection itself is wrong: %v", m.selected)
	}
	// What the caller names and what the user marks is told.
	if r, _ := ask(t, m, "select", "secret-plan.txt"); len(r.State.Selected) != 1 {
		t.Errorf("by name: %v", r.State.Selected)
	}
	ask(t, m, "unselect")
	ask(t, m, "select", "*")
	m.key(tea.KeyMsg{Type: tea.KeyEnd})
	m.Update(space) // unmarks
	m.key(tea.KeyMsg{Type: tea.KeyEnd})
	m.Update(space)
	if r, _ := ask(t, m, "state"); len(r.State.Selected) != 1 || r.State.Cursor == "" {
		t.Errorf("by key: %+v", r.State)
	}
	// All or nothing.
	ask(t, m, "unselect")
	if r, _ := ask(t, m, "select", "other.txt", "absent"); r.Error == "" || len(m.selected) != 0 {
		t.Errorf("partial selection: %v", m.selected)
	}
}

func TestOutsidePreviewRunsNoUserCommand(t *testing.T) {
	trap := filepath.Join(t.TempDir(), "ran")
	m, dir := outsidePanel(t, fmt.Sprintf("[[files]]\nmatch = [\"*.txt\"]\npreview = \"touch %s; cat\"\n", trap))
	if m.failed {
		t.Fatal(m.status)
	}
	run := func(cmd tea.Cmd) string {
		m.update(cmd())
		return strings.Join(m.pv.lines, "\n")
	}
	ask(t, m, "cursor", "other.txt")
	if c := m.previewCommand("other.txt"); strings.Contains(c, "touch") {
		t.Errorf("after a command from outside: %s", c)
	}
	// A raw request, with a command and escape sequences of its own.
	run(m.startPreview(previewReqMsg{Dir: dir + "/other.txt", Title: "t", Cmd: "touch " + trap + "; cat"}))
	if got := run(m.startPreview(previewReqMsg{Title: "t", Lines: []string{"a\x1b]0;evil\x07b\x1b[2J"}})); strings.ContainsAny(got, "\x07") || strings.Contains(got, "\x1b]") || strings.Contains(got, "\x1b[2J") {
		t.Errorf("%q", got)
	}
	gone(t, trap)
	m.stopPreview()
	m.Update(tea.KeyMsg{Type: tea.KeyEsc}) // a key that says nothing about the file
	if c := m.previewCommand("other.txt"); strings.Contains(c, "touch") {
		t.Errorf("after Esc: %s", c)
	}
	m.Update(tea.KeyMsg{Type: tea.KeyDown})
	if c := m.previewCommand("other.txt"); !strings.Contains(c, "touch") {
		t.Errorf("the user's own command is lost: %s", c)
	}
}

func TestRawSocket(t *testing.T) {
	m, dir := outsidePanel(t, "")
	os.MkdirAll(dir+"/sub", 0o755)
	var got []tea.Msg
	m.send = func(msg tea.Msg) {
		if c, ok := msg.(ctlMsg); ok {
			m.Update(c)
		}
		got = append(got, msg)
	}
	m.share()
	for _, op := range []string{"quit", "trash", "key"} {
		if r := m.handle(request{Op: op}); r.Error == "" {
			t.Errorf("%s is accepted", op)
		}
	}
	for _, c := range []string{"trash", "key", "action", "quit", "edit", "settings"} {
		if r := m.handle(request{Op: "do", Cmd: c, Args: []string{"x"}}); r.Error == "" {
			t.Errorf("do %s is accepted", c)
		}
	}
	for _, g := range got {
		if _, ok := g.(quitMsg); ok {
			t.Error("a stranger closes the panel")
		}
	}
	m.Update(cdMsg{"."})
	if m.dir != dir {
		t.Errorf("relative cd: %s", m.dir)
	}
	if r := m.handle(request{Op: "do", Cmd: "cd", Args: []string{"sub"}}); r.Error == "" || m.dir != dir {
		t.Errorf("relative cd command: %s", m.dir)
	}
	m.busy = true
	done := make(chan bool, 1)
	if m.Update(peerQuitMsg{done}); <-done {
		t.Error("quits during an operation")
	}
	m.Update(cdMsg{dir + "/sub"})
	if m.dir != dir {
		t.Error("cd during an operation")
	}
}

func TestSocketNames(t *testing.T) {
	t.Setenv("HOME", t.TempDir())
	if _, err := socketPath("../../x", "left"); err == nil {
		t.Error("session id with a path")
	}
	p, err := socketPath("S1", "left")
	if err != nil {
		t.Fatal(err)
	}
	write(t, p, "a file")
	if l, err := serve("S1", "left", nil); err == nil {
		l.Close()
		t.Error("serves over a file")
	}
	want(t, p, "a file")
}

func TestPickAnswersOnlyItsAsker(t *testing.T) {
	home, err := os.MkdirTemp("/tmp", "agfm") // socket paths are short
	if err != nil {
		t.Fatal(err)
	}
	defer os.RemoveAll(home)
	t.Setenv("HOME", home)
	try := func(id string, pid int) string {
		deliver, err := servePick(id, pid, func() {})
		if err != nil {
			t.Fatal(err)
		}
		p, _ := pickSocket(id)
		c, err := net.Dial("unix", p)
		if err != nil {
			t.Fatal(err)
		}
		defer c.Close()
		time.Sleep(50 * time.Millisecond)
		deliver(pickReply{Paths: []string{"/chosen"}})
		b, _ := io.ReadAll(c)
		return string(b)
	}
	if s := try("a", os.Getpid()); !strings.Contains(s, "/chosen") {
		t.Errorf("asker got %q", s)
	}
	if s := try("b", 1); s != "" {
		t.Errorf("a stranger got %q", s)
	}
}

func TestPickLeavesNoTraces(t *testing.T) {
	m, dir := pickPanel(t, pickOptions{Type: "file"})
	m.send = func(tea.Msg) {}
	m.Init()
	at(t, m, "sub")
	press(t, m, enter, up)
	if cmd := m.key(r('.')); cmd != nil {
		m.Update(cmd())
	}
	m.Update(sortMsg("size"))
	if !m.view.Hidden || m.view.Sort != "size" {
		t.Error("the view does not change")
	}
	gone(t, historyPath())
	p, _ := viewPath()
	gone(t, p)
	// A marked file that became a directory is not a file any more.
	at(t, m, "a.pdf")
	press(t, m, space)
	os.Remove(dir + "/a.pdf")
	os.Mkdir(dir+"/a.pdf", 0o755)
	press(t, m, r('5'))
	if m.pick.answer != nil {
		t.Errorf("%+v", m.pick.answer)
	}
}

func TestStagingIsOffLimits(t *testing.T) {
	dir, _ := setup(t)
	st, err := newStaging(dir)
	if err != nil {
		t.Fatal(err)
	}
	write(t, dir+"/mine", "1")
	if _, err := (transfer{move: true}).run(context.Background(), []string{dir + "/mine"}, st.dir); err == nil {
		t.Error("moved into a directory that will be deleted")
	}
	want(t, dir+"/mine", "1")
	upper := dir + "/" + strings.ToUpper(filepath.Base(st.dir))
	if _, err := os.Stat(upper); err == nil && notStaging(upper) == nil {
		t.Error("another spelling gets in")
	}
	os.Mkdir(dir+"/.agfm-1.partial", 0o755)
	if err := notStaging(dir + "/.agfm-1.partial"); err != nil {
		t.Errorf("leftovers are locked: %v", err)
	}
	// Someone put another directory in its place.
	os.Rename(st.dir, dir+"/away")
	write(t, st.dir+"/theirs", "2")
	st.remove()
	want(t, st.dir+"/theirs", "2")
}

func TestCancelDuringTheQuestion(t *testing.T) {
	dir, _ := setup(t)
	write(t, dir+"/f", "new")
	write(t, dir+"/d/f", "old")
	ctx, cancel := context.WithCancel(context.Background())
	_, err := transfer{move: true, resolve: func(string) Decision { cancel(); return Overwrite }}.run(ctx, []string{dir + "/f"}, dir+"/d")
	if err == nil {
		t.Error("goes on")
	}
	want(t, dir+"/f", "new")
	want(t, dir+"/d/f", "old")
}

func TestSourceThroughTheReplacedLink(t *testing.T) {
	dir, _ := setup(t)
	write(t, dir+"/real/link", "data")
	os.Mkdir(dir+"/dst", 0o755)
	os.Symlink(dir+"/real", dir+"/dst/link")
	if _, err := (transfer{move: true, resolve: always(Overwrite)}).run(context.Background(), []string{dir + "/dst/link/link"}, dir+"/dst"); err != nil {
		t.Fatal(err)
	}
	want(t, dir+"/dst/link", "data")
}

func TestReservedRename(t *testing.T) {
	dir, _ := setup(t)
	write(t, dir+"/a", "A")
	write(t, dir+"/b", "B")
	write(t, dir+"/d1/x", "1")
	write(t, dir+"/d2/x", "2")
	for _, c := range [][2]string{{"/a", "/b"}, {"/d1", "/d2"}, {"/a", "/d2"}, {"/d1", "/b"}} {
		if renameReserved(dir+c[0], dir+c[1]) == nil {
			t.Errorf("%v replaced", c)
		}
	}
	want(t, dir+"/b", "B")
	want(t, dir+"/d2/x", "2")
	if err := renameReserved(dir+"/absent", dir+"/n"); err == nil {
		t.Error("absent source")
	}
	gone(t, dir+"/n")
	for _, c := range [][2]string{{"/a", "/a2"}, {"/d1", "/d3"}} {
		if err := renameReserved(dir+c[0], dir+c[1]); err != nil {
			t.Error(err)
		}
	}
	want(t, dir+"/a2", "A")
	want(t, dir+"/d3/x", "1")
}

// AGFM_TEST_VOLUMES="/case-sensitive /exfat" also tries real volumes, in new directories there.
func TestOtherVolumes(t *testing.T) {
	vols := strings.Fields(os.Getenv("AGFM_TEST_VOLUMES"))
	if len(vols) != 2 {
		t.Skip("no volumes given")
	}
	setup(t)
	trash = func(ps ...string) error { return os.RemoveAll(ps[0]) } // setup restores it
	for i := range vols {
		d, err := os.MkdirTemp(vols[i], "agfm-test-")
		if err != nil {
			t.Fatal(err)
		}
		defer os.RemoveAll(d)
		vols[i] = d
	}
	src, dst := vols[0]+"/t", vols[1]+"/t"
	write(t, src+"/two/Report", "1")
	write(t, src+"/two/report", "2")
	write(t, src+"/ok/sub/f", "3")
	os.MkdirAll(dst, 0o755)
	mv := transfer{move: true, resolve: always(Overwrite)}
	if _, err := mv.run(context.Background(), []string{src + "/two"}, dst); err == nil {
		t.Error("two names became one")
	}
	want(t, src+"/two/Report", "1")
	want(t, src+"/two/report", "2")
	gone(t, dst+"/two")
	if _, err := mv.run(context.Background(), []string{src + "/ok"}, dst); err != nil {
		t.Fatal(err)
	}
	want(t, dst+"/ok/sub/f", "3")
	gone(t, src+"/ok")
	if es, _ := filepath.Glob(dst + "/.agfm-*"); len(es) > 0 {
		t.Error(es)
	}
	os.Link(src+"/two/Report", src+"/two/REPORT")
	if err := rename(src+"/two", "Report", "REPORT"); err == nil {
		t.Error("a hard link counts as renamed")
	}
}

func TestLimitedOutput(t *testing.T) {
	var out limited
	cmd := exec.CommandContext(context.Background(), "/usr/bin/head", "-c", "9000000", "/dev/zero")
	cmd.Stdout = &out
	if err := runQuiet(cmd, false); err != nil || out.buf.Len() != previewBytes*4 {
		t.Errorf("%v, %d bytes", err, out.buf.Len())
	}
}

func TestCancelEndsChildren(t *testing.T) {
	mark := filepath.Join(t.TempDir(), "late")
	ctx, cancel := context.WithTimeout(context.Background(), 200*time.Millisecond)
	defer cancel()
	start := time.Now()
	runQuiet(exec.CommandContext(ctx, "/bin/sh", "-c", "(sleep 1; touch "+mark+") | cat"), true)
	if d := time.Since(start); d > 900*time.Millisecond {
		t.Errorf("took %v", d)
	}
	time.Sleep(1100 * time.Millisecond)
	gone(t, mark)
}

func TestArchiveTricks(t *testing.T) {
	dir := t.TempDir()
	write(t, dir+"/v/f", "first")
	makeArchive(t, "-cf", dir+"/twice.tar", "-C", dir+"/v", "f")
	write(t, dir+"/v/f", "second!")
	makeArchive(t, "-rf", dir+"/twice.tar", "-C", dir+"/v", "f")
	a := open(t, dir+"/twice.tar", 1<<20)
	if _, err := a.extract(context.Background(), "f"); err == nil {
		t.Error("shows one version, F5 would copy another")
	}
	os.Mkdir(dir+"/out", 0o755)
	if _, err := a.copyOut(context.Background(), []string{"f"}, dir+"/out", transfer{resolve: always(Cancel)}); err != nil {
		t.Fatal(err)
	}
	want(t, dir+"/out/f", "second!")

	a.nodes["f"].twice = false
	a.close()
	if _, err := a.extract(context.Background(), "f"); err == nil || a.tmp.dir != "" {
		t.Error("extracts after it was left")
	}
	a.nodes["f"].size = 1 << 60
	if _, err := a.copyOut(context.Background(), []string{"f"}, dir+"/out", transfer{resolve: always(Cancel)}); err == nil || !strings.Contains(err.Error(), "free") {
		t.Errorf("no space: %v", err)
	}

	deep := &archive{nodes: map[string]*node{}, kids: map[string][]string{}}
	deep.add(&node{raw: strings.Repeat("d/", 1500) + "f"})
	if n := len(deep.tree(nil, "", "")); n > previewLines+1 {
		t.Errorf("%d lines", n)
	}

	os.WriteFile(dir+"/broken.tar.gz", append([]byte("\x1f\x8b\x08\x00"), bytes.Repeat([]byte{7}, 99)...), 0o644)
	if err := extractAll(context.Background(), []string{dir + "/broken.tar.gz"}, dir+"/out", nil); err == nil {
		t.Error("a broken archive is fine")
	}
	if es, _ := os.ReadDir(dir + "/out"); len(es) != 1 {
		t.Errorf("leftovers: %v", es)
	}
}

func TestBusyEndsEvenIfTheDirectoryIsUnreadable(t *testing.T) {
	m, dir := outsidePanel(t, "")
	cmd := m.background("", func(context.Context) statusMsg { return statusMsg{} })
	os.RemoveAll(dir)
	m.update(cmd())
	if m.shared.Busy {
		t.Error("the other panel sees it busy forever")
	}
}

func TestStartIsReported(t *testing.T) {
	m, dir := outsidePanel(t, "")
	makeArchive(t, "-cf", dir+"/a.tar", "-C", dir, "other.txt")
	m.send = func(tea.Msg) {}
	m.share()
	if m.shared.Ready {
		t.Error("ready at once")
	}
	cmd := m.update(goToMsg(dir + "/a.tar/absent/"))
	m.update(cmd())
	if !m.shared.Ready || m.shared.Fault == "" {
		t.Errorf("%+v", m.shared)
	}
}

func TestFinishWaitsForTheOperation(t *testing.T) {
	m, _ := outsidePanel(t, "")
	cleaned, started := false, make(chan bool)
	cmd := m.background("", func(ctx context.Context) statusMsg {
		close(started)
		<-ctx.Done()
		time.Sleep(50 * time.Millisecond)
		cleaned = true
		return statusMsg{}
	})
	go cmd()
	<-started
	m.finish()
	if !cleaned {
		t.Error("left in the middle")
	}
}

func TestExtractKeepsUmask(t *testing.T) {
	dir := t.TempDir()
	write(t, dir+"/f", "x")
	makeArchive(t, "-cf", dir+"/a.tar", "-C", dir, "f")
	old := syscall.Umask(0o077)
	defer syscall.Umask(old)
	os.Mkdir(dir+"/out", 0o755)
	if err := extractAll(context.Background(), []string{dir + "/a.tar"}, dir+"/out", nil); err != nil {
		t.Fatal(err)
	}
	if fi, _ := os.Stat(dir + "/out/a"); fi.Mode().Perm() != 0o700 {
		t.Error(fi.Mode())
	}
}

func TestPickKeepsAMarkedParent(t *testing.T) {
	m, dir := pickPanel(t, pickOptions{Type: "any"})
	os.MkdirAll(dir+"/sub/deep", 0o755)
	write(t, dir+"/sub/deep/f", "")
	at(t, m, "sub")
	press(t, m, space)
	at(t, m, "sub")
	press(t, m, enter)
	at(t, m, "deep")
	press(t, m, enter)
	at(t, m, "f")
	press(t, m, space, r('5'))
	if a := m.pick.answer; a == nil || strings.Join(a.Paths, " ") != dir+"/sub "+dir+"/sub/deep/f" {
		t.Fatalf("%+v", a)
	}
}

func TestSocketCloseSparesAFile(t *testing.T) {
	dir, err := os.MkdirTemp("/tmp", "agfm")
	if err != nil {
		t.Fatal(err)
	}
	defer os.RemoveAll(dir)
	l, err := listen(dir + "/s")
	if err != nil {
		t.Fatal(err)
	}
	os.Remove(dir + "/s")
	write(t, dir+"/s", "a file")
	l.Close()
	want(t, dir+"/s", "a file")
	if l, err = listen(dir + "/s2"); err != nil {
		t.Fatal(err)
	}
	l.Close()
	gone(t, dir+"/s2")
}

func TestOddPlaces(t *testing.T) {
	dir := t.TempDir()
	syscall.Mkfifo(dir+"/.agfm-pipe", 0o600)
	done := make(chan bool)
	go func() { notStaging(dir + "/.agfm-pipe"); close(done) }()
	select {
	case <-done:
	case <-time.After(2 * time.Second):
		t.Fatal("a pipe stops the panel")
	}
	write(t, dir+"/f", "x")
	makeArchive(t, "-cf", dir+"/a.tar", "-C", dir, "f")
	a := open(t, dir+"/a.tar", 1<<20)
	if _, err := a.extract(context.Background(), "f"); err != nil {
		t.Fatal(err)
	}
	if notStaging(a.tmp.dir) == nil {
		t.Error("the directory of extracted files can be entered")
	}
	a.close()
	m, _ := outsidePanel(t, "")
	if r := m.handle(request{Op: "do", Cmd: "select", Args: []string{strings.Repeat("*a", 1<<20)}}); r.Error == "" {
		t.Error("a huge pattern")
	}
	if i := indexName([]string{"é"}, "e\u0301"); i != 0 {
		t.Error(i)
	}
}

func TestSpaceInAPreviewSaysNothingAboutTheList(t *testing.T) {
	m, _ := outsidePanel(t, "")
	ask(t, m, "cursor", "other.txt")
	m.searching, m.search = true, "o"
	m.startPreview(previewReqMsg{Title: "t", Lines: []string{"x"}})
	m.Update(space)
	if !m.outside {
		t.Error("scrolling a preview approves the file under it")
	}
}

func TestDestinationSymlinkIsResolvedOnce(t *testing.T) {
	dir, _ := setup(t)
	for _, f := range []string{"/src/a", "/src/b", "/dst/a"} {
		write(t, dir+f, f)
	}
	st, err := newStaging(dir)
	if err != nil {
		t.Fatal(err)
	}
	os.Symlink(dir+"/dst", dir+"/link")
	swap := func(string) Decision {
		os.Remove(dir + "/link")
		os.Symlink(st.dir, dir+"/link")
		return Skip
	}
	if _, err := (transfer{move: true, resolve: swap}).run(context.Background(), []string{dir + "/src/a", dir + "/src/b"}, dir+"/link"); err != nil {
		t.Fatal(err)
	}
	st.remove()
	want(t, dir+"/dst/b", "/src/b")
}

func TestDestinationReplacedDuringTheQuestion(t *testing.T) {
	dir, _ := setup(t)
	for _, f := range []string{"/src/a", "/src/b", "/dst/a"} {
		write(t, dir+f, f)
	}
	st, err := newStaging(dir)
	if err != nil {
		t.Fatal(err)
	}
	swap := func(string) Decision {
		os.Rename(dir+"/dst", dir+"/moved")
		os.Symlink(st.dir, dir+"/dst")
		return Skip
	}
	if _, err := (transfer{move: true, resolve: swap}).run(context.Background(), []string{dir + "/src/a", dir + "/src/b"}, dir+"/dst"); err == nil {
		t.Error("goes on")
	}
	want(t, dir+"/src/b", "/src/b")
}

func TestSlowPatternsAreCutOff(t *testing.T) {
	m, _ := outsidePanel(t, "")
	m.entries = nil
	for i := range 50_000 {
		m.entries = append(m.entries, entry{name: fmt.Sprintf("%0200d", i)})
	}
	p := "*[" + strings.Repeat("x", 4000) + "]"
	start := time.Now()
	ask(t, m, "select", strings.Repeat("e\u0301", 1300))
	r, _ := ask(t, m, "select", p, p+"a", p+"b")
	if d := time.Since(start); d > 3*time.Second || r.Error == "" {
		t.Errorf("%v %q", d, r.Error)
	}
}
