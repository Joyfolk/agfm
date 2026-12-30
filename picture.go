package main

import (
	"bytes"
	"context"
	"encoding/base64"
	"errors"
	"fmt"
	"image/png"
	"os"
	"os/exec"
	"path/filepath"
	"strconv"
	"strings"

	"github.com/charmbracelet/x/ansi/kitty"
	"golang.org/x/sys/unix"
)

// Pictures use the kitty graphics protocol with Unicode placeholders: the image is sent once, and
// the panel then draws ordinary text cells that the terminal replaces with parts of the image. So
// the normal redraw cannot damage it.

type picture struct {
	png        []byte
	w, h       int // pixels
	id         int // set when the terminal has it
	cols, rows int // cells it was placed in
}

// thumbnail asks Quick Look, which knows photos (with rotation), PDF, video, SVG and office files.
func thumbnail(ctx context.Context, path string) (*picture, error) {
	tmp, err := os.MkdirTemp("", "agfm-")
	if err != nil {
		return nil, err
	}
	defer os.RemoveAll(tmp)
	if err := exec.CommandContext(ctx, "/usr/bin/qlmanage", "-t", "-s", "1600", "-o", tmp, path).Run(); err != nil {
		return nil, err
	}
	files, err := filepath.Glob(tmp + "/*.png")
	if err != nil || len(files) != 1 {
		return nil, errors.New("no thumbnail")
	}
	b, err := os.ReadFile(files[0])
	if err != nil {
		return nil, err
	}
	c, err := png.DecodeConfig(bytes.NewReader(b))
	if err != nil {
		return nil, err
	}
	return &picture{png: b, w: c.Width, h: c.Height}, nil
}

// cellSize is the size of a character in pixels.
func cellSize() (w, h int) {
	ws, err := unix.IoctlGetWinsize(int(os.Stdout.Fd()), unix.TIOCGWINSZ)
	if err != nil || ws.Col == 0 || ws.Row == 0 || ws.Xpixel == 0 || ws.Ypixel == 0 {
		return 8, 16
	}
	return max(1, int(ws.Xpixel)/int(ws.Col)), max(1, int(ws.Ypixel)/int(ws.Row))
}

// fitCells returns the cells for a w×h picture: never larger than its pixels, never outside the box.
func fitCells(w, h, cellW, cellH, maxCols, maxRows int) (cols, rows int) {
	scale := min(1, float64(maxCols*cellW)/float64(w), float64(maxRows*cellH)/float64(h))
	cells := func(px, cell, limit int) int {
		return max(1, min(limit, int(float64(px)*scale/float64(cell)+0.999)))
	}
	return cells(w, cellW, maxCols), cells(h, cellH, maxRows)
}

var lastImageID int

// place returns the escape sequences that make the terminal show the picture in a box of cells, or
// "" when nothing changes.
func (p *picture) place(maxCols, maxRows int) string {
	// 297 diacritics exist to number the rows and columns.
	cw, ch := cellSize()
	cols, rows := fitCells(p.w, p.h, cw, ch, max(1, min(maxCols, 297)), max(1, min(maxRows, 297)))
	if p.id != 0 && cols == p.cols && rows == p.rows {
		return ""
	}
	p.cols, p.rows = cols, rows
	if p.id != 0 {
		return fmt.Sprintf("\x1b_Ga=p,U=1,i=%d,c=%d,r=%d,q=2\x1b\\", p.id, cols, rows)
	}
	lastImageID++
	p.id = lastImageID
	var b strings.Builder
	data := base64.StdEncoding.EncodeToString(p.png)
	head := fmt.Sprintf("a=T,U=1,f=100,i=%d,c=%d,r=%d,q=2,", p.id, cols, rows)
	for len(data) > 0 {
		n, more := min(4096, len(data)), 1
		if n == len(data) {
			more = 0
		}
		b.WriteString("\x1b_G" + head + "m=" + strconv.Itoa(more) + ";" + data[:n] + "\x1b\\")
		data, head = data[n:], ""
	}
	p.png = nil // the terminal keeps it now
	return b.String()
}

func (p *picture) remove() string {
	if p.id == 0 {
		return ""
	}
	return fmt.Sprintf("\x1b_Ga=d,d=I,i=%d,q=2\x1b\\", p.id)
}

// lines are the placeholder cells; their foreground color carries the image id.
func (p *picture) lines(width int) []string {
	color := fmt.Sprintf("\x1b[38;2;%d;%d;%dm", p.id>>16&255, p.id>>8&255, p.id&255)
	pad := strings.Repeat(" ", max(0, (width-p.cols)/2))
	out := make([]string, p.rows)
	for r := range out {
		var b strings.Builder
		b.WriteString(pad + color)
		for c := range p.cols {
			b.WriteRune(kitty.Placeholder)
			b.WriteRune(kitty.Diacritic(r))
			b.WriteRune(kitty.Diacritic(c))
		}
		out[r] = b.String() + "\x1b[39m"
	}
	return out
}
