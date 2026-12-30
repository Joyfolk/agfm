package main

import (
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net"
	"os"
	"path/filepath"
	"regexp"
	"syscall"
	"time"
)

// The two panels of a session talk over unix sockets, one per role. One JSON request, one reply.

var errNoPanel = errors.New("no panel on the other side")

const maxRequest = 16 << 20 // a preview made by the other panel is the largest

type request struct {
	Op  string `json:"op"` // do, state, refresh, view, cd, preview, quick-off, quit
	Dir string `json:"dir,omitempty"`
	// For preview: what to call the file, and ready text instead of a file.
	Title string   `json:"title,omitempty"`
	Lines []string `json:"lines,omitempty"`
	// For do: a command of the command line. For preview: how to show the file.
	Cmd  string   `json:"cmd,omitempty"`
	Args []string `json:"args,omitempty"`
	Cut  bool     `json:"cut,omitempty"` // for preview: cut long lines, do not wrap them

	local bool // made in this process
	gen   int  // the same; see viewGen
}

type reply struct {
	Dir     string `json:"dir"`
	Busy    bool   `json:"busy"`
	Archive bool   `json:"archive"`         // Dir holds the archive the panel is in
	File    string `json:"file,omitempty"`  // that archive, if it is not inside another one
	Inner   string `json:"inner,omitempty"` // the directory in it
	Error   string `json:"error,omitempty"`
	Ready   bool   `json:"ready"`           // the start path is open
	Leaving bool   `json:"leaving"`         // the user is closing agfm
	Fault   string `json:"fault,omitempty"` // why the start path did not open

	Text  string      `json:"text,omitempty"`
	State *panelState `json:"state,omitempty"`
}

func otherRole(role string) string {
	switch role {
	case "left":
		return "right"
	case "right":
		return "left"
	}
	return "none" // an overlay has one panel
}

func cacheDir() (string, error) {
	cache, err := os.UserCacheDir()
	if err != nil {
		return "", err
	}
	dir := filepath.Join(cache, "agfm")
	return dir, os.MkdirAll(dir, 0o700)
}

var sessionRE = regexp.MustCompile(`^[A-Za-z0-9-]{1,64}$`)

func socketPath(session, role string) (string, error) {
	if !sessionRE.MatchString(session) {
		return "", fmt.Errorf("bad session id %q", session)
	}
	dir, err := cacheDir()
	if err != nil {
		return "", err
	}
	return filepath.Join(dir, session+"-"+role[:1]), nil // short: a socket path is limited to 104 bytes
}

func call(session, role string, req request) (reply, error) {
	var r reply
	path, err := socketPath(session, role)
	if err != nil {
		return r, err
	}
	c, err := net.DialTimeout("unix", path, time.Second)
	if err != nil {
		return r, errNoPanel
	}
	defer c.Close()
	if req.Op != "do" || req.Cmd == "state" { // cd may read a slow archive
		_ = c.SetDeadline(time.Now().Add(2 * time.Second))
	}
	if err := json.NewEncoder(c).Encode(req); err != nil {
		return r, err
	}
	if err := json.NewDecoder(c).Decode(&r); err != nil {
		return r, err
	}
	if r.Error != "" {
		return r, errors.New(r.Error)
	}
	return r, nil
}

// removeStale deletes the socket of a dead panel; alive means somebody answers there.
func removeStale(path string) (alive bool) {
	c, err := net.DialTimeout("unix", path, time.Second)
	if err == nil {
		c.Close()
		return true
	}
	if fi, serr := os.Lstat(path); serr == nil && fi.Mode()&os.ModeSocket != 0 && errors.Is(err, syscall.ECONNREFUSED) {
		os.Remove(path)
	}
	return false
}

// socket removes its file on close only if it is still the one it made; net would remove any.
type socket struct {
	*net.UnixListener
	path string
	fi   os.FileInfo
}

func listen(path string) (net.Listener, error) {
	l, err := net.ListenUnix("unix", &net.UnixAddr{Name: path, Net: "unix"})
	if err != nil {
		return nil, err
	}
	l.SetUnlinkOnClose(false)
	fi, err := os.Lstat(path)
	if err != nil {
		l.Close()
		return nil, err
	}
	return socket{l, path, fi}, nil
}

func (s socket) Close() error {
	if fi, err := os.Lstat(s.path); err == nil && os.SameFile(fi, s.fi) {
		os.Remove(s.path)
	}
	return s.UnixListener.Close()
}

func serve(session, role string, handle func(request) reply) (net.Listener, error) {
	path, err := socketPath(session, role)
	if err != nil {
		return nil, err
	}
	if removeStale(path) {
		return nil, errors.New("a " + role + " panel already runs in this session")
	}
	l, err := listen(path)
	if err != nil {
		return nil, err
	}
	go func() {
		slots := make(chan struct{}, 16)
		for {
			c, err := l.Accept()
			if err != nil {
				return
			}
			slots <- struct{}{}
			go func() {
				defer func() { c.Close(); <-slots }()
				_ = c.SetDeadline(time.Now().Add(2 * time.Second))
				var req request
				if json.NewDecoder(io.LimitReader(c, maxRequest)).Decode(&req) == nil {
					rep := handle(req)
					_ = c.SetDeadline(time.Now().Add(2 * time.Second))
					_ = json.NewEncoder(c).Encode(rep)
				}
			}()
		}
	}()
	return l, nil
}
