package main

import (
	"cmp"
	"context"
	_ "embed"
	"fmt"
	"os"
	"os/user"
	"path/filepath"
	"slices"
	"strconv"
	"strings"

	tea "github.com/charmbracelet/bubbletea"
	"github.com/charmbracelet/lipgloss"
	"github.com/charmbracelet/x/ansi"
)

//go:embed help.md
var helpText string

// Columns, in drawing order. When the panel is narrow the last ones go first.

type column struct {
	id, title string
	right     bool // aligned right
	text      func(m *panel, e entry) string
	width     func(m *panel) int
}

func fixed(n int) func(*panel) int { return func(*panel) int { return n } }

var columns = []column{
	{"ext", "Type", false, func(_ *panel, e entry) string {
		if e.dir {
			return ""
		}
		return strings.TrimPrefix(filepath.Ext(strings.TrimPrefix(e.name, ".")), ".")
	}, fixed(5)},
	{"size", "Size", true, func(_ *panel, e entry) string {
		switch {
		case e.link:
			return "link"
		case e.dir:
			return "dir"
		}
		return human(e.size)
	}, fixed(5)},
	{"mtime", "Modified", false, func(m *panel, e entry) string { return e.mtime.Format(m.cfg.TimeFormat) },
		func(m *panel) int { return max(8, ansi.StringWidth(m.dirTime.Format(m.cfg.TimeFormat))) }},
	{"perm", "Mode", false, func(_ *panel, e entry) string { return modeString(e) }, fixed(10)},
	{"owner", "Owner", false, func(m *panel, e entry) string {
		if m.arc != nil {
			return ""
		}
		return owner(e.uid)
	}, fixed(10)},
}

func modeString(e entry) string {
	t := "-"
	switch {
	case e.link:
		t = "l"
	case e.mode.IsDir():
		t = "d"
	case !e.mode.IsRegular():
		t = "?"
	}
	return t + e.mode.Perm().String()[1:]
}

var owners = map[uint32]string{} // used by the UI goroutine only

func owner(uid uint32) string {
	if n, ok := owners[uid]; ok {
		return n
	}
	n := strconv.Itoa(int(uid))
	if u, err := user.LookupId(n); err == nil {
		n = u.Username
	}
	owners[uid] = clean(n)
	return owners[uid]
}

// shown are the enabled columns that leave at least 20 cells for the name.
func (m *panel) shown() (cs []column, nameWidth int) {
	nameWidth = m.w - 1
	for _, c := range columns {
		if !slices.Contains(m.view.Columns, c.id) {
			continue
		}
		w := c.width(m) + 2
		if nameWidth-w < 20 {
			break
		}
		nameWidth -= w
		cs = append(cs, c)
	}
	return cs, nameWidth
}

func (m *panel) fields() tea.Cmd {
	v := m.view
	items := make([]choice, 0, len(columns)+4)
	for _, c := range columns {
		items = append(items, choice{c.id, "Column: " + c.title, slices.Contains(v.Columns, c.id)})
	}
	items = append(items, choice{"hidden", "Hidden files", v.Hidden},
		choice{"dirsfirst", "Directories first", v.DirsFirst}, choice{"hints", "Key bar", v.Hints},
		choice{"mouse", "Mouse (Shift selects text)", v.Mouse})
	return m.background("", func(context.Context) statusMsg {
		ids, ok, err := m.a.choose("Show in both panels", true, items)
		if err != nil || !ok {
			return statusMsg{err: err}
		}
		has := func(id string) bool { return slices.Contains(ids, id) }
		n := viewState{Columns: []string{}, Hidden: has("hidden"), DirsFirst: has("dirsfirst"), Hints: has("hints"), Mouse: has("mouse"), Sort: v.Sort}
		for _, c := range columns {
			if has(c.id) {
				n.Columns = append(n.Columns, c.id)
			}
		}
		return m.storeView(n)
	})
}

func (m *panel) saveView() tea.Cmd {
	v := m.view
	return m.background("", func(context.Context) statusMsg { return m.storeView(v) })
}

// storeView saves v and makes both panels read it.
func (m *panel) storeView(v viewState) statusMsg {
	if m.pick != nil { // only for this window
		return statusMsg{view: &v}
	}
	err := v.save()
	if err == nil {
		m.send(viewMsg{})
		m.tellPeer(request{Op: "view"})
	}
	return statusMsg{err: err}
}

// Sorting.

var sorts = []struct {
	id, label string
	cmp       func(a, b entry) int
}{
	{"name", "Name", byName},
	{"ext", "Type", func(a, b entry) int {
		return cmp.Compare(strings.ToLower(filepath.Ext(a.name)), strings.ToLower(filepath.Ext(b.name)))
	}},
	{"size", "Size, largest first", func(a, b entry) int { return cmp.Compare(b.size, a.size) }},
	{"mtime", "Modified, newest first", func(a, b entry) int { return b.mtime.Compare(a.mtime) }},
}

func byName(a, b entry) int {
	return cmp.Or(cmp.Compare(strings.ToLower(a.name), strings.ToLower(b.name)), cmp.Compare(a.name, b.name))
}

func sortEntries(es []entry, dirsFirst bool, by string) {
	id, reverse := strings.CutPrefix(by, "-")
	compare := byName
	for _, s := range sorts {
		if s.id == id {
			compare = s.cmp
		}
	}
	slices.SortFunc(es, func(a, b entry) int {
		if dirsFirst && a.dir != b.dir {
			if a.dir {
				return -1
			}
			return 1
		}
		if id == "size" { // the size of a directory entry says nothing
			if a.dir {
				a.size = 0
			}
			if b.dir {
				b.size = 0
			}
		}
		c := compare(a, b)
		if reverse {
			c = -c
		}
		return cmp.Or(c, byName(a, b))
	})
}

func (m *panel) sorting() tea.Cmd {
	items := make([]choice, 0, 2*len(sorts))
	for _, s := range sorts {
		items = append(items, choice{s.id, s.label, m.view.Sort == s.id},
			choice{"-" + s.id, "  reversed", m.view.Sort == "-"+s.id})
	}
	return m.background("", func(context.Context) statusMsg {
		ids, ok, err := m.a.choose("Sort this panel by", false, items)
		if err != nil || !ok || len(ids) != 1 {
			return statusMsg{err: err}
		}
		m.send(sortMsg(ids[0]))
		return statusMsg{}
	})
}

// Drawing. Colors 0-15 come from the terminal theme.

type styles struct{ dir, link, exec, selected, err, key, header, cursor lipgloss.Style }

var dimStyle = lipgloss.NewStyle().Faint(true)

func newStyles(c map[string]string) styles {
	fg := func(k string) lipgloss.Style { return lipgloss.NewStyle().Foreground(lipgloss.Color(c[k])) }
	bar := func(k string) lipgloss.Style {
		if c[k] == "" {
			return lipgloss.NewStyle().Reverse(true)
		}
		return lipgloss.NewStyle().Background(lipgloss.Color(c[k]))
	}
	return styles{dir: fg("dir").Bold(true), link: fg("link"), exec: fg("exec"), selected: fg("selected").Bold(true),
		err: fg("error"), key: fg("key").Bold(true), header: bar("header").Bold(true), cursor: bar("cursor")}
}

func (m *panel) rows() int {
	n := m.h - 4 // path, column titles, line, info
	if m.view.Hints || m.pick != nil {
		n--
	}
	if m.pick != nil {
		n--
	}
	return max(1, n)
}

func (m *panel) View() string {
	if m.w < 10 || m.h < 6 {
		return ""
	}
	if m.pv != nil {
		return m.previewView()
	}
	rows := m.rows()
	m.top = max(0, min(m.top, m.cursor, len(m.entries)-1))
	m.top = max(m.top, m.cursor-rows+1)

	cs, nameWidth := m.shown()
	lines := []string{}
	if m.pick != nil {
		what := map[string]string{"file": "files", "dir": "directories"}[m.pick.Type]
		if what == "" {
			what = "files or directories"
		}
		if m.pick.One {
			what = "one of the " + what
		}
		title := " Choose " + what
		if m.pick.Title != "" {
			title += ": " + m.pick.Title
		}
		lines = append(lines, m.st.selected.Render(fit(clean(title), m.w, false)))
	}
	lines = append(lines, m.header(m.title()), dimStyle.Render(m.titles(cs, nameWidth)))
	for i := m.top; i < m.top+rows; i++ {
		if i < len(m.entries) {
			lines = append(lines, m.row(m.entries[i], i == m.cursor, cs, nameWidth))
		} else {
			lines = append(lines, "")
		}
	}
	lines = append(lines, dimStyle.Render(strings.Repeat("─", m.w)), m.info())
	if m.view.Hints || m.pick != nil {
		lines = append(lines, m.hints())
	}
	return strings.Join(lines, "\n")
}

func (m *panel) header(path string) string {
	h := fit(" "+path, m.w, true)
	if m.focused {
		return m.st.header.Render(h)
	}
	return lipgloss.NewStyle().Bold(true).Render(h)
}

func (m *panel) titles(cs []column, nameWidth int) string {
	mark := func(id string) string {
		switch m.view.Sort {
		case id:
			return "↓"
		case "-" + id:
			return "↑"
		}
		return ""
	}
	s := " " + fit("Name"+mark("name"), nameWidth, false)
	for _, c := range cs {
		s += "  " + cell(c.title+mark(c.id), c.width(m), c.right)
	}
	return s
}

func cell(s string, w int, right bool) string {
	s = fit(s, w, false)
	if right {
		t := strings.TrimRight(s, " ")
		return strings.Repeat(" ", len(s)-len(t)) + t
	}
	return s
}

func (m *panel) row(e entry, cur bool, cs []column, nameWidth int) string {
	style := lipgloss.NewStyle()
	color := cmp.Or(m.cfg.lookup(e.name, func(r rule) string { return r.Color }), m.cfg.kindColor(e.name))
	switch {
	case color != "" && !e.dir && !e.link:
		style = style.Foreground(lipgloss.Color(color))
	case e.dir:
		style = m.st.dir
	case e.link:
		style = m.st.link
	case e.exec:
		style = m.st.exec
	}
	mark := " "
	if m.selected[e.name] {
		style, mark = m.st.selected, "•"
	}
	text, tail := mark+fit(clean(e.name), nameWidth, false), ""
	for _, c := range cs {
		s := ""
		if e.name != ".." {
			s = clean(c.text(m, e))
		}
		tail += "  " + cell(s, c.width(m), c.right)
	}
	if cur && m.focused {
		if m.cfg.Colors["cursor"] == "" {
			return style.Reverse(true).Render(text + tail)
		}
		bg := m.st.cursor.GetBackground()
		return style.Background(bg).Render(text) + m.st.cursor.Render(tail)
	}
	if cur {
		style = style.Underline(true)
	}
	return style.Render(text) + dimStyle.Render(tail)
}

// hints is the key bar: equal cells across the width, in the active panel only. A narrow panel
// drops the least needed keys instead of cutting the line.
func (m *panel) hints() string {
	if m.pick != nil {
		return m.pickHints()
	}
	if !m.focused {
		return ""
	}
	keys, step := m.barKeys()
	var b strings.Builder
	for _, h := range keys {
		b.WriteString(m.st.key.Render(h.key) + " " + fit(h.label, max(1, step-2), false))
	}
	return b.String()
}

type barKey struct {
	key, label string
	rank       int
}

// barKeys are the keys that fit, and the width of each.
func (m *panel) barKeys() (keys []barKey, step int) {
	all := []barKey{{"1", "Help", 0}, {"2", "Rename", 6}, {"3", "View", 3}, {"4", "Edit", 4}, {"5", "Copy", 1},
		{"6", "Move", 2}, {"7", "Mkdir", 7}, {"8", "Trash", 5}, {"9", "Go", 8}, {"0", "Quit", 9}}
	const need = 9 // digit, space, the longest label, gap
	n := min(len(all), max(1, m.w/need))
	return slices.DeleteFunc(all, func(h barKey) bool { return h.rank >= n }), m.w / n
}

// pickHints names the keys in words, for a user who did not open this window. What Enter does
// depends on the entry under the cursor.
func (m *panel) pickHints() string {
	done := "Choose this"
	if n := len(m.pick.chosen); n > 0 {
		done = fmt.Sprintf("Done, %d chosen", n)
	}
	type hint struct{ key, label string }
	onDir := m.cursor < len(m.entries) && m.entries[m.cursor].dir
	var hs []hint // the most needed first
	if onDir {
		hs = append(hs, hint{"Enter", "Open"})
		if len(m.pick.chosen) > 0 || m.pick.Type != "file" && m.entries[m.cursor].name != ".." {
			hs = append(hs, hint{"5", done})
		}
	} else {
		hs = append(hs, hint{"Enter", done})
	}
	hs = append(hs, hint{"Space", "Mark"}, hint{"0", "Cancel"}, hint{"3", "View"}, hint{"Backspace", "Up"}, hint{"1", "Help"})
	out, width := "", 0
	for _, h := range hs {
		w := len(h.key) + 1 + len(h.label) + 3
		if width+w > m.w {
			break
		}
		out += " " + m.st.key.Render(h.key) + " " + h.label + "  "
		width += w
	}
	return out
}

func (m *panel) info() string {
	switch {
	case m.searching:
		return fit(" find: "+m.search+"▏", m.w, true)
	case m.status != "" && m.failed:
		return m.st.err.Render(fit(" "+m.status, m.w, false))
	case m.status != "":
		return fit(" "+m.status, m.w, false)
	}
	if m.pick != nil && len(m.pick.chosen) > 0 {
		return m.st.selected.Render(fit(fmt.Sprintf(" %d chosen, Esc clears", len(m.pick.chosen)), m.w, false))
	}
	var size int64
	for _, e := range m.entries {
		if m.selected[e.name] && !e.dir {
			size += e.size
		}
	}
	if n := len(m.selected); n > 0 {
		return m.st.selected.Render(fit(fmt.Sprintf(" %d selected, %s in files", n, human(size)), m.w, false))
	}
	if e, ok := m.current(); ok {
		s := " " + clean(e.name)
		if e.link {
			if m.arc != nil {
				s += " → " + clean(m.arc.nodes[m.arc.path(e.name)].target)
			} else if t, err := os.Readlink(filepath.Join(m.dir, e.name)); err == nil {
				s += " → " + clean(t)
			}
		}
		return fit(s, m.w, false)
	}
	return ""
}
