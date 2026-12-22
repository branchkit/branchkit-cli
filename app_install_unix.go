//go:build !windows

package main

// The system half of `app install` that macOS and Linux share.

import (
	"bytes"
	"errors"
	"fmt"
	"os"
	"os/exec"
	"strings"
	"syscall"
	"time"

	"golang.org/x/sys/unix"
)

func newAppHost(kind, target string) (appHost, error) {
	switch kind {
	case "zip":
		return macApp{bundle: target}, nil
	case "appimage":
		return appImage{file: target}, nil
	}
	return nil, fmt.Errorf("BranchKit cannot install a %q file", kind)
}

func pathWritable(path string) bool { return unix.Access(path, unix.W_OK) == nil }

// lockInstall takes the install lock, waiting up to wait for another process
// to let go. The kernel drops it with its holder, so a killed install never
// blocks the next. The returned func releases it; calling it again is safe.
func lockInstall(path string, wait time.Duration) (func(), error) {
	f, err := os.OpenFile(path, os.O_CREATE|os.O_RDWR, 0o600)
	if err != nil {
		return nil, err
	}
	for deadline := time.Now().Add(wait); ; time.Sleep(100 * time.Millisecond) {
		err = unix.Flock(int(f.Fd()), unix.LOCK_EX|unix.LOCK_NB)
		if err == nil {
			return func() { f.Close() }, nil
		}
		if !errors.Is(err, unix.EWOULDBLOCK) || time.Now().After(deadline) {
			break
		}
	}
	f.Close()
	if errors.Is(err, unix.EWOULDBLOCK) {
		return nil, errInstallBusy
	}
	return nil, err
}

// signalApp asks a process to stop. BranchKit saves its state and exits on
// SIGTERM; it is how the system stops it at logout too.
func signalApp(pid int) error {
	if pid <= 1 {
		return fmt.Errorf("no process %d to stop", pid)
	}
	return syscall.Kill(pid, syscall.SIGTERM)
}

// startDetached starts argv in a session of its own, so that it outlives
// this process and whatever started it.
func startDetached(argv []string, env []string, log *os.File) error {
	cmd := exec.Command(argv[0], argv[1:]...)
	cmd.SysProcAttr = &syscall.SysProcAttr{Setsid: true}
	cmd.Env = env
	cmd.Dir = "/"
	if log != nil {
		cmd.Stdout, cmd.Stderr = log, log
	}
	if err := cmd.Start(); err != nil {
		return err
	}
	return cmd.Process.Release()
}

// systemTool runs a system program and returns its standard output, or an error
// that carries what it said.
func systemTool(name string, args ...string) (string, error) {
	cmd := exec.Command(name, args...)
	var stdout, stderr bytes.Buffer
	cmd.Stdout, cmd.Stderr = &stdout, &stderr
	if err := cmd.Run(); err != nil {
		said := strings.TrimSpace(stderr.String())
		if said == "" {
			said = strings.TrimSpace(stdout.String())
		}
		if said == "" {
			return "", fmt.Errorf("%s: %w", name, err)
		}
		return "", fmt.Errorf("%s: %s", name, said)
	}
	return stdout.String(), nil
}
