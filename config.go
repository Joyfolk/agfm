package main

import (
	"cmp"
	_ "embed"
	"encoding/json"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"time"

	"github.com/BurntSushi/toml"
)

// config is ~/.config/agfm/config.toml, written by the user and only read here.
// What the panel's own dialogs change lives in view.json, see viewState.
type config struct {
	Shell      string `toml:"shell"`
	BigArchive string `toml:"big_archive"`
	bigArchive int64
	TimeFormat string              `toml:"time_format"`
	Colors     map[string]string   `toml:"colors"`
	Kinds      map[string][]string `toml:"kinds"`
	Files      []rule              `toml:"files"`

	kindOrder []string
}

// rule sets programs and a color for file names. For each field the first matching rule that sets it wins.
type rule struct {
	Match   []string `toml:"match"`
	Kind    []string `toml:"kind"`
	View    string   `toml:"view"`
	Edit    string   `toml:"edit"`
	Open    string   `toml:"open"`
	Preview string   `toml:"preview"`
	Color   string   `toml:"color"`
	Actions []action `toml:"actions"`
}

//go:embed config.default.toml
var defaultConfig string

var defaultColors = map[string]string{
	"dir": "4", "link": "6", "exec": "2", "selected": "11", "error": "1", "key": "4",
	"header": "", "cursor": "", // empty: reverse video
	// Kinds of files.
	"images": "5", "video": "5", "audio": "5", "documents": "3", "text": "3", "code": "14", "config": "109",
	"archives": "1", "packages": "1", "binaries": "2",
}

var colorRE = regexp.MustCompile(`^(#[0-9a-fA-F]{6}|[0-9]|[1-9][0-9]|1[0-9][0-9]|2[0-4][0-9]|25[0-5])$`)

func configPath() string {
	dir := os.Getenv("XDG_CONFIG_HOME")
	if dir == "" {
		home, _ := os.UserHomeDir()
		dir = filepath.Join(home, ".config")
	}
	return filepath.Join(dir, "agfm", "config.toml")
}

func builtinConfig() config {
	pager, preview := "less -R --", ""
	if found("bat") {
		pager = "bat --paging=always --theme=ansi --style=numbers --"
		preview = "bat --color=always --paging=never --theme=ansi --style=plain --"
	}
	ed := cmp.Or(os.Getenv("VISUAL"), os.Getenv("EDITOR"))
	if ed == "" && found("nvim") {
		ed = "nvim"
	}
	return config{
		Shell:      cmp.Or(os.Getenv("SHELL"), "/bin/zsh"),
		TimeFormat: "02 Jan 15:04",
		bigArchive: 200 << 20,
		Colors:     defaultColors,
		Kinds:      defaultKinds,
		kindOrder:  orderKinds(defaultKinds),
		Files: append(slices.Clone(builtinActions), []rule{
			{Match: []string{"*.png", "*.jpg", "*.jpeg", "*.gif", "*.webp"}, View: "@image"},
			{Match: []string{"*.md", "*.markdown"}, View: "@markdown"},
			{Kind: []string{"images", "video", "documents"}, View: "!qlmanage -p {} >/dev/null 2>&1", Preview: "@picture"},
			{Match: []string{"*.tar.*"}, View: "tar -tvf {} | less", Preview: "@archive", Open: "@browse"},
			{Match: []string{"*.gz"}, View: "gzip -dc {} | less", Open: "gzip -dc {} | less", Preview: "gzip -dc {} | head -c 200000"},
			{Match: []string{"*.bz2"}, View: "bzip2 -dc {} | less", Open: "bzip2 -dc {} | less", Preview: "bzip2 -dc {} | head -c 200000"},
			{Kind: []string{"archives"}, View: "tar -tvf {} | less", Preview: "@archive", Open: "@browse"},
			{Match: []string{"*.pkg", "*.mpkg"}, View: "pkgutil --payload-files {} | less", Preview: "pkgutil --payload-files"},
			{Match: []string{"*.dmg"}, View: "hdiutil imageinfo {} | less", Preview: "hdiutil imageinfo"},
			{Match: []string{"*"}, View: pager, Edit: cmp.Or(ed, "vim"), Open: "!open", Preview: preview},
		}...),
	}
}

// parseConfig lays the user's settings over the built-in ones.
func parseConfig(text string) (config, error) {
	c := builtinConfig()
	var u config
	md, err := toml.Decode(text, &u)
	if err != nil {
		return c, err
	}
	if un := md.Undecoded(); len(un) > 0 {
		return c, fmt.Errorf("unknown setting %q", un[0].String())
	}
	colors := map[string]string{}
	for k, v := range defaultColors {
		colors[k] = v
	}
	for k, v := range u.Colors {
		_, known := defaultColors[k]
		if _, kind := u.Kinds[k]; !known && !kind {
			return c, fmt.Errorf("unknown color name %q", k)
		}
		if v != "" && !colorRE.MatchString(v) {
			return c, fmt.Errorf("color %s = %q: need 0-255 or #rrggbb", k, v)
		}
		colors[k] = v
	}
	kinds := map[string][]string{}
	for k, v := range defaultKinds {
		kinds[k] = v
	}
	for k, v := range u.Kinds {
		for _, p := range v {
			if _, err := filepath.Match(p, ""); err != nil {
				return c, fmt.Errorf("kind %s: bad pattern %q", k, p)
			}
		}
		kinds[k] = v
	}
	for i, r := range u.Files {
		if len(r.Match)+len(r.Kind) == 0 {
			return c, fmt.Errorf("files rule %d has neither match nor kind", i+1)
		}
		for _, k := range r.Kind {
			if _, ok := kinds[k]; !ok {
				return c, fmt.Errorf("files rule %d: unknown kind %q", i+1, k)
			}
		}
		for _, a := range r.Actions {
			if a.Name == "" || a.Run == "" {
				return c, fmt.Errorf("files rule %d: an action needs name and run", i+1)
			}
		}
		for _, p := range r.Match {
			if _, err := filepath.Match(p, ""); err != nil {
				return c, fmt.Errorf("files rule %d: bad pattern %q", i+1, p)
			}
		}
		if strings.HasPrefix(r.Preview, "@") && !ownPreview(r.Preview) {
			return c, fmt.Errorf("files rule %d: unknown preview %s", i+1, r.Preview)
		}
		if r.Color != "" && !colorRE.MatchString(r.Color) {
			return c, fmt.Errorf("files rule %d: color %q: need 0-255 or #rrggbb", i+1, r.Color)
		}
	}
	c.Shell = cmp.Or(u.Shell, c.Shell)
	c.TimeFormat = cmp.Or(u.TimeFormat, c.TimeFormat)
	if u.BigArchive != "" {
		n, err := parseSize(u.BigArchive)
		if err != nil {
			return c, fmt.Errorf("big_archive: %w", err)
		}
		c.bigArchive = n
	}
	c.Colors = colors
	c.Kinds, c.kindOrder = kinds, orderKinds(kinds)
	c.Files = append(slices.Clone(u.Files), c.Files...)
	return c, nil
}

// parseSize reads "500K", "200M", "1.5G" or plain bytes.
func parseSize(s string) (int64, error) {
	num, unit := s, 1.0
	if i := strings.IndexAny(strings.ToUpper(s), "KMGT"); i == len(s)-1 && i > 0 {
		num = s[:i]
		unit = float64(int64(1) << (10 * (1 + strings.IndexByte("KMGT", strings.ToUpper(s)[i]))))
	}
	f, err := strconv.ParseFloat(strings.TrimSpace(num), 64)
	if err != nil || !(f >= 0 && f*unit < 1<<60) {
		return 0, fmt.Errorf("%q is not a size like 200M", s)
	}
	return int64(f * unit), nil
}

// loadConfig returns usable settings even with an error.
func loadConfig() (config, time.Time, error) {
	fi, err := os.Stat(configPath())
	if err != nil {
		return builtinConfig(), time.Time{}, nil // no file is fine
	}
	b, err := os.ReadFile(configPath())
	if err != nil {
		return builtinConfig(), fi.ModTime(), err
	}
	c, err := parseConfig(string(b))
	if err != nil {
		err = fmt.Errorf("config.toml: %w", err)
	}
	return c, fi.ModTime(), err
}

// lookup returns the first non-empty field among the rules that match name.
func (c config) lookup(name string, field func(rule) string) string {
	for _, r := range c.Files {
		if v := field(r); v != "" && c.applies(r, name, false) {
			return v
		}
	}
	return ""
}

// searchPath adds the usual tool directories: a process started by a GUI application lacks them.
func searchPath() string {
	home, _ := os.UserHomeDir()
	return os.Getenv("PATH") + ":/opt/homebrew/bin:/usr/local/bin:" + filepath.Join(home, ".local", "bin")
}

func found(tool string) bool {
	for _, d := range filepath.SplitList(searchPath()) {
		if _, err := exec.LookPath(filepath.Join(d, tool)); err == nil {
			return true
		}
	}
	return false
}

// shellArgs builds an argv that runs a configured command line on paths. The paths are arguments of
// the shell, never a part of its code. {} marks their place; without {} they go last. The command
// finds the directory of the other panel in $AGFM_OTHER.
func shellArgs(command, other string, paths ...string) []string {
	if strings.Contains(command, "{}") {
		command = strings.ReplaceAll(command, "{}", `"$@"`)
	} else {
		command += ` "$@"`
	}
	return append([]string{"/usr/bin/env", "PATH=" + searchPath(), "AGFM_OTHER=" + other, "/bin/sh", "-c", command, "agfm"}, paths...)
}

// viewState is what the panel's dialogs change. Both panels share the file.
type viewState struct {
	Columns   []string `json:"columns"`
	Hidden    bool     `json:"hidden"`
	DirsFirst bool     `json:"dirs_first"`
	Hints     bool     `json:"hints"`
	Mouse     bool     `json:"mouse"`
	Sort      string   `json:"sort"` // a key of sorts, "-" in front reverses; each panel may differ until restart
}

func viewPath() (string, error) {
	d, err := os.UserConfigDir()
	if err != nil {
		return "", err
	}
	return filepath.Join(d, "agfm", "view.json"), nil
}

func loadView() viewState {
	v := viewState{Columns: []string{"size", "mtime"}, DirsFirst: true, Hints: true, Mouse: true, Sort: "name"}
	if p, err := viewPath(); err == nil {
		if b, err := os.ReadFile(p); err == nil {
			_ = json.Unmarshal(b, &v) // a broken file means defaults
		}
	}
	return v
}

func (v viewState) save() error {
	p, err := viewPath()
	if err != nil {
		return err
	}
	if err := os.MkdirAll(filepath.Dir(p), 0o700); err != nil {
		return err
	}
	b, err := json.MarshalIndent(v, "", "  ")
	if err != nil {
		return err
	}
	tmp := fmt.Sprintf("%s.%d", p, os.Getpid())
	if err := os.WriteFile(tmp, b, 0o600); err != nil {
		return err
	}
	return os.Rename(tmp, p)
}
