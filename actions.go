package main

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strings"

	tea "github.com/charmbracelet/bubbletea"
)

// action is an entry of the actions menu.
type action struct {
	Name string `toml:"name"`
	Run  string `toml:"run"`
	Wait bool   `toml:"wait"` // keep the terminal open after the command, to read its output
}

// defaultKinds are the categories of files; the config can change them and add new ones.
var defaultKinds = map[string][]string{
	"images": {"*.png", "*.jpg", "*.jpeg", "*.gif", "*.webp", "*.heic", "*.heif", "*.tif", "*.tiff", "*.bmp",
		"*.svg", "*.icns", "*.ico", "*.psd", "*.dng", "*.cr2", "*.nef", "*.arw"},
	"video": {"*.mp4", "*.mov", "*.m4v", "*.avi", "*.mkv", "*.webm"},
	"audio": {"*.mp3", "*.m4a", "*.wav", "*.flac", "*.aac", "*.ogg", "*.aiff"},
	"archives": {"*.zip", "*.jar", "*.tar", "*.tgz", "*.tbz", "*.txz", "*.tar.*", "*.7z", "*.rar", "*.gz", "*.bz2", "*.xz", "*.zst",
		"*.iso", "*.deb", "*.rpm", "*.cpio", "*.whl", "*.war", "*.ear", "*.apk", "*.ipa"},
	"packages":  {"*.pkg", "*.mpkg", "*.dmg", "*.xip"},
	"documents": {"*.pdf", "*.doc", "*.docx", "*.xls", "*.xlsx", "*.ppt", "*.pptx", "*.pages", "*.numbers", "*.key", "*.rtf"},
	"text":      {"*.md", "*.markdown", "*.txt", "*.rst", "*.adoc", "*.org", "*.tex", "*.csv", "*.tsv", "*.log", "readme", "license"},
	"config": {"*.toml", "*.yaml", "*.yml", "*.json", "*.jsonc", "*.ini", "*.conf", "*.cfg", "*.config", "*.plist", "*.xml",
		"*.properties", "*.lock", "*.env", ".env*", ".git*", ".*rc", ".*ignore", ".editorconfig", ".*profile", "go.mod", "go.sum",
		"makefile", "dockerfile", "*.service", "caddyfile"},
	"code": {"*.go", "*.py", "*.js", "*.mjs", "*.cjs", "*.jsx", "*.ts", "*.tsx", "*.rs", "*.c", "*.h", "*.cc", "*.cpp", "*.hpp",
		"*.m", "*.mm", "*.swift", "*.java", "*.kt", "*.kts", "*.scala", "*.sbt", "*.cs", "*.rb", "*.php", "*.lua", "*.pl", "*.r",
		"*.hs", "*.ex", "*.exs", "*.erl", "*.clj", "*.zig", "*.gd", "*.gdshader", "*.sql", "*.sh", "*.bash", "*.zsh", "*.fish", "*.ps1", "*.html",
		"*.css", "*.scss", "*.vue", "*.svelte", "*.proto", "*.ipynb", "*.asm", "*.s"},
	"binaries": {"*.exe", "*.dll", "*.dylib", "*.so", "*.so.*", "*.o", "*.a", "*.bin", "*.img",
		"*.wasm", "*.class", "*.pyc"},
}

// kindOf is the first kind that has the name.
func (c config) kindOf(name string) string {
	for _, k := range c.kindOrder {
		if matches(c.Kinds[k], name) {
			return k
		}
	}
	return ""
}

// kindColor is the color of the first kind that has the name: the user's own kinds in alphabetical
// order, then the built-in ones. The config comes before the code for names like build.config.
func (c config) kindColor(name string) string {
	for _, k := range c.kindOrder {
		if c.Colors[k] != "" && matches(c.Kinds[k], name) {
			return c.Colors[k]
		}
	}
	return ""
}

func orderKinds(kinds map[string][]string) []string {
	builtin := []string{"config", "code", "text", "documents", "images", "video", "audio", "archives", "packages", "binaries"}
	var own []string
	for k := range kinds {
		if !slices.Contains(builtin, k) {
			own = append(own, k)
		}
	}
	slices.Sort(own)
	return append(own, builtin...)
}

var builtinActions = []rule{
	{Kind: []string{"archives"}, Actions: []action{
		{Name: "Extract to the other panel", Run: "@extract"}, // a new directory per archive
	}},
	{Match: []string{"*.pkg", "*.mpkg", "*.xip"}, Actions: []action{{Name: "Browse the package", Run: "@browse"}}},
	{Match: []string{"*.pkg"}, Actions: []action{
		{Name: "Check the signature", Run: "pkgutil --check-signature", Wait: true},
	}},
	{Kind: []string{"images", "video", "audio"}, Actions: []action{
		{Name: "Properties", Run: "mdls", Wait: true},
	}},
	{Match: []string{"*"}, Actions: []action{
		{Name: "Quick Look", Run: "!qlmanage -p {} >/dev/null 2>&1"},
		{Name: "Reveal in Finder", Run: "!open -R"},
		{Name: "File type", Run: "file --", Wait: true},
		{Name: "Compress", Run: "@compress"},
		{Name: "Permissions", Run: "@chmod"},
	}},
}

func matches(patterns []string, name string) bool {
	name = strings.ToLower(name)
	return slices.ContainsFunc(patterns, func(p string) bool {
		ok, _ := filepath.Match(strings.ToLower(p), name)
		return ok
	})
}

// applies reports whether the rule covers a file name. Kinds are about files, not directories.
func (c config) applies(r rule, name string, dir bool) bool {
	return matches(r.Match, name) ||
		!dir && slices.ContainsFunc(r.Kind, func(k string) bool { return matches(c.Kinds[k], name) })
}

// actionsFor lists the actions that suit every one of the entries, the user's first. An action
// hides later ones with the same name.
func (c config) actionsFor(es []entry) []action {
	var out []action
	for _, r := range c.Files {
		if slices.ContainsFunc(es, func(e entry) bool { return !c.applies(r, e.name, e.dir) }) {
			continue
		}
		for _, a := range r.Actions {
			if !slices.ContainsFunc(out, func(b action) bool { return a.Name == b.Name }) {
				out = append(out, a)
			}
		}
	}
	return out
}

func (m *panel) targetEntries() []entry {
	var es []entry
	for _, e := range m.entries {
		if m.selected[e.name] {
			es = append(es, e)
		}
	}
	if e, ok := m.current(); ok && es == nil {
		es = []entry{e}
	}
	return es
}

// fileSet is what a program gets: real files, or members of an archive that are extracted first.
type fileSet struct {
	paths   []string
	arc     *archive
	members []string
	title   string // of the first one
}

func (m *panel) files(es []entry) fileSet {
	f := fileSet{arc: m.arc}
	for i, e := range es {
		member := e.name
		if m.arc != nil {
			member = m.arc.path(e.name)
		} else {
			f.paths = append(f.paths, filepath.Join(m.dir, e.name))
		}
		f.members = append(f.members, member)
		if i == 0 {
			f.title = member
			if m.arc != nil {
				f.title = m.arc.title + "/" + member
			}
		}
	}
	return f
}

func (f fileSet) get(ctx context.Context) ([]string, error) {
	if f.arc == nil {
		return f.paths, nil
	}
	var paths []string
	for _, p := range f.members {
		file, err := f.arc.extract(ctx, p)
		if err != nil {
			return nil, err
		}
		paths = append(paths, file)
	}
	return paths, nil
}

func (f fileSet) keep() {
	if f.arc != nil {
		f.arc.mu.Lock()
		f.arc.keep = true
		f.arc.mu.Unlock()
	}
}

func describeEntries(es []entry) string {
	if len(es) == 1 {
		return es[0].name
	}
	return fmt.Sprintf("%d items", len(es))
}

// peerDir is the directory of the other panel, for writing into it. A single panel asks for one.
// It runs in the background, so the caller gives the panel's directory.
func (m *panel) peerDir(here string) (string, error) {
	if m.start.single {
		dir, ok, err := m.a.input("To which directory?", here)
		if err != nil {
			return "", err
		}
		if !ok {
			return "", errCancelled
		}
		if !filepath.IsAbs(dir) && !strings.HasPrefix(dir, "~") {
			dir = filepath.Join(here, dir)
		}
		if dir, err = absPath(dir); err != nil {
			return "", err
		}
		if fi, err := os.Stat(dir); err != nil {
			return "", err
		} else if !fi.IsDir() {
			return "", fmt.Errorf("%s is not a directory", dir)
		}
		return dir, nil
	}
	peer, err := call(m.a.session, otherRole(m.role), request{Op: "state"})
	if err == nil && peer.Archive {
		err = errors.New("the other panel is in an archive: this needs a directory there")
	}
	return peer.Dir, err
}

// menu offers the actions for the selected files, or for the one under the cursor.
func (m *panel) menu(es []entry) tea.Cmd {
	if es == nil {
		return nil
	}
	if m.arc != nil && slices.ContainsFunc(es, func(e entry) bool { return e.dir }) {
		m.fail(errors.New("no actions for directories in an archive: F5 copies them out"))
		return nil
	}
	files := m.files(es)
	acts := m.cfg.actionsFor(es)
	if len(es) == 1 && !es[0].dir {
		// "Open" goes first, unless Enter itself leads to this menu.
		open := m.cfg.lookup(es[0].name, func(r rule) string { return r.Open })
		if open == "@browse" {
			acts = append(acts, action{Name: "Open in the default application", Run: "!open"})
		}
		if open == "@menu" {
			open = "!open"
		}
		acts = slices.Insert(acts, 0, action{Name: "Open", Run: open})
	}
	if m.arc != nil {
		acts = slices.DeleteFunc(acts, func(a action) bool { return a.Run == "@compress" || a.Run == "@chmod" })
	}
	dir, cfg := m.dir, m.cfg
	return m.background("", func(ctx context.Context) statusMsg {
		i, err := m.a.pickAction(describeEntries(es), acts)
		if err != nil || i < 0 {
			return statusMsg{err: err}
		}
		st := m.run(ctx, cfg, acts[i].Run, acts[i].Wait, dir, files)
		m.notifyPeer()
		if st.err == nil && st.text == "" && st.arc == nil {
			st.text = acts[i].Name + ": done"
		}
		return st
	})
}

// run executes a configured command line: a page (@), a program without a terminal (!), or a
// program over the session. It blocks, so it belongs in background; cfg is a copy for that reason.
func (m *panel) run(ctx context.Context, cfg config, command string, wait bool, dir string, files fileSet) statusMsg {
	paths, err := files.get(ctx)
	if err != nil {
		return statusMsg{err: err}
	}
	if command == "@browse" {
		a, err := openArchive(ctx, paths[0], files.title, cfg.bigArchive)
		if err != nil {
			return statusMsg{err: err}
		}
		a.parent, a.member = files.arc, files.members[0]
		return statusMsg{arc: a}
	}
	if command == "@extract" {
		dst, err := m.peerDir(dir)
		if err == nil {
			m.send(progressMsg("Unpacking (Esc cancels)"))
			err = extractAll(ctx, paths, dst, m.bytes("Unpacking"))
		}
		return statusMsg{err: err}
	}
	if command == "@compress" {
		return m.compress(ctx, dir, paths)
	}
	if command == "@chmod" {
		return m.chmod(ctx, paths)
	}
	if page, ok := strings.CutPrefix(command, "@"); ok {
		if page != "image" && page != "markdown" && page != "html" {
			return statusMsg{err: fmt.Errorf("unknown viewer @%s", page)}
		}
		if m.a.inOverlay { // the place for the page is taken by this panel
			m.send(previewReqMsg(request{Op: "preview", Dir: paths[0], Title: files.title, local: true,
				Cmd: cfg.lookup(filepath.Base(paths[0]), func(r rule) string { return r.Preview })}))
			return statusMsg{}
		}
		return statusMsg{err: m.a.overlay(false, "--"+page+"="+paths[0])}
	}
	other := dir
	if strings.Contains(command, "AGFM_OTHER") {
		if other, err = m.peerDir(dir); err != nil {
			return statusMsg{err: err}
		}
	}
	gui, detached := strings.CutPrefix(command, "!")
	if wait && !detached { // agterm's own --wait does not work together with --block
		if !strings.Contains(gui, "{}") {
			gui += " {}"
		}
		gui += `; printf '\n[Enter]'; read -r _`
	}
	args := shellArgs(gui, other, paths...)
	if detached {
		files.keep() // the application goes on reading after the command returns
		cmd := exec.CommandContext(ctx, args[0], args[1:]...)
		cmd.Dir = dir
		var out limited
		cmd.Stdout, cmd.Stderr = &out, &out
		if err := runQuiet(cmd, true); err != nil {
			if ctx.Err() != nil {
				return statusMsg{text: "cancelled"}
			}
			return statusMsg{err: fmt.Errorf("%s (%w)", strings.TrimSpace(out.String()), err)}
		}
		return statusMsg{}
	}
	if m.a.inOverlay { // no second overlay: give the program this terminal
		if err := m.prog.ReleaseTerminal(); err != nil {
			return statusMsg{err: err}
		}
		cmd := exec.Command(args[0], args[1:]...)
		cmd.Dir, cmd.Stdin, cmd.Stdout, cmd.Stderr = dir, os.Stdin, os.Stdout, os.Stderr
		err := cmd.Run()
		return statusMsg{err: errors.Join(err, m.prog.RestoreTerminal())}
	}
	line := make([]string, len(args))
	for i, a := range args {
		line[i] = shQuote(a)
	}
	return statusMsg{err: m.a.overlay(true, strings.Join(line, " "), "--cwd", dir)}
}

// pickAction returns the index of the chosen action, -1 when the user cancels.
func (a agterm) pickAction(title string, acts []action) (int, error) {
	type item struct {
		ID    string `json:"id"`
		Label string `json:"label"`
	}
	items := make([]item, len(acts))
	for i, act := range acts {
		items[i] = item{fmt.Sprint(i), act.Name}
	}
	b, err := json.Marshal(items)
	if err != nil {
		return -1, err
	}
	args := []string{"pick", "open", "--prompt=" + clean(title)}
	if a.window != "" {
		args = append(args, "--window", a.window)
	}
	r, err := a.dialog(string(b), args...)
	if err != nil || r.Result != "picked" {
		return -1, err
	}
	for i := range items {
		if items[i].ID == r.ID {
			return i, nil
		}
	}
	return -1, fmt.Errorf("unexpected choice %q", r.ID)
}
