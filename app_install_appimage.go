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
	"regexp"
	"strconv"
	"strings"
	"syscall"
	"time"
	"unicode"
	"unicode/utf8"
)

// appID names BranchKit to the desktop: systemd units called app-<appID>…
// are how the desktop's portal knows whose hotkeys it is asked for.
const appID = "com.branchkit.BranchKit"

// appUnit is the user service that the AppImage's --install writes
// (packaging/linux/AppRun).
const appUnit = "app-" + appID + ".service"

type appImage struct {
	file  string
	check func(program string) error // checkRuns
}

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
	return next, a.check(next)
}

// running finds this person's BranchKit started from the file: a process
// whose program is the app and whose $APPIMAGE, set by the AppImage's
// runtime, is this file.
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
	pid := topmost(parents)
	if pid == 0 {
		return appProcess{}, false, nil
	}
	cgroup, _ := os.ReadFile(filepath.Join(proc, strconv.Itoa(pid), "cgroup"))
	service := serviceOf(string(cgroup))
	p := appProcess{PID: pid, InService: service != ""}
	if service == appUnit {
		p.Unit = service
	}
	return p, true, nil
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

// serviceOf is the systemd service a /proc/<pid>/cgroup file puts its process
// in, "" for none. A process is in the service of whatever started it: a
// terminal's, for one, where the desktop starts programs as services (KDE).
func serviceOf(cgroup string) string {
	for _, line := range strings.Split(cgroup, "\n") {
		if !strings.HasPrefix(line, "0::") && !strings.HasPrefix(line, "1:name=systemd:") {
			continue
		}
		if leaf := line[strings.LastIndexByte(line, '/')+1:]; strings.HasSuffix(leaf, ".service") {
			return leaf
		}
	}
	return ""
}

// stop goes through systemd only for BranchKit's own service: any other also
// holds whatever started BranchKit.
func (a appImage) stop(p appProcess) error {
	if p.Unit != "" {
		_, err := systemTool("systemctl", "--user", "stop", p.Unit)
		return err
	}
	return signalApp(p.PID)
}

// start runs in the second process, which has the environment the app was
// started with (detach); a service of BranchKit's own has its own.
func (a appImage) start(p appProcess) error {
	env := freshEnvironment(os.Environ())
	switch {
	case p.Unit != "":
		// systemd counts every start and refuses the eleventh in ten
		// minutes; a new version that kept crashing must not use up the
		// previous one's.
		_, _ = systemTool("systemctl", "--user", "reset-failed", p.Unit)
		_, err := systemTool("systemctl", "--user", "start", p.Unit)
		return err
	case p.InService:
		// The service it ran in may be gone with it, and is not ours. A new
		// one, named the way a desktop names the programs it starts.
		id := strconv.FormatInt(time.Now().UnixNano(), 36)
		return runAsService("app-"+appID+"@update"+id+".service", env, nil, a.file)
	}
	_, err := startDetached([]string{a.file}, env, nil)
	return err
}

// detach runs the second process as a service of its own when BranchKit is
// in one: a service that ends takes every process in it, whatever its
// session. Unless BranchKit is its own service, the second process gets the
// environment BranchKit was started with, to start the new version with: it
// decides where BranchKit keeps its data (XDG_DATA_HOME) and can be what
// lets the AppImage run at all (APPIMAGE_EXTRACT_AND_RUN).
func (a appImage) detach(argv []string, log *os.File, p appProcess) error {
	env := os.Environ()
	if data, err := os.ReadFile(filepath.Join("/proc", strconv.Itoa(p.PID), "environ")); err == nil && len(data) > 0 {
		env = strings.Split(strings.Trim(string(data), "\x00"), "\x00")
	}
	if !p.InService {
		_, err := startDetached(argv, env, log)
		return err
	}
	if p.Unit != "" {
		env = nil
	}
	return runAsService("branchkit-update-"+strconv.Itoa(os.Getpid())+".service", env, log, argv...)
}

// runAsService runs argv as a user service that leaves nothing behind when
// it ends, with env added to what the user's services have.
func runAsService(unit string, env []string, log *os.File, argv ...string) error {
	env = serviceEnvironment(env)
	args := []string{"--user", "--quiet", "--collect", "--unit=" + unit}
	if log != nil {
		args = append(args, "--property=StandardOutput=append:"+log.Name(), "--property=StandardError=append:"+log.Name())
	}
	for _, kv := range env {
		// The name alone: systemd-run takes the value from its own
		// environment, and other accounts can read its arguments.
		name, _, _ := strings.Cut(kv, "=")
		args = append(args, "--setenv="+name)
	}
	_, err := systemToolWith(env, "systemd-run", append(append(args, "--"), argv...)...)
	return err
}

var variableName = regexp.MustCompile(`^[A-Za-z_][A-Za-z0-9_]*$`)

// serviceEnvironment is the part of env systemd takes. It refuses the whole
// command over one it does not: an exported shell function's name, or a
// value with a terminal's escape codes in it.
func serviceEnvironment(env []string) []string {
	var kept []string
	for _, kv := range freshEnvironment(env) {
		name, value, ok := strings.Cut(kv, "=")
		control := strings.ContainsFunc(value, func(r rune) bool { return unicode.IsControl(r) && r != '\t' && r != '\n' })
		if ok && variableName.MatchString(name) && utf8.ValidString(value) && !control {
			kept = append(kept, kv)
		}
	}
	return kept
}

func (a appImage) refused(err error) error {
	if errors.Is(err, syscall.EPERM) || errors.Is(err, syscall.EACCES) {
		return fmt.Errorf("this account cannot replace %s: %w", a.file, err)
	}
	return fmt.Errorf("put the new version in place: %w", err)
}
