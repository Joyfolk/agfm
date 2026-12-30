package main

import (
	"strings"
	"testing"
	"time"

	"github.com/charmbracelet/x/ansi"
)

func TestEveryLineFits(t *testing.T) {
	m := &panel{dir: "/очень/длинный/путь/к/каталогу", focused: true, selected: map[string]bool{"b": true}}
	m.cfg = builtinConfig()
	m.st = newStyles(m.cfg.Colors)
	m.view = viewState{Columns: []string{"ext", "size", "mtime", "perm", "owner"}, Hints: true, Sort: "size"}
	m.entries = []entry{{name: "..", dir: true}, {name: strings.Repeat("длинное имя 漢字 ", 20), size: 1 << 40, mtime: time.Now()}, {name: "b"}}
	for w := 10; w <= 220; w++ {
		m.w, m.h = w, 12
		lines := strings.Split(m.View(), "\n")
		if len(lines) != m.h {
			t.Fatalf("width %d: %d lines, want %d", w, len(lines), m.h)
		}
		for _, l := range lines {
			if got := ansi.StringWidth(l); got > w {
				t.Fatalf("width %d: line of %d: %q", w, got, ansi.Strip(l))
			}
		}
		if w%30 == 10 {
			t.Logf("%3d|%s|", w, ansi.Strip(lines[len(lines)-1]))
		}
	}
}
