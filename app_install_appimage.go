//go:build !windows

package main

// The AppImage: BranchKit on Linux as one file no package manager owns.

import (
	"bytes"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"syscall"
)

type appImage struct{ file string }

func (a appImage) target() string { return a.file }

// prepare copies the verified file beside the installed one, keeping its name
// and mode: the desktop entry and the user service that `--install` wrote name
// that path. The digest is taken of the copy as it is written, so what is put
// in place is what was verified.
func (a appImage) prepare(file appDownloadResult, staging string) (string, error) {
	info, err := os.Stat(a.file)
	if err != nil {
		return "", err
	}
	next := filepath.Join(staging, filepath.Base(a.file))
	digest, err := copyWithDigest(file.Path, next, info.Mode().Perm()|0o100)
	if err != nil {
		return "", fmt.Errorf("copy the update: %w", err)
	}
	if digest != file.SHA256 {
		return "", fmt.Errorf("the update changed after it was verified")
	}
	f, err := os.Open(next)
	if err != nil {
		return "", err
	}
	defer f.Close()
	// An ELF program with the AppImage type 2 mark in its ident padding.
	head := make([]byte, 11)
	if _, err := io.ReadFull(f, head); err != nil || !bytes.HasPrefix(head, []byte("\x7fELF")) || string(head[8:11]) != "AI\x02" {
		return "", fmt.Errorf("the update is not an AppImage")
	}
	return next, nil
}

// running finds this person's BranchKit started from the file: a process
// whose program is the app and whose $APPIMAGE, set by the AppImage's
// runtime, is this file. The app runs its own program again to confine
// plugins, so of the matches it is the one no other match started.
func (a appImage) running() (appProcess, bool, error) {
	return appImageProcess("/proc", os.Getuid(), a.file)
}

func appImageProcess(proc string, uid int, file string) (appProcess, bool, error) {
	entries, err := os.ReadDir(proc)
	if err != nil {
		return appProcess{}, false, err
	}
	parents := map[int]int{}
	for _, e := range entries {
		pid, err := strconv.Atoi(e.Name())
		if err != nil {
			continue
		}
		dir := filepath.Join(proc, e.Name())
		var st syscall.Stat_t
		if syscall.Stat(dir, &st) != nil || int(st.Uid) != uid {
			continue
		}
		program, err := os.Readlink(filepath.Join(dir, "exe"))
		if err != nil || !strings.HasSuffix(program, "/usr/lib/branchkit/branchkit") {
			continue
		}
		environ, err := os.ReadFile(filepath.Join(dir, "environ"))
		if err != nil || !hasVariable(environ, "APPIMAGE", file) {
			continue
		}
		parents[pid] = parentPID(filepath.Join(dir, "stat"))
	}
	for pid, parent := range parents {
		if _, nested := parents[parent]; nested {
			continue
		}
		cgroup, _ := os.ReadFile(filepath.Join(proc, strconv.Itoa(pid), "cgroup"))
		return appProcess{PID: pid, Unit: appServiceUnit(string(cgroup))}, true, nil
	}
	return appProcess{}, false, nil
}

func hasVariable(environ []byte, name, value string) bool {
	for _, kv := range bytes.Split(environ, []byte{0}) {
		if string(kv) == name+"="+value {
			return true
		}
	}
	return false
}

// parentPID is the fourth field of /proc/<pid>/stat, counted after the
// parenthesised program name, which may hold spaces.
func parentPID(path string) int {
	data, _ := os.ReadFile(path)
	fields := strings.Fields(string(data[bytes.LastIndexByte(data, ')')+1:]))
	if len(fields) < 2 {
		return 0
	}
	ppid, _ := strconv.Atoi(fields[1])
	return ppid
}

// appServiceUnit is the app-*.service a cgroup file names, "" when the app
// was not started by systemd.
func appServiceUnit(cgroup string) string {
	line, _, _ := strings.Cut(cgroup, "\n")
	leaf := line[strings.LastIndexByte(line, '/')+1:]
	if strings.HasPrefix(leaf, "app-") && strings.HasSuffix(leaf, ".service") {
		return leaf
	}
	return ""
}

// stop goes through systemd when it started the app: a service that is only
// killed may be started again under the update.
func (a appImage) stop(p appProcess) error {
	if p.Unit != "" {
		_, err := systemTool("systemctl", "--user", "stop", p.Unit)
		return err
	}
	return signalApp(p.PID)
}

func (a appImage) start(p appProcess) error {
	if p.Unit != "" {
		// systemd counts every start and refuses the eleventh in ten
		// minutes; a new version that kept crashing must not use up the
		// previous one's.
		_, _ = systemTool("systemctl", "--user", "reset-failed", p.Unit)
		_, err := systemTool("systemctl", "--user", "start", p.Unit)
		return err
	}
	return startDetached([]string{a.file}, withoutAppImageVariables(os.Environ()), nil)
}

// detach runs the second process as a service of its own when BranchKit is
// one: stopping a service ends every process in it, whatever its session.
func (a appImage) detach(argv []string, log *os.File, p appProcess) error {
	if p.Unit == "" {
		return startDetached(argv, os.Environ(), log)
	}
	_, err := systemTool("systemd-run", append([]string{"--user", "--quiet", "--collect",
		"--unit=branchkit-update-" + strconv.Itoa(os.Getpid()),
		"--property=StandardOutput=append:" + log.Name(),
		"--property=StandardError=append:" + log.Name(),
		"--"}, argv...)...)
	return err
}

func (a appImage) refused(err error) error {
	if errors.Is(err, syscall.EPERM) || errors.Is(err, syscall.EACCES) {
		return fmt.Errorf("this account cannot replace %s: %w", a.file, err)
	}
	return fmt.Errorf("put the new version in place: %w", err)
}

// withoutAppImageVariables drops what the running AppImage's runtime set, so
// the new one starts as if a person had.
func withoutAppImageVariables(env []string) []string {
	var kept []string
	for _, kv := range env {
		switch name, _, _ := strings.Cut(kv, "="); name {
		case "APPIMAGE", "APPDIR", "ARGV0", "OWD":
		default:
			kept = append(kept, kv)
		}
	}
	return kept
}
