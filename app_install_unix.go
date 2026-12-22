//go:build !windows

package main

// The system half of `app install` that macOS and Linux share.

import (
	"bytes"
	"context"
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
		return macApp{bundle: target, check: checkRuns}, nil
	case "appimage":
		return appImage{file: target, check: checkRuns}, nil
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

// checkRuns runs a new version once with --check-operations, which every
// BranchKit answers and exits on before it starts anything. Whatever would
// keep it from starting at all here (a library this system lacks, a file the
// system will not run) is found while the installed version still runs, and
// before anything has to be put back.
func checkRuns(program string) error {
	ctx, cancel := context.WithTimeout(context.Background(), time.Minute)
	defer cancel()
	cmd := exec.CommandContext(ctx, program, "--check-operations")
	cmd.Env = freshEnvironment(os.Environ())
	cmd.WaitDelay = 5 * time.Second
	out, err := cmd.CombinedOutput()
	if ctx.Err() != nil {
		return errors.New("the new version does not run on this computer: it did not answer within a minute")
	}
	if err != nil {
		said := strings.TrimSpace(string(out))
		if len(said) > 500 {
			said = said[len(said)-500:]
		}
		return fmt.Errorf("the new version does not run on this computer: %w: %s", err, said)
	}
	return nil
}

// startDetached starts argv in a session of its own, so that it outlives
// this process and whatever started it, and returns its pid.
func startDetached(argv []string, env []string, log *os.File) (int, error) {
	cmd := exec.Command(argv[0], argv[1:]...)
	cmd.SysProcAttr = &syscall.SysProcAttr{Setsid: true}
	cmd.Env = env
	cmd.Dir = "/"
	if log != nil {
		cmd.Stdout, cmd.Stderr = log, log
	}
	if err := cmd.Start(); err != nil {
		return 0, err
	}
	// Waited for, so that a new version this process has to stop again is
	// gone once it exits: until then its pid still answers.
	go func() { _ = cmd.Wait() }()
	return cmd.Process.Pid, nil
}

// systemTool runs a system program and returns its standard output, or an error
// that carries what it said.
func systemTool(name string, args ...string) (string, error) {
	return systemToolWith(nil, name, args...)
}

// systemToolWith is systemTool with env added to this process's environment.
func systemToolWith(env []string, name string, args ...string) (string, error) {
	cmd := exec.Command(name, args...)
	cmd.Env = append(os.Environ(), env...)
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

// topmost picks the app from the processes running its program, each pid
// with its parent's: the one no other started. BranchKit runs its program
// again to confine plugins, and any child is still its program between the
// fork and the exec. 0 for none.
func topmost(parents map[int]int) int {
	for pid, parent := range parents {
		if _, nested := parents[parent]; !nested {
			return pid
		}
	}
	return 0
}

// freshEnvironment is env without what belongs to one run of a program: what
// the AppImage's runtime set for its mount, and what systemd set for its
// service.
func freshEnvironment(env []string) []string {
	var kept []string
	for _, kv := range env {
		switch name, _, _ := strings.Cut(kv, "="); name {
		case "APPIMAGE", "APPDIR", "ARGV0", "OWD",
			"INVOCATION_ID", "JOURNAL_STREAM", "NOTIFY_SOCKET", "SYSTEMD_EXEC_PID", "MANAGERPID", "MANAGERPIDFDID",
			"MEMORY_PRESSURE_WATCH", "MEMORY_PRESSURE_WRITE", "LISTEN_PID", "LISTEN_FDS", "LISTEN_FDNAMES":
		default:
			kept = append(kept, kv)
		}
	}
	return kept
}
