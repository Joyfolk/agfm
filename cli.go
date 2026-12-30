package main

import (
	_ "embed"
	"encoding/json"
	"errors"
	"flag"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"time"
)

//go:embed config.md
var configText string

//go:embed agents.md
var agentsText string

var version = "dev" // set by make dist

//go:embed pick.md
var pickText string

// errUserCancelled makes the exit code 3.
var errUserCancelled = errors.New("cancelled")

type usageError struct{ error }

const usageText = `agfm: a two-panel file manager in an agterm split.

  agfm [open] [LEFT [RIGHT]]   open it in a new session; prints the session id
  agfm COMMAND [ARGS]          show, select and preview files in an open one, see: agfm help commands
  agfm pick [START]            ask the user to choose files, print them; see: agfm help pick
  agfm list                    open panels
  agfm config [SUBCOMMAND]     settings, see: agfm help config
  agfm help [TOPIC]            topics: keys, commands, pick, config, agents

A path may be a directory, a file (the cursor goes on it) or lead into an archive: a.zip/dir.

Options of open:
  --here               in the current pane instead of a new session
  --single             one panel, no split; Tab adds the second one
  --overlay            one panel over the current session, or over --session ID; --size PERCENT
  --preview            the right panel shows the file under the cursor
  --no-select          open in the background
  --name NAME, --workspace ID, --workspace-name NAME, --parent SESSION, --window ID
                       as in "agtermctl session new"
`

func commandsHelp() string {
	var b strings.Builder
	b.WriteString(`Commands for an open agfm:

`)
	for _, c := range commands {
		fmt.Fprintf(&b, "  %-26s %s\n", strings.TrimSpace(c.name+" "+c.args), c.help)
	}
	b.WriteString(`
Options:
  --session ID     agterm session, a prefix is enough. Default: the current session if agfm runs
                   there, else the only open agfm.
  --panel P        active (default), other, left, right or overlay
  --json           print JSON: {ok, error, state}
  --               ends the options, for names that start with "-"

These commands only change what the user sees. Copying, moving, deleting, renaming, opening files,
running actions and changing settings are for the user, in the panel.

Exit codes: 0 done, 1 error, 2 wrong usage.
`)
	return b.String()
}

func helpTopic(topic string) (string, error) {
	switch topic {
	case "":
		return usageText, nil
	case "keys":
		return helpText, nil
	case "commands":
		return commandsHelp(), nil
	case "pick":
		return pickText, nil
	case "config", "settings":
		return configText + "\n## Template\n\n```toml\n" + defaultConfig + "```\n", nil
	case "agents":
		return agentsText + "\n" + commandsHelp() + "\n" + pickText, nil
	}
	if c := findCommand(topic); c != nil {
		return fmt.Sprintf("agfm %s\n  %s\n", strings.TrimSpace(c.name+" "+c.args), c.help), nil
	}
	return "", usageError{fmt.Errorf("no help topic %q; topics: keys, commands, pick, config, agents", topic)}
}

// parseArgs lets options stand after arguments too; everything after -- is an argument.
func parseArgs(fs *flag.FlagSet, args []string) ([]string, error) {
	fs.SetOutput(io.Discard)
	var tail []string
	if i := slices.Index(args, "--"); i >= 0 {
		args, tail = args[:i], args[i+1:]
	}
	var pos []string
	for {
		if err := fs.Parse(args); err != nil {
			if errors.Is(err, flag.ErrHelp) {
				return nil, err
			}
			return nil, usageError{err}
		}
		if fs.NArg() == 0 {
			return append(pos, tail...), nil
		}
		pos, args = append(pos, fs.Arg(0)), fs.Args()[1:]
	}
}

func runCLI(args []string) error {
	name := ""
	if len(args) > 0 {
		name = args[0]
	}
	switch name {
	case "-h", "--help", "help":
		topic := ""
		if len(args) > 1 {
			topic = args[1]
		}
		text, err := helpTopic(topic)
		fmt.Print(text)
		return err
	case "config":
		return configCommand(args[1:])
	case "list":
		return listCommand(args[1:])
	case "pick":
		return pickCommand(args[1:])
	case "version", "--version":
		fmt.Println("agfm", version)
		return nil
	case "open":
		return openCommand(args[1:])
	}
	if c := findCommand(name); c != nil {
		return controlCommand(c, args[1:])
	}
	// A word that is no path is a mistyped command, not a directory to open.
	if name != "" && !strings.HasPrefix(name, "-") && !strings.ContainsAny(name, "/.~") {
		if _, err := os.Lstat(name); err != nil {
			return usageError{fmt.Errorf("no command or path %q; see: agfm help", name)}
		}
	}
	return openCommand(args)
}

func openCommand(args []string) error {
	fs := flag.NewFlagSet("open", flag.ContinueOnError)
	here := fs.Bool("here", false, "")
	single := fs.Bool("single", false, "")
	overlay := fs.Bool("overlay", false, "")
	session := fs.String("session", "", "")
	size := fs.Int("size", 85, "")
	preview := fs.Bool("preview", false, "")
	noSelect := fs.Bool("no-select", false, "")
	asJSON := fs.Bool("json", false, "")
	pass := map[string]*string{}
	for _, f := range []string{"name", "workspace", "workspace-name", "parent", "window"} {
		pass[f] = fs.String(f, "", "")
	}
	paths, err := parseArgs(fs, args)
	if errors.Is(err, flag.ErrHelp) {
		fmt.Print(usageText)
		return nil
	}
	if err != nil {
		return err
	}
	if len(paths) > 2 {
		return usageError{errors.New("at most two paths")}
	}
	if len(paths) == 0 {
		paths = []string{"."}
		if p := os.Getenv("AGT_SESSION_PWD"); p != "" {
			paths[0] = p // started from keymap.conf
		}
	}
	if len(paths) == 1 {
		dir := paths[0]
		if fi, err := os.Stat(dir); err != nil || !fi.IsDir() {
			dir = nearestDir(dir)
		}
		paths = append(paths, dir)
	}
	for i, p := range paths {
		if paths[i], err = absPath(p); err != nil {
			return err
		}
		if _, err := os.Stat(paths[i]); err != nil && !leadsIntoFile(paths[i]) {
			return err
		}
	}
	opt := panelOptions{role: "left", at: paths[0], other: paths[1], single: *single, preview: *preview && !*single}
	if *overlay {
		a := newAgterm()
		if a.session = *session; a.session == "" {
			a.session = currentSession()
		}
		if a.session == "" || *size < 1 || *size > 100 {
			return usageError{errors.New("--overlay needs an agterm session and --size 1 to 100")}
		}
		if err := a.openOverlay(*size, "--role", "overlay", "--at="+opt.at); err != nil {
			return err
		}
		return waitPanels(a.session, *asJSON, "overlay")
	}
	if *here {
		return runPanel(opt)
	}
	self, err := os.Executable()
	if err != nil {
		return err
	}
	line := fmt.Sprintf("%s panel --role left --at=%s --other=%s", shQuote(self), shQuote(opt.at), shQuote(opt.other))
	if opt.single {
		line += " --single"
	}
	if opt.preview {
		line += " --preview"
	}
	a := newAgterm()
	argv := []string{"session", "new", "--cwd", nearestDir(paths[0]), "--command", line}
	if *noSelect {
		argv = append(argv, "--no-select")
	}
	if *pass["name"] == "" {
		*pass["name"] = "agfm"
	}
	for f, v := range pass {
		if *v != "" {
			argv = append(argv, "--"+f, *v)
		}
	}
	if a.session != "" && *pass["workspace"]+*pass["workspace-name"]+*pass["parent"]+*pass["window"] == "" {
		argv = append(argv, "--after", a.session)
	}
	id, err := a.ctl("", argv...)
	if err != nil {
		return err
	}
	if *single {
		return waitPanels(id, *asJSON, "left")
	}
	return waitPanels(id, *asJSON, "left", "right")
}

// waitPanels returns when the panels answer, so the next command finds them.
func waitPanels(id string, asJSON bool, roles ...string) error {
	start, limit := time.Now(), 8*time.Second
	fault := ""
	missing := func(role string) bool {
		r, err := call(id, role, request{Op: "state"})
		if err == nil && !r.Ready {
			limit = time.Minute // it opens an archive
		}
		if r.Fault != "" {
			fault = r.Fault
		}
		return err != nil || !r.Ready
	}
	for ; slices.ContainsFunc(roles, missing); time.Sleep(50 * time.Millisecond) {
		if time.Since(start) > limit {
			return fmt.Errorf("session %s is open, but its panels do not answer", id)
		}
	}
	if fault != "" {
		return fmt.Errorf("session %s is open, but not at the given path: %s", id, fault)
	}
	if asJSON {
		return printJSON(map[string]any{"ok": true, "session": id})
	}
	fmt.Println(id)
	return nil
}

func printJSON(v any) error {
	e := json.NewEncoder(os.Stdout)
	e.SetEscapeHTML(false)
	e.SetIndent("", "  ")
	return e.Encode(v)
}

// openPanels finds the sockets of living panels.
func openPanels() ([]panelState, error) {
	dir, err := cacheDir()
	if err != nil {
		return nil, err
	}
	files, err := os.ReadDir(dir)
	if err != nil {
		return nil, err
	}
	var out []panelState
	for _, f := range files {
		session, r, ok := cutLast(f.Name(), "-")
		role := map[string]string{"l": "left", "r": "right", "o": "overlay"}[r]
		if !ok || role == "" || f.Type()&os.ModeSocket == 0 {
			continue
		}
		rep, err := call(session, role, request{Op: "do", Cmd: "state"})
		if errors.Is(err, errNoPanel) {
			removeStale(filepath.Join(dir, f.Name()))
		}
		if err == nil && rep.State != nil {
			out = append(out, *rep.State)
		}
	}
	placePanels(out)
	return out, nil
}

func cutLast(s, sep string) (before, after string, ok bool) {
	i := strings.LastIndex(s, sep)
	if i < 0 {
		return s, "", false
	}
	return s[:i], s[i+len(sep):], true
}

// placePanels asks agterm where the panes are now and which has the keyboard.
func placePanels(ps []panelState) {
	trees := map[string]map[string]surface{}
	for i := range ps {
		p := &ps[i]
		if p.Role == "overlay" { // it has no pane id, and the panes under it are not active
			p.Side, p.Active = "overlay", true
			continue
		}
		if trees[p.Window] == nil {
			a := newAgterm()
			a.window = p.Window
			trees[p.Window], _ = a.surfaces() // without it the roles below serve
		}
		s, ok := trees[p.Window][p.PaneID]
		if !ok {
			s = surface{Kind: p.Role, Active: p.Role == "left"}
		}
		p.Side, p.Active = s.Kind, s.Active
	}
}

func listCommand(args []string) error {
	fs := flag.NewFlagSet("list", flag.ContinueOnError)
	asJSON := fs.Bool("json", false, "")
	if _, err := parseArgs(fs, args); err != nil {
		return err
	}
	ps, err := openPanels()
	if err != nil {
		return err
	}
	if *asJSON {
		if ps == nil {
			ps = []panelState{}
		}
		return printJSON(ps)
	}
	for _, p := range ps {
		mark := " "
		if p.Active {
			mark = "*"
		}
		fmt.Printf("%s %s %-5s %s\n", p.Session, mark, p.Side, clean(p.Path))
	}
	return nil
}

// choosePanel finds the panel a command is for.
func choosePanel(ps []panelState, session, panel string) (*panelState, error) {
	sessions := map[string]bool{}
	current := os.Getenv("AGTERM_SESSION_ID")
	for _, p := range ps {
		sessions[p.Session] = true
	}
	if session == "" {
		if sessions[current] {
			session = current
		} else if len(sessions) > 1 {
			return nil, errors.New("several agfm are open, give --session; see: agfm list")
		}
	}
	var match []panelState
	for _, p := range ps {
		if strings.HasPrefix(strings.ToLower(p.Session), strings.ToLower(session)) {
			match = append(match, p)
		}
	}
	if len(match) == 0 {
		return nil, errors.New("no open agfm; start one with: agfm open")
	}
	for _, p := range match {
		if p.Session != match[0].Session {
			return nil, fmt.Errorf("session prefix %q is ambiguous", session)
		}
	}
	i := slices.IndexFunc(match, func(p panelState) bool {
		switch panel {
		case "active":
			return p.Active
		case "other":
			return !p.Active
		}
		return p.Side == panel
	})
	if i < 0 && panel == "active" && len(match) == 1 {
		i = 0
	}
	if i < 0 {
		return nil, fmt.Errorf("no %s panel in this session", panel)
	}
	return &match[i], nil
}

func controlCommand(c *command, args []string) error {
	fs := flag.NewFlagSet(c.name, flag.ContinueOnError)
	session := fs.String("session", "", "")
	panel := fs.String("panel", "active", "")
	asJSON := fs.Bool("json", false, "")
	rest, err := parseArgs(fs, args)
	if errors.Is(err, flag.ErrHelp) {
		text, _ := helpTopic(c.name)
		fmt.Print(text)
		return nil
	}
	if err != nil {
		return err
	}
	if err := c.check(rest); err != nil {
		return usageError{err}
	}
	if !slices.Contains([]string{"active", "other", "left", "right", "overlay"}, *panel) {
		return usageError{fmt.Errorf("--panel %s: need active, other, left, right or overlay", *panel)}
	}
	if c.name == "cd" {
		if rest[0], err = absPath(rest[0]); err != nil {
			return err
		}
	}
	ps, err := openPanels()
	if err != nil {
		return err
	}
	p, err := choosePanel(ps, *session, *panel)
	if err != nil {
		return err
	}
	r, err := call(p.Session, p.Role, request{Op: "do", Cmd: c.name, Args: rest})
	if r.State != nil {
		now := []panelState{*r.State}
		placePanels(now)
		r.State = &now[0]
	}
	if *asJSON {
		out := map[string]any{"ok": err == nil, "state": r.State}
		if err != nil {
			out["error"] = err.Error()
		}
		if perr := printJSON(out); perr != nil || err == nil {
			return perr
		}
		return silentError{err}
	}
	if err == nil && c.name == "state" {
		printState(r.State)
	}
	return err
}

// silentError only sets the exit code; the JSON has the message.
type silentError struct{ error }

func printState(s *panelState) {
	fmt.Printf("session  %s\npanel    %s\npath     %s\ncursor   %s\nbusy     %v\n", s.Session, s.Side, clean(s.Path), clean(s.Cursor), s.Busy)
	for _, n := range s.Selected {
		fmt.Printf("selected %s\n", clean(n))
	}
	if s.Status != "" {
		fmt.Printf("status   %s\n", s.Status)
	}
}

func configCommand(args []string) error {
	sub := ""
	if len(args) > 0 {
		sub = args[0]
	}
	switch {
	case sub == "" || sub == "path":
		p, err := ensureConfig()
		fmt.Println(p)
		return err
	case sub == "check" && len(args) <= 2:
		p := configPath()
		if len(args) == 2 {
			p = args[1]
		}
		b, err := os.ReadFile(p)
		if errors.Is(err, os.ErrNotExist) && len(args) == 1 {
			fmt.Println("no config file, the defaults are in use")
			return nil
		}
		if err != nil {
			return err
		}
		if _, err := parseConfig(string(b)); err != nil {
			return err
		}
		fmt.Println("ok:", clean(p))
		return nil
	case sub == "explain" && len(args) == 2:
		c, _, err := loadConfig()
		if err != nil {
			return err
		}
		fmt.Print(c.explain(filepath.Base(args[1])))
		return nil
	case sub == "template":
		fmt.Print(defaultConfig)
		return nil
	case sub == "help" || sub == "--help" || sub == "-h":
		text, _ := helpTopic("config")
		fmt.Print(text)
		return nil
	}
	return usageError{errors.New("usage: agfm config [path | check [FILE] | explain NAME | template]")}
}

// explain shows what the settings give for a file name.
func (c config) explain(name string) string {
	var b strings.Builder
	line := func(k, v string) { fmt.Fprintf(&b, "%-8s %s\n", k, v) }
	get := func(f func(rule) string) string { return c.lookup(name, f) }
	line("kind", c.kindOf(name))
	color := get(func(r rule) string { return r.Color })
	if color == "" {
		color = c.kindColor(name)
	}
	line("color", color)
	line("open", get(func(r rule) string { return r.Open }))
	line("view", get(func(r rule) string { return r.View }))
	line("edit", get(func(r rule) string { return r.Edit }))
	line("preview", get(func(r rule) string { return r.Preview }))
	for _, a := range c.actionsFor([]entry{{name: name}}) {
		line("action", a.Name+": "+a.Run)
	}
	return b.String()
}
