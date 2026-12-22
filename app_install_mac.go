//go:build !windows

package main

// BranchKit.app: the installed bundle on macOS. Everything here runs a tool
// macOS ships, so it builds, and its logic is tested, on Linux too.

import (
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"syscall"
)

const (
	macAppName    = "BranchKit.app"
	macExecutable = "BranchKit"
)

type macApp struct {
	bundle string
	check  func(program string) error // checkRuns
}

func (m macApp) target() string { return m.bundle }

// prepare unpacks the release zip and holds the app inside to the installed
// one. Its signature must be whole, and its designated requirement must be
// the installed app's, word for word. That requirement names the certificate
// that signed the app, and it is what macOS files the Accessibility and
// Microphone permissions under: an update that meets it keeps them, and one
// signed by anybody else is refused here even if it reached the releases
// page. It must also be the version it was published as, and run on this Mac.
func (m macApp) prepare(file appDownloadResult, staging string) (string, error) {
	_, others, err := m.processes()
	if err != nil {
		return "", err
	}
	if others {
		return "", errors.New("another account on this Mac is running BranchKit from here, and replacing it would break that one: quit it there first")
	}
	want, err := designatedRequirement(m.bundle)
	if err != nil {
		return "", fmt.Errorf("the installed BranchKit cannot be updated in place: %w", err)
	}
	if _, err := systemTool("/usr/bin/ditto", "-x", "-k", file.Path, staging); err != nil {
		return "", fmt.Errorf("unpack the update: %w", err)
	}
	entries, err := os.ReadDir(staging)
	if err != nil {
		return "", err
	}
	if len(entries) != 1 || entries[0].Name() != macAppName || !entries[0].IsDir() {
		return "", fmt.Errorf("the update does not hold %s alone", macAppName)
	}
	next := filepath.Join(staging, macAppName)

	got, err := designatedRequirement(next)
	if err != nil {
		return "", fmt.Errorf("the update is not signed: %w", err)
	}
	if got != want {
		return "", fmt.Errorf("the update is not signed by the certificate that signed the installed BranchKit (it is %s; installed: %s)", got, want)
	}
	if _, err := systemTool("/usr/bin/codesign", "--verify", "--deep", "--strict", "-R="+want, next); err != nil {
		return "", fmt.Errorf("the update's signature is not valid: %w", err)
	}

	version, err := plistValue(next, "CFBundleShortVersionString")
	if err != nil {
		return "", err
	}
	if version != file.Version {
		return "", fmt.Errorf("the update says it is version %s, not %s", version, file.Version)
	}
	needs, err := plistValue(next, "LSMinimumSystemVersion")
	if err != nil {
		return "", err
	}
	has, err := systemTool("/usr/bin/sw_vers", "-productVersion")
	if err != nil {
		return "", err
	}
	if has = strings.TrimSpace(has); !systemAtLeast(has, needs) {
		return "", fmt.Errorf("BranchKit %s needs macOS %s or later, and this Mac has %s", version, needs, has)
	}
	return next, m.check(m.program(next))
}

func (m macApp) program(bundle string) string {
	return filepath.Join(bundle, "Contents", "MacOS", macExecutable)
}

// running finds this person's process whose program is the bundle's own. The
// previous version keeps the path it was started from after the exchange, so
// both versions are found the same way.
func (m macApp) running() (appProcess, bool, error) {
	pid, _, err := m.processes()
	return appProcess{PID: pid}, pid != 0, err
}

// processes finds this person's BranchKit (0 for none) and whether another
// account runs one from the same bundle.
func (m macApp) processes() (pid int, others bool, err error) {
	out, err := systemTool("/bin/ps", "-axo", "uid=,pid=,ppid=,comm=")
	if err != nil {
		return 0, false, err
	}
	pid, others = pidOfProgram(out, os.Getuid(), m.program(m.bundle))
	return pid, others, nil
}

// pidOfProgram reads `ps -axo uid=,pid=,ppid=,comm=` output: the pid of
// uid's topmost process whose program is path, 0 for none, and whether
// anybody else has one.
func pidOfProgram(ps string, uid int, path string) (pid int, others bool) {
	parents := map[int]int{}
	for _, line := range strings.Split(ps, "\n") {
		var ids [3]int
		rest, ok := strings.TrimSpace(line), true
		for i := range ids {
			var word string
			var err error
			word, rest, _ = strings.Cut(rest, " ")
			rest = strings.TrimSpace(rest)
			ids[i], err = strconv.Atoi(word)
			ok = ok && err == nil
		}
		// What is left is the program, which may hold spaces.
		if !ok || rest != path {
			continue
		}
		if ids[0] == uid {
			parents[ids[1]] = ids[2]
		} else {
			others = true
		}
	}
	return topmost(parents), others
}

func (m macApp) stop(p appProcess) error { return signalApp(p.PID) }

// start opens the bundle the way the person and the login item do, so the
// app has the same permissions and menu-bar behaviour as on any other start.
func (m macApp) start(appProcess) error {
	_, err := systemTool("/usr/bin/open", m.bundle)
	return err
}

func (m macApp) detach(argv []string, log *os.File, _ appProcess) error {
	_, err := startDetached(argv, os.Environ(), log)
	return err
}

func (m macApp) refused(err error) error {
	if errors.Is(err, syscall.EPERM) || errors.Is(err, syscall.EACCES) {
		return fmt.Errorf("macOS did not let BranchKit replace itself (%w). Allow BranchKit under App Management in System Settings > Privacy & Security and try again, or install the new version from %s", err, releasesPage)
	}
	return fmt.Errorf("put the new version in place: %w", err)
}

// designatedRequirement is the rule a bundle's signature names it by, which
// codesign prints as `designated => <rule>`.
func designatedRequirement(bundle string) (string, error) {
	out, err := systemTool("/usr/bin/codesign", "-d", "-r-", bundle)
	if err != nil {
		return "", err
	}
	for _, line := range strings.Split(out, "\n") {
		if rule, ok := strings.CutPrefix(line, "designated => "); ok && rule != "" {
			return rule, nil
		}
	}
	return "", fmt.Errorf("%s has no designated requirement", bundle)
}

func plistValue(bundle, key string) (string, error) {
	out, err := systemTool("/usr/bin/plutil", "-extract", key, "raw", "-o", "-", filepath.Join(bundle, "Contents", "Info.plist"))
	if err != nil {
		return "", fmt.Errorf("read the update's %s: %w", key, err)
	}
	return strings.TrimSpace(out), nil
}

// systemAtLeast compares dotted versions of any length (15.5 and 14.0). A
// part that is not a number counts as not enough.
func systemAtLeast(has, needs string) bool {
	h, n := strings.Split(has, "."), strings.Split(needs, ".")
	for i := range n {
		want, err := strconv.Atoi(n[i])
		if err != nil {
			return false
		}
		got := 0
		if i < len(h) {
			if got, err = strconv.Atoi(h[i]); err != nil {
				return false
			}
		}
		if got != want {
			return got > want
		}
	}
	return true
}
