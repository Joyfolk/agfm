package main

import (
	"bytes"
	"errors"
	"os/exec"
	"syscall"
	"time"
)

// killGroup ends a command that leads its own process group together with its children.
func killGroup(cmd *exec.Cmd) error { return syscall.Kill(-cmd.Process.Pid, syscall.SIGKILL) }

// runQuiet runs a command without a terminal, so it cannot ask there. Cancelling its context ends
// its children too. Children that outlive it are not waited for, and are ended unless keep is set.
func runQuiet(cmd *exec.Cmd, keep bool) error {
	cmd.SysProcAttr = &syscall.SysProcAttr{Setsid: true}
	cmd.Cancel = func() error { return killGroup(cmd) }
	cmd.WaitDelay = time.Second
	err := cmd.Run()
	if !keep && cmd.Process != nil {
		_ = killGroup(cmd)
	}
	if errors.Is(err, exec.ErrWaitDelay) {
		return nil
	}
	return err
}

// limited keeps the first previewBytes*4 bytes and drops the rest. The buffer is not embedded: its
// ReadFrom would go around the limit.
type limited struct{ buf bytes.Buffer }

func (l *limited) Write(p []byte) (int, error) {
	if room := previewBytes*4 - l.buf.Len(); room > 0 {
		l.buf.Write(p[:min(len(p), room)])
	}
	return len(p), nil
}

func (l *limited) String() string { return l.buf.String() }
