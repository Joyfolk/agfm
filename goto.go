package main

import (
	"context"
	"errors"
	"fmt"
	"os"
	"path"
	"path/filepath"
	"strings"

	tea "github.com/charmbracelet/bubbletea"
)

// absPath keeps a trailing slash: "a.zip/" means into the archive.
func absPath(p string) (string, error) {
	if rest, ok := strings.CutPrefix(p, "~"); ok && (rest == "" || rest[0] == '/') {
		h, err := os.UserHomeDir()
		if err != nil {
			return "", err
		}
		p = h + rest
	}
	abs, err := filepath.Abs(p)
	if err == nil && strings.HasSuffix(p, "/") && abs != "/" {
		abs += "/"
	}
	return abs, err
}

// splitFile splits a path at the first component that is a file: "/d/a.zip/x/y" gives "/d/a.zip", "x/y".
func splitFile(p string) (file, rest string, ok bool) {
	for cur := strings.TrimSuffix(p, "/"); cur != "/" && cur != "."; cur = filepath.Dir(cur) {
		if fi, err := os.Stat(cur); err == nil {
			return cur, strings.Trim(p[len(cur):], "/"), fi.Mode().IsRegular()
		}
	}
	return "", "", false
}

func leadsIntoFile(p string) bool {
	_, _, ok := splitFile(p)
	return ok
}

// nearestDir is the last real directory of a path.
func nearestDir(p string) string {
	if abs, err := absPath(p); err == nil {
		p = strings.TrimSuffix(abs, "/")
	}
	for ; p != "/" && p != ""; p = filepath.Dir(p) {
		if fi, err := os.Stat(p); err == nil && fi.IsDir() {
			return p
		}
	}
	return "/"
}

// goTo shows a directory, puts the cursor on a file, or enters archives on the way.
func (m *panel) goTo(p string) tea.Cmd {
	if !filepath.IsAbs(p) {
		m.fail(errors.New("need an absolute path"))
		return nil
	}
	clear := filepath.Clean(p)
	if strings.HasSuffix(p, "/") && clear != "/" {
		p = clear + "/"
	} else {
		p = clear
	}
	if fi, err := os.Stat(clear); err == nil {
		if fi.IsDir() {
			m.chdir(clear, "")
			return nil
		}
		if !strings.HasSuffix(p, "/") {
			m.goToFile(clear)
			return nil
		}
	} else if _, lerr := os.Lstat(clear); lerr == nil { // a broken symlink
		m.goToFile(clear)
		return nil
	} else if !leadsIntoFile(p) {
		m.fail(err)
		return nil
	}
	file, rest, _ := splitFile(p)
	limit := m.cfg.bigArchive
	return m.background("", func(ctx context.Context) statusMsg {
		a, err := openArchive(ctx, file, filepath.Base(file), limit)
		if err != nil {
			return statusMsg{err: err}
		}
		msg := statusMsg{arc: a, dir: filepath.Dir(file)}
		for rest != "" {
			next, more, _ := strings.Cut(rest, "/")
			var names []string
			for _, k := range a.kids[a.inner] {
				names = append(names, path.Base(k))
			}
			i := indexName(names, next)
			if i < 0 {
				a.closeAll()
				return statusMsg{err: fmt.Errorf("no %q in %s", next, path.Join(a.title, a.inner))}
			}
			name := names[i]
			member := a.path(name)
			switch {
			case a.nodes[member].dir:
				a.inner = member
			case more == "" && !strings.HasSuffix(p, "/"):
				msg.cursor = name
			default:
				f, err := a.extract(ctx, member)
				if err != nil {
					a.closeAll()
					return statusMsg{err: err}
				}
				in, err := openArchive(ctx, f, a.title+"/"+member, limit)
				if err != nil {
					a.closeAll()
					return statusMsg{err: err}
				}
				in.parent, in.member = a, member
				a, msg.arc = in, in
			}
			rest = more
		}
		return msg
	})
}

func (m *panel) goToFile(p string) {
	name := filepath.Base(p)
	m.chdir(filepath.Dir(p), name)
	if !m.failed && m.setCursor(name) != nil {
		m.fail(errors.New(name + " is hidden: the \".\" key shows hidden files"))
	}
}
