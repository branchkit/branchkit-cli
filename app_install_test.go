//go:build !windows

package main

// `app install`: where the app is installed, the exchange, and the restart
// with its way back. The app is a stand-in (this test binary, told by
// BK_STAND_IN_APP to be one): a real process that publishes run/address.json
// and stops on SIGTERM as BranchKit does. Nothing here starts an app through
// the system.

import (
	"bytes"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"os/signal"
	"path/filepath"
	"strconv"
	"strings"
	"syscall"
	"testing"
	"time"
)

const standInVar = "BK_STAND_IN_APP"

// Before any test runs: a copy of this program asked to be the app never
// gets as far as the tests.
func init() {
	if len(os.Args) == 2 && os.Args[1] == "--check-operations" {
		os.Exit(0)
	}
	if how := os.Getenv(standInVar); how != "" {
		standInApp(how, os.Getenv("BK_STAND_IN_SUPPORT"))
	}
}

// standInApp is BranchKit as `app install` sees it. how is what its file
// says: "good" comes up, "silent" runs without saying so, "deaf" comes up
// and ignores SIGTERM, "crash" exits at once.
func standInApp(how, support string) {
	if how == "crash" {
		os.Exit(3)
	}
	stop := make(chan os.Signal, 1)
	signal.Notify(stop, syscall.SIGTERM)
	address := filepath.Join(support, "run", "address.json")
	if how != "silent" {
		os.MkdirAll(filepath.Dir(address), 0o700)
		os.WriteFile(address, []byte(fmt.Sprintf(`{"v":1,"pid":%d}`, os.Getpid())), 0o600)
	}
	for timeout := time.After(time.Minute); ; {
		select {
		case <-stop:
			if how == "deaf" {
				continue
			}
			os.Remove(address)
			os.Exit(0)
		case <-timeout:
			os.Exit(0)
		}
	}
}

// standInHost installs a one-line text file in place of an app. Its text is
// how the app behaves when started.
type standInHost struct {
	t       *testing.T
	file    string
	support string
	pid     int
	starts  []string // what each start ran
	detachE error
	refuse  error // what prepare answers
	argv    []string
}

func (h *standInHost) target() string { return h.file }

func (h *standInHost) prepare(file appDownloadResult, staging string) (string, error) {
	next := filepath.Join(staging, filepath.Base(h.file))
	if _, err := copyWithDigest(file.Path, next, 0o700); err != nil {
		return "", err
	}
	return next, h.refuse
}

func (h *standInHost) running() (appProcess, bool, error) {
	return appProcess{PID: h.pid}, h.pid != 0 && pidAlive(h.pid), nil
}

func (h *standInHost) stop(p appProcess) error { return signalApp(p.PID) }

func (h *standInHost) start(appProcess) error {
	how, err := os.ReadFile(h.file)
	if err != nil {
		return err
	}
	h.starts = append(h.starts, string(how))
	pid, err := startDetached([]string{os.Args[0]}, append(os.Environ(), standInVar+"="+string(how), "BK_STAND_IN_SUPPORT="+h.support), nil)
	if err != nil {
		return err
	}
	h.pid = pid
	h.t.Cleanup(func() {
		for pidAlive(pid) {
			syscall.Kill(pid, syscall.SIGKILL)
			time.Sleep(10 * time.Millisecond)
		}
	})
	return nil
}

func (h *standInHost) detach(argv []string, _ *os.File, _ appProcess) error {
	h.argv = argv
	return h.detachE
}

func (h *standInHost) refused(err error) error { return fmt.Errorf("refused: %w", err) }

var testInstallTimes = installTimes{quit: 1500 * time.Millisecond, up: 5 * time.Second, gone: 2 * time.Second, poll: 20 * time.Millisecond}

// swapped is an install at the point the second process takes over: BranchKit
// runs as `before`, and `after` is in its place.
func swapped(t *testing.T, before, after string) (*standInHost, installPlan) {
	t.Helper()
	dir := t.TempDir()
	h := &standInHost{t: t, file: filepath.Join(dir, "app"), support: filepath.Join(dir, "support")}
	write := func(path, text string) {
		if err := os.WriteFile(path, []byte(text), 0o700); err != nil {
			t.Fatal(err)
		}
	}
	write(h.file, before)
	if err := h.start(appProcess{}); err != nil {
		t.Fatal(err)
	}
	for deadline := time.Now().Add(5 * time.Second); publishedPID(h.support) != h.pid; time.Sleep(10 * time.Millisecond) {
		if time.Now().After(deadline) {
			t.Fatal("the stand-in app never came up")
		}
	}
	h.starts = nil
	staging := filepath.Join(dir, stagingPrefix+"1")
	if err := os.Mkdir(staging, 0o700); err != nil {
		t.Fatal(err)
	}
	plan := installPlan{From: "0.1.0", To: "0.2.0", Target: h.file, Previous: filepath.Join(staging, "app"),
		Staging: staging, AppSupport: h.support, App: appProcess{PID: h.pid}}
	write(plan.Previous, after)
	if err := exchangePaths(plan.Target, plan.Previous); err != nil {
		t.Fatal(err)
	}
	return h, plan
}

func fileText(t *testing.T, path string) string {
	t.Helper()
	data, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	return string(data)
}

func TestFinishInstallRestartsAsTheNewVersion(t *testing.T) {
	// Two texts that both behave as good, so the versions can be told apart.
	h, plan := swapped(t, "good", "good ")
	old := h.pid
	res := finishInstall(h, plan, testInstallTimes, io.Discard)
	if res.State != installDone || res.Error != "" || res.From != "0.1.0" || res.To != "0.2.0" || res.At == 0 {
		t.Fatalf("result = %+v", res)
	}
	if pidAlive(old) || h.pid == old || !pidAlive(h.pid) {
		t.Errorf("old pid %d alive=%v, new pid %d alive=%v", old, pidAlive(old), h.pid, pidAlive(h.pid))
	}
	if got := fileText(t, h.file); got != "good " {
		t.Errorf("installed = %q, want the new version", got)
	}
}

// A new version that crashes, or runs but never says it is up, is taken out
// and the previous one runs again.
func TestFinishInstallPutsThePreviousVersionBack(t *testing.T) {
	for how, says := range map[string]string{
		"crash":  "", // seen for an instant or not at all, by chance
		"silent": "it was running but not ready",
	} {
		t.Run(how, func(t *testing.T) {
			h, plan := swapped(t, "good", how)
			times := testInstallTimes
			if how == "silent" {
				times.up = 1200 * time.Millisecond
			} else {
				// A crash is given up on long before the deadline.
				times.up, times.gone = time.Minute, 700*time.Millisecond
			}
			began := time.Now()
			res := finishInstall(h, plan, times, io.Discard)
			if took := time.Since(began); took > 20*time.Second {
				t.Errorf("gave up after %s", took)
			}
			if res.State != installKept || !strings.Contains(res.Error, says) || !strings.Contains(res.Error, "0.2.0 did not start") {
				t.Fatalf("result = %+v, want kept, saying %q", res, says)
			}
			if got := fileText(t, h.file); got != "good" {
				t.Errorf("installed = %q, want the previous version", got)
			}
			if strings.Join(h.starts, " ") != how+" good" {
				t.Errorf("started %q, want the new version once, then the previous one", h.starts)
			}
			if publishedPID(h.support) != h.pid || !pidAlive(h.pid) {
				t.Error("the previous version is not running")
			}
		})
	}
}

func TestAppFinishInstallKeepsEarlierCopies(t *testing.T) {
	h, plan := swapped(t, "good", "crash")
	earlier := filepath.Join(filepath.Dir(h.file), stagingPrefix+"earlier")
	work := filepath.Join(h.support, "updates", finisherPrefix+"1")
	for _, dir := range []string{earlier, work} {
		if err := os.MkdirAll(dir, 0o700); err != nil {
			t.Fatal(err)
		}
	}
	plan.Leftovers = []string{earlier}
	data, err := json.Marshal(plan)
	if err != nil {
		t.Fatal(err)
	}
	path := filepath.Join(work, "plan.json")
	if err := os.WriteFile(path, data, 0o600); err != nil {
		t.Fatal(err)
	}
	was := liveInstallTimes
	liveInstallTimes = testInstallTimes
	defer func() { liveInstallTimes = was }()
	if err := runAppFinishInstall([]string{path}, appEnv{stderr: io.Discard, host: func(string, string) (appHost, error) { return h, nil }}); err != nil {
		t.Fatal(err)
	}
	if got := fileText(t, filepath.Join(h.support, "updates", appInstallRecord)); !strings.Contains(got, installKept) {
		t.Errorf("recorded %s", got)
	}
	if _, err := os.Stat(earlier); err != nil {
		t.Errorf("an earlier install's folder went with an update that did not start: %v", err)
	}
}

// An app that will not quit keeps running as the version it is, and that
// version is what stays installed.
func TestFinishInstallLeavesAnAppThatDoesNotQuit(t *testing.T) {
	h, plan := swapped(t, "deaf", "good")
	old := h.pid
	times := testInstallTimes
	times.quit = 300 * time.Millisecond
	res := finishInstall(h, plan, times, io.Discard)
	if res.State != installKept || !strings.Contains(res.Error, "did not quit") {
		t.Fatalf("result = %+v", res)
	}
	if len(h.starts) != 0 || !pidAlive(old) || fileText(t, h.file) != "deaf" {
		t.Errorf("starts %q, old alive %v, installed %q", h.starts, pidAlive(old), fileText(t, h.file))
	}
}

// When the previous version cannot be put back, the record says where it is.
func TestFinishInstallSaysWhereThePreviousVersionIs(t *testing.T) {
	h, plan := swapped(t, "good", "crash")
	times := testInstallTimes
	times.up = 300 * time.Millisecond
	real := plan.Previous
	plan.Previous = filepath.Join(plan.Staging, "gone")
	res := finishInstall(h, plan, times, io.Discard)
	if res.State != installFailed || !strings.Contains(res.Error, plan.Previous) {
		t.Fatalf("result = %+v", res)
	}
	if fileText(t, real) != "good" || fileText(t, h.file) != "crash" {
		t.Error("a file moved in a failed exchange")
	}
}

// installFixture is `app install`'s first half around a stand-in app.
func installFixture(t *testing.T) (appEnv, *standInHost, appDownloadResult) {
	t.Helper()
	dir := t.TempDir()
	support := filepath.Join(dir, "support")
	if err := os.MkdirAll(filepath.Join(support, "updates"), 0o700); err != nil {
		t.Fatal(err)
	}
	h := &standInHost{t: t, file: filepath.Join(dir, "app"), support: support}
	release := filepath.Join(dir, "release")
	for path, text := range map[string]string{h.file: "good", release: "good "} {
		if err := os.WriteFile(path, []byte(text), 0o700); err != nil {
			t.Fatal(err)
		}
	}
	env := appEnv{appSupport: support, stderr: io.Discard, exe: func() (string, error) { return release, nil }}
	return env, h, appDownloadResult{Version: "0.2.0", Path: release, Kind: "zip"}
}

// beside lists what an install left next to the app and in updates/.
func beside(t *testing.T, h *standInHost) []string {
	t.Helper()
	var left []string
	for _, pattern := range []string{filepath.Join(filepath.Dir(h.file), ".*"), filepath.Join(h.support, "updates", "*")} {
		found, err := filepath.Glob(pattern)
		if err != nil {
			t.Fatal(err)
		}
		for _, p := range found {
			left = append(left, filepath.Base(p))
		}
	}
	return left
}

func TestInstallWithBranchKitNotRunning(t *testing.T) {
	env, h, file := installFixture(t)
	res, finisher, err := swapInstalledApp(env, h, file, "0.1.0")
	if err != nil {
		t.Fatal(err)
	}
	if finisher != nil || res.State != installDone || len(h.starts) != 0 {
		t.Errorf("a stopped app was restarted: %+v, starts %q", res, h.starts)
	}
	if fileText(t, h.file) != "good " {
		t.Error("the new version is not in place")
	}
	if left := beside(t, h); len(left) != 0 {
		t.Errorf("left behind: %v", left)
	}
}

func TestInstallHandsTheRestartOver(t *testing.T) {
	env, h, file := installFixture(t)
	if err := h.start(appProcess{}); err != nil {
		t.Fatal(err)
	}
	earlier := filepath.Join(filepath.Dir(h.file), stagingPrefix+"earlier")
	if err := os.Mkdir(earlier, 0o700); err != nil {
		t.Fatal(err)
	}
	res, finisher, err := swapInstalledApp(env, h, file, "0.1.0")
	if err != nil || finisher == nil {
		t.Fatalf("finisher %v, err %v", finisher != nil, err)
	}
	if err := finisher(); err != nil {
		t.Fatal(err)
	}
	if res.State != installRestarting || !pidAlive(h.pid) {
		t.Errorf("state %q, app alive %v: the first process stops nothing", res.State, pidAlive(h.pid))
	}
	if len(h.argv) != 4 || h.argv[1] != "app" || h.argv[2] != "finish-install" {
		t.Fatalf("second process = %q", h.argv)
	}
	if fi, err := os.Stat(h.argv[0]); err != nil || fi.Mode().Perm() != 0o700 {
		t.Errorf("its program: %v, %v", fi, err)
	}
	var plan installPlan
	if err := json.Unmarshal([]byte(fileText(t, h.argv[3])), &plan); err != nil {
		t.Fatal(err)
	}
	if len(plan.Leftovers) != 1 || plan.Leftovers[0] != earlier {
		t.Errorf("earlier installs' folders = %q, want %s alone", plan.Leftovers, earlier)
	}
	if plan.App.PID != h.pid || plan.Target != h.file || fileText(t, plan.Previous) != "good" || plan.AppSupport != h.support {
		t.Errorf("plan = %+v", plan)
	}
}

// Whatever goes wrong before the restart is handed over, the installed app
// is untouched and nothing is left beside it.
func TestInstallFailuresLeaveTheInstalledApp(t *testing.T) {
	check := func(t *testing.T, h *standInHost, err error, says string) {
		t.Helper()
		if err == nil || !strings.Contains(err.Error(), says) {
			t.Errorf("error = %v, want %q", err, says)
		}
		if fileText(t, h.file) != "good" {
			t.Error("the installed app changed")
		}
		for _, name := range beside(t, h) {
			if name != appInstallLog {
				t.Errorf("left behind: %s", name)
			}
		}
	}
	t.Run("the update is refused", func(t *testing.T) {
		env, h, file := installFixture(t)
		file.Path += "-missing"
		_, _, err := swapInstalledApp(env, h, file, "0.1.0")
		check(t, h, err, "no such file")
	})
	t.Run("the second process cannot be prepared", func(t *testing.T) {
		env, h, file := installFixture(t)
		if err := h.start(appProcess{}); err != nil {
			t.Fatal(err)
		}
		env.exe = func() (string, error) { return "", errors.New("no program") }
		_, _, err := swapInstalledApp(env, h, file, "0.1.0")
		check(t, h, err, "no program")
	})
	t.Run("the second process cannot be started", func(t *testing.T) {
		env, h, file := installFixture(t)
		if err := h.start(appProcess{}); err != nil {
			t.Fatal(err)
		}
		h.detachE = errors.New("no session")
		_, finisher, err := swapInstalledApp(env, h, file, "0.1.0")
		if err != nil {
			t.Fatal(err)
		}
		check(t, h, finisher(), "no session")
		if !pidAlive(h.pid) {
			t.Error("the app was stopped")
		}
	})
}

// lostHost cannot start the second process, and loses the previous version.
type lostHost struct{ *standInHost }

func (h lostHost) detach(argv []string, _ *os.File, _ appProcess) error {
	staged, _ := filepath.Glob(filepath.Join(filepath.Dir(h.file), stagingPrefix+"*", "*"))
	for _, p := range staged {
		os.RemoveAll(p)
	}
	return errors.New("no session")
}

// The one failure that leaves something changed is told apart from the rest:
// it has a result, printed and recorded, and no plan says a restart is under
// way.
func TestAppInstallSaysWhenThePreviousVersionIsNotBack(t *testing.T) {
	r := newAppRelease(t, nil)
	var out bytes.Buffer
	env, h := releaseInstall(t, r, &out)
	// Asked first where the app is, then for a program to copy.
	installed := env.exe
	env.host = func(string, string) (appHost, error) {
		installed = os.Executable
		return lostHost{h}, nil
	}
	env.exe = func() (string, error) { return installed() }
	if err := h.start(appProcess{}); err != nil {
		t.Fatal(err)
	}
	err := runAppInstall([]string{"--current", "0.1.0", "--progress"}, env)
	if !errors.Is(err, errNotPutBack) || !strings.Contains(err.Error(), "no session") {
		t.Fatalf("error = %v", err)
	}
	lines := strings.Split(strings.TrimSpace(out.String()), "\n")
	var printed, recorded appInstallResult
	if err := json.Unmarshal([]byte(lines[len(lines)-1]), &printed); err != nil {
		t.Fatal(err)
	}
	updates := filepath.Join(h.support, "updates")
	if err := json.Unmarshal([]byte(fileText(t, filepath.Join(updates, appInstallRecord))), &recorded); err != nil {
		t.Fatal(err)
	}
	if printed != recorded || printed.State != installFailed || printed.Error != err.Error() {
		t.Errorf("printed %+v, recorded %+v", printed, recorded)
	}
	if restartPending(updates) {
		t.Error("the next install would wait for a restart nobody makes")
	}
}

func TestExchangePaths(t *testing.T) {
	dir := t.TempDir()
	a, b := filepath.Join(dir, "a"), filepath.Join(dir, "b")
	for _, p := range []string{a, b} {
		if err := os.MkdirAll(filepath.Join(p, "Contents"), 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(filepath.Join(p, "Contents", "name"), []byte(filepath.Base(p)), 0o644); err != nil {
			t.Fatal(err)
		}
	}
	if err := exchangePaths(a, b); err != nil {
		t.Fatal(err)
	}
	if fileText(t, filepath.Join(a, "Contents", "name")) != "b" || fileText(t, filepath.Join(b, "Contents", "name")) != "a" {
		t.Error("the two folders were not exchanged")
	}
	if err := exchangePaths(a, filepath.Join(dir, "missing")); err == nil {
		t.Error("exchanged with nothing")
	}
	if fileText(t, filepath.Join(a, "Contents", "name")) != "b" {
		t.Error("a failed exchange moved the target")
	}
	if entries, _ := os.ReadDir(dir); len(entries) != 2 {
		t.Errorf("left %d entries, want 2", len(entries))
	}
}

func TestFindAppInstall(t *testing.T) {
	const mount = "/tmp/.mount_BranchAbC"
	image := map[string]string{"APPIMAGE": "/home/t/BranchKit.AppImage", "APPDIR": mount}
	for name, tc := range map[string]struct {
		goos, exe string
		env       map[string]string
		readOnly  string
		apply     string
		target    string
		says      string
	}{
		"mac": {goos: "darwin", exe: "/Applications/BranchKit.app/Contents/Resources/branchkit-cli",
			apply: applySelf, target: "/Applications/BranchKit.app"},
		"mac, renamed": {goos: "darwin", exe: "/Users/t/Apps/Voice.app/Contents/Resources/branchkit-cli",
			apply: applySelf, target: "/Users/t/Apps/Voice.app"},
		"mac, opened where it was downloaded": {goos: "darwin",
			exe:   "/private/var/folders/x/T/AppTranslocation/4F/d/BranchKit.app/Contents/Resources/branchkit-cli",
			apply: applyManual, says: "move BranchKit.app to Applications"},
		"mac, another account's": {goos: "darwin", exe: "/Applications/BranchKit.app/Contents/Resources/branchkit-cli",
			readOnly: "/Applications/BranchKit.app", apply: applyManual, says: "cannot change"},
		"mac, from the disk image": {goos: "darwin", exe: "/Volumes/BranchKit/BranchKit.app/Contents/Resources/branchkit-cli",
			readOnly: "/Volumes/BranchKit", apply: applyManual, says: "cannot change"},
		"mac, a CLI on its own": {goos: "darwin", exe: "/usr/local/bin/branchkit-cli", apply: applyManual, says: "not inside BranchKit.app"},
		"AppImage": {goos: "linux", exe: mount + "/usr/bin/branchkit-cli", env: image,
			apply: applySelf, target: "/home/t/BranchKit.AppImage"},
		"AppImage in a folder of root's": {goos: "linux", exe: mount + "/usr/bin/branchkit-cli", env: image,
			readOnly: "/home/t", apply: applyManual, says: "cannot change"},
		// A terminal some other AppImage opened hands on that program's
		// variables; its file must never be taken for BranchKit's.
		"package, in another AppImage's terminal": {goos: "linux", exe: "/usr/bin/branchkit-cli",
			env:   map[string]string{"APPIMAGE": "/home/t/Editor.AppImage", "APPDIR": "/tmp/.mount_EditorXyZ"},
			apply: applyPackageManager, says: ".deb or .rpm"},
		"package": {goos: "linux", exe: "/usr/bin/branchkit-cli", apply: applyPackageManager, says: ".deb or .rpm"},
		"unpacked AppImage": {goos: "linux", exe: "/home/t/squashfs-root/usr/bin/branchkit-cli",
			apply: applyManual, says: "not from an installed BranchKit"},
		"windows": {goos: "windows", exe: `C:\BranchKit\branchkit-cli.exe`, apply: applyManual, says: "cannot install its own updates"},
	} {
		t.Run(name, func(t *testing.T) {
			got := findAppInstall(appEnv{goos: tc.goos,
				getenv:   func(k string) string { return tc.env[k] },
				exe:      func() (string, error) { return tc.exe, nil },
				writable: func(p string) bool { return p != tc.readOnly },
			})
			if got.apply != tc.apply || got.target != tc.target || !strings.Contains(got.why, tc.says) {
				t.Errorf("got %+v", got)
			}
			if got.apply != applySelf && !strings.Contains(got.why, releasesPage) {
				t.Errorf("%q does not say where the new version is", got.why)
			}
		})
	}
}

// $APPDIR as the runtime wrote it, through a temp folder that is a link.
func TestFindAppInstallThroughALink(t *testing.T) {
	real, err := filepath.EvalSymlinks(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	link := filepath.Join(t.TempDir(), "tmp")
	if err := os.Symlink(real, link); err != nil {
		t.Fatal(err)
	}
	got := findAppInstall(appEnv{goos: "linux",
		getenv: func(k string) string {
			return map[string]string{"APPIMAGE": "/home/t/BranchKit.AppImage", "APPDIR": link}[k]
		},
		exe:      func() (string, error) { return filepath.Join(real, "usr", "bin", "branchkit-cli"), nil },
		writable: func(string) bool { return true },
	})
	if got.apply != applySelf || got.target != "/home/t/BranchKit.AppImage" {
		t.Errorf("got %+v", got)
	}
}

// An install that cannot happen here says so before asking GitHub anything.
func TestAppInstallRefusesBeforeAnyRequest(t *testing.T) {
	r := newAppRelease(t, nil)
	client, requested := r.feed.serve(t)
	env := r.env(t, client, t.TempDir(), io.Discard)
	env.goos = "linux"
	env.exe = func() (string, error) { return "/usr/bin/branchkit-cli", nil }
	if err := runAppInstall([]string{"--current", "0.1.0"}, env); err == nil || !strings.Contains(err.Error(), ".deb or .rpm") {
		t.Errorf("a package install: %v", err)
	}
	for _, args := range [][]string{{"--current", "0.1.0", "--kind", "dmg"}, {"--allow-downgrade"}} {
		if err := runAppInstall(args, env); err == nil || !strings.Contains(err.Error(), "for app download") {
			t.Errorf("%v: %v", args, err)
		}
	}
	if len(*requested) != 0 {
		t.Errorf("asked GitHub for %v", *requested)
	}
}

// releaseInstall is a Mac with BranchKit 0.1.0 installed and r published.
func releaseInstall(t *testing.T, r *appRelease, out io.Writer) (appEnv, *standInHost) {
	t.Helper()
	client, _ := r.feed.serve(t)
	dir := t.TempDir()
	h := &standInHost{t: t, file: filepath.Join(dir, "BranchKit.app"), support: filepath.Join(dir, "support")}
	if err := os.WriteFile(h.file, []byte("good"), 0o700); err != nil {
		t.Fatal(err)
	}
	env := r.env(t, client, h.support, out)
	env.exe = func() (string, error) {
		return filepath.Join(h.file, "Contents", "Resources", "branchkit-cli"), nil
	}
	env.writable = func(string) bool { return true }
	env.host = func(kind, target string) (appHost, error) {
		if kind != "zip" || target != h.file {
			t.Errorf("host for %s %s", kind, target)
		}
		return h, nil
	}
	return env, h
}

// The whole first half against a fake GitHub: verified, put in place, and
// updates/ left with nothing to install. A second one at the same time is
// turned away, and what an interrupted one left is cleared.
func TestAppInstallFromARelease(t *testing.T) {
	r := newAppRelease(t, nil)
	var out bytes.Buffer
	env, h := releaseInstall(t, r, &out)
	bundle, support := h.file, h.support
	stale := filepath.Join(filepath.Dir(bundle), stagingPrefix+"stale")
	if err := os.MkdirAll(filepath.Join(support, "updates", finisherPrefix+"stale"), 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.Mkdir(stale, 0o700); err != nil {
		t.Fatal(err)
	}

	unlock, err := lockInstall(filepath.Join(support, "updates", appInstallLock), 0)
	if err != nil {
		t.Fatal(err)
	}
	if err := runAppInstall([]string{"--current", "0.1.0"}, env); err == nil || !strings.Contains(err.Error(), "another BranchKit update") {
		t.Errorf("beside another install: %v", err)
	}
	unlock()

	h.refuse = errors.New("it does not run here")
	if err := runAppInstall([]string{"--current", "0.1.0"}, env); !errors.Is(err, h.refuse) {
		t.Errorf("a refused update: %v", err)
	}
	h.refuse = nil

	if err := runAppInstall([]string{"--current", "0.1.0"}, env); err != nil {
		t.Fatal(err)
	}
	var res appInstallResult
	if err := json.Unmarshal(out.Bytes(), &res); err != nil {
		t.Fatalf("%v\n%s", err, out.String())
	}
	if res.State != installDone || res.From != "0.1.0" || res.To != "0.2.0" || res.Path != bundle {
		t.Errorf("printed %+v", res)
	}
	if fileText(t, bundle) != string(r.zipped) {
		t.Error("the release's file is not in place")
	}
	// Earlier installs' folders stay: nothing has shown that this version
	// starts, and one of them can hold the last that did.
	if left := beside(t, h); strings.Join(left, " ") != filepath.Base(stale)+" "+finisherPrefix+"stale "+appInstallLock+" "+appInstallRecord {
		t.Errorf("left behind: %v", left)
	}
	if got := fileText(t, filepath.Join(support, "updates", appInstallRecord)); strings.TrimSpace(got) != strings.TrimSpace(out.String()) {
		t.Errorf("recorded %s, printed %s", got, out.String())
	}

	// A restart in progress is left to end; one long cut off is no obstacle.
	work := filepath.Join(support, "updates", finisherPrefix+"1")
	if err := os.Mkdir(work, 0o700); err != nil {
		t.Fatal(err)
	}
	plan := filepath.Join(work, "plan.json")
	if err := os.WriteFile(plan, []byte("{}"), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := runAppInstall([]string{"--current", "0.1.0"}, env); !errors.Is(err, errInstallBusy) {
		t.Errorf("during a restart: %v", err)
	}
	if _, err := os.Stat(plan); err != nil {
		t.Errorf("another install's plan: %v", err)
	}
	old := time.Now().Add(-time.Hour)
	if err := os.Chtimes(plan, old, old); err != nil {
		t.Fatal(err)
	}
	if err := runAppInstall([]string{"--current", "0.1.0"}, env); err != nil {
		t.Errorf("after a restart that was cut off: %v", err)
	}
}

// The second process as the first starts it: it records the result and
// clears up, and it deletes nothing when handed a plan from anywhere else.
func TestAppFinishInstall(t *testing.T) {
	h, plan := swapped(t, "good", "good ")
	env := appEnv{stderr: io.Discard, host: func(kind, target string) (appHost, error) { return h, nil }}
	save := func(dir string, p installPlan) string {
		t.Helper()
		if err := os.MkdirAll(dir, 0o700); err != nil {
			t.Fatal(err)
		}
		data, err := json.Marshal(p)
		if err != nil {
			t.Fatal(err)
		}
		path := filepath.Join(dir, "plan.json")
		if err := os.WriteFile(path, data, 0o600); err != nil {
			t.Fatal(err)
		}
		return path
	}
	updates := filepath.Join(h.support, "updates")
	elsewhere := plan
	elsewhere.Staging = filepath.Dir(h.file)
	greedy := plan
	greedy.Leftovers = []string{h.support}
	for name, path := range map[string]string{
		"a plan outside updates":  save(filepath.Join(t.TempDir(), finisherPrefix+"1"), plan),
		"a plan in updates":       save(updates, plan),
		"staging that is not one": save(filepath.Join(updates, finisherPrefix+"2"), elsewhere),
		"leftovers that are not":  save(filepath.Join(updates, finisherPrefix+"4"), greedy),
	} {
		if err := runAppFinishInstall([]string{path}, env); err == nil || !strings.Contains(err.Error(), "is not a plan") {
			t.Errorf("%s: %v", name, err)
		}
		if _, err := os.Stat(path); err != nil {
			t.Errorf("%s was deleted: %v", name, err)
		}
	}
	if !pidAlive(plan.App.PID) {
		t.Fatal("a refused plan stopped the app")
	}

	staged := filepath.Join(updates, "0.2.0")
	if err := os.Mkdir(staged, 0o700); err != nil {
		t.Fatal(err)
	}
	// Once the new version has come up, earlier installs' folders go too.
	earlier := filepath.Join(filepath.Dir(h.file), stagingPrefix+"earlier")
	if err := os.Mkdir(earlier, 0o700); err != nil {
		t.Fatal(err)
	}
	plan.Leftovers = []string{earlier}
	path := save(filepath.Join(updates, finisherPrefix+"3"), plan)
	if err := runAppFinishInstall([]string{path}, env); err != nil {
		t.Fatal(err)
	}
	var res appInstallResult
	if err := json.Unmarshal([]byte(fileText(t, filepath.Join(updates, appInstallRecord))), &res); err != nil {
		t.Fatal(err)
	}
	if res.State != installDone || res.To != "0.2.0" || res.Error != "" {
		t.Errorf("recorded %+v", res)
	}
	for _, gone := range []string{plan.Staging, staged, filepath.Dir(path), earlier} {
		if _, err := os.Stat(gone); !os.IsNotExist(err) {
			t.Errorf("%s is still there (%v)", gone, err)
		}
	}
}

func TestLockInstallWaits(t *testing.T) {
	path := filepath.Join(t.TempDir(), appInstallLock)
	unlock, err := lockInstall(path, 0)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := lockInstall(path, 0); err == nil {
		t.Fatal("two holders")
	}
	time.AfterFunc(150*time.Millisecond, unlock)
	again, err := lockInstall(path, 5*time.Second)
	if err != nil {
		t.Fatal(err)
	}
	again()
	again()
}

func TestPIDOfProgram(t *testing.T) {
	const app = "/Applications/My Apps/BranchKit.app/Contents/MacOS/BranchKit"
	ps := "  502   300     1 " + app + "\n" + // another account's
		"  501   311     1 " + app + "-helper\n" +
		"  501   312  4242 /Applications/My Apps/BranchKit.app/Contents/Resources/branchkit-cli\n" +
		"  501    90  4242 " + app + "\n" + // children on their way to being plugins
		"  501  4242     1 " + app + "\n" +
		"  501  4243  4242 " + app + "\n"
	for _, tc := range []struct {
		uid    int
		path   string
		pid    int
		others bool
	}{
		{501, app, 4242, true},
		{503, app, 0, true},
		{501, app + "-helper", 311, false},
		{501, app + "-other", 0, false},
	} {
		if pid, others := pidOfProgram(ps, tc.uid, tc.path); pid != tc.pid || others != tc.others {
			t.Errorf("uid %d, %s: %d, %v, want %d, %v", tc.uid, filepath.Base(tc.path), pid, others, tc.pid, tc.others)
		}
	}
}

func TestServiceEnvironment(t *testing.T) {
	got := serviceEnvironment([]string{
		"XDG_DATA_HOME=/home/t/data", "APPIMAGE_EXTRACT_AND_RUN=1", "TWO=a=b\nc", "EMPTY=",
		"APPIMAGE=/home/t/Old.AppImage", "APPDIR=/tmp/.mount_x", "INVOCATION_ID=1", "NOTIFY_SOCKET=/x",
		"BASH_FUNC_which%%=() { :; }", "LESS_TERMCAP_mb=\x1b[1m", "LATIN=\xe9", "nothing",
	})
	want := []string{"XDG_DATA_HOME=/home/t/data", "APPIMAGE_EXTRACT_AND_RUN=1", "TWO=a=b\nc", "EMPTY="}
	if strings.Join(got, "|") != strings.Join(want, "|") {
		t.Errorf("got %q, want %q", got, want)
	}
}

func TestSystemAtLeast(t *testing.T) {
	for _, tc := range []struct {
		has, needs string
		want       bool
	}{
		{"15.5", "14.0", true}, {"14", "14.0", true}, {"14.0.1", "14.0", true}, {"27.3.1", "27.3", true},
		{"14.6", "15.0", false}, {"26.4", "27", false}, {"9.9", "10.0", false}, {"15.5", "", false},
	} {
		if got := systemAtLeast(tc.has, tc.needs); got != tc.want {
			t.Errorf("systemAtLeast(%q, %q) = %v", tc.has, tc.needs, got)
		}
	}
}

// A /proc holding BranchKit from the AppImage, the copy of itself it runs to
// confine a plugin, the .deb's BranchKit, and another AppImage.
func TestAppImageProcess(t *testing.T) {
	const image = "/home/t/Apps/BranchKit.AppImage"
	proc := t.TempDir()
	add := func(pid, parent int, exe, appimage, cgroup string) {
		dir := filepath.Join(proc, strconv.Itoa(pid))
		if err := os.Mkdir(dir, 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.Symlink(exe, filepath.Join(dir, "exe")); err != nil {
			t.Fatal(err)
		}
		for name, body := range map[string]string{
			"environ": "HOME=/home/t\x00APPIMAGE=" + appimage + "\x00",
			"stat":    fmt.Sprintf("%d (branch (kit) x) S %d 1 1 0", pid, parent),
			"cgroup":  cgroup + "\n",
		} {
			if err := os.WriteFile(filepath.Join(dir, name), []byte(body), 0o644); err != nil {
				t.Fatal(err)
			}
		}
	}
	const service = "0::/user.slice/user-1000.slice/user@1000.service/app.slice/app-com.branchkit.BranchKit.service"
	add(40, 1, "/usr/lib/branchkit/branchkit", "", service)
	add(50, 1, "/tmp/.mount_Editor/usr/bin/editor", "/home/t/Editor.AppImage", "0::/x.scope")
	add(61, 60, "/tmp/.mount_Branch/usr/lib/branchkit/branchkit", image, service)
	add(60, 1, "/tmp/.mount_Branch/usr/lib/branchkit/branchkit", image, service)
	add(62, 60, "/tmp/.mount_Branch/usr/lib/branchkit/mic_source", image, service)

	got, ok, err := appImageProcess(proc, os.Getuid(), image)
	if err != nil || !ok || got != (appProcess{PID: 60, Unit: appUnit, InService: true}) {
		t.Errorf("found %+v, %v, %v", got, ok, err)
	}
	// Started in a terminal that is a service: never that service's to stop.
	const other = "/home/t/Downloads/BranchKit.AppImage"
	add(70, 1, "/tmp/.mount_BranchX/usr/lib/branchkit/branchkit", other, "0::/user.slice/user-1000.slice/user@1000.service/app.slice/app-Alacritty@5f.service")
	if got, ok, err := appImageProcess(proc, os.Getuid(), other); err != nil || !ok || got != (appProcess{PID: 70, InService: true}) {
		t.Errorf("in a terminal: %+v, %v, %v", got, ok, err)
	}
	if _, ok, _ := appImageProcess(proc, os.Getuid(), "/home/t/Other/BranchKit.AppImage"); ok {
		t.Error("found an app started from another file")
	}
	if _, ok, _ := appImageProcess(proc, os.Getuid()+1, image); ok {
		t.Error("found another account's app")
	}
}

func TestServiceOf(t *testing.T) {
	for cgroup, want := range map[string]string{
		"0::/user.slice/app.slice/app-com.branchkit.BranchKit.service\n":        "app-com.branchkit.BranchKit.service",
		"0::/user.slice/app.slice/app-gnome-com.branchkit.BranchKit-12.scope\n": "",
		"0::/user.slice/session-8.scope\n":                                      "",
		"":                                                                      "",
		"0::/user.slice/user@1000.service/app.slice/app-Alacritty@5f.service\n":               "app-Alacritty@5f.service",
		"12:pids:/user.slice/user@1000.service\n1:name=systemd:/user.slice/session-8.scope\n": "",
		"12:pids:/user.slice\n1:name=systemd:/user.slice/app.slice/" + appUnit + "\n0::/\n":   appUnit,
	} {
		if got := serviceOf(cgroup); got != want {
			t.Errorf("%q = %q, want %q", cgroup, got, want)
		}
	}
}

func TestAppImagePrepare(t *testing.T) {
	dir := t.TempDir()
	installed := filepath.Join(dir, "BranchKit-0.1.0.AppImage")
	if err := os.WriteFile(installed, []byte("old"), 0o755); err != nil {
		t.Fatal(err)
	}
	var broken error
	prepare := func(body, digest string) (string, error) {
		staging, file := t.TempDir(), filepath.Join(t.TempDir(), "BranchKit-0.2.0-x86_64.AppImage")
		if err := os.WriteFile(file, []byte(body), 0o600); err != nil {
			t.Fatal(err)
		}
		if digest == "" {
			digest = sha256HexBytes([]byte(body))
		}
		return appImage{file: installed, check: func(string) error { return broken }}.prepare(appDownloadResult{Path: file, SHA256: digest}, staging)
	}
	good := "\x7fELF\x02\x01\x01\x00AI\x02\x00\x00\x00\x00\x00 the rest"
	next, err := prepare(good, "")
	if err != nil {
		t.Fatal(err)
	}
	fi, err := os.Stat(next)
	if err != nil || fi.Mode().Perm() != 0o755 || filepath.Base(next) != "BranchKit-0.1.0.AppImage" {
		t.Errorf("prepared %s, %v, %v: want the installed name and mode", next, fi, err)
	}
	broken = errors.New("it does not run")
	if _, err := prepare(good, ""); err != broken {
		t.Errorf("one that does not run: %v", err)
	}
	broken = nil
	if _, err := prepare(good, strings.Repeat("0", 64)); err == nil || !strings.Contains(err.Error(), "changed after") {
		t.Errorf("a file that changed: %v", err)
	}
	for _, body := range []string{"short", "\x7fELF\x02\x01\x01\x00\x00\x00\x00\x00 a plain program", "PK\x03\x04 and a zip"} {
		if _, err := prepare(body, ""); err == nil || !strings.Contains(err.Error(), "not an AppImage") {
			t.Errorf("%q: %v", body, err)
		}
	}
}

func TestCheckRuns(t *testing.T) {
	dir := t.TempDir()
	program := func(name, body string) string {
		path := filepath.Join(dir, name)
		if err := os.WriteFile(path, []byte("#!/bin/sh\n"+body+"\n"), 0o700); err != nil {
			t.Fatal(err)
		}
		return path
	}
	t.Setenv("APPIMAGE", "/home/t/Old.AppImage")
	if err := checkRuns(program("good", `[ "$1" = --check-operations ] && [ -z "$APPIMAGE" ]`)); err != nil {
		t.Errorf("one that answers: %v", err)
	}
	err := checkRuns(program("bad", "echo libfoo.so.1: not found >&2; exit 127"))
	if err == nil || !strings.Contains(err.Error(), "does not run on this computer") || !strings.Contains(err.Error(), "libfoo.so.1") {
		t.Errorf("one that fails: %v", err)
	}
	if err := checkRuns(filepath.Join(dir, "missing")); err == nil {
		t.Error("one that is not there passed")
	}
}

// steps takes what `app install --progress` prints, and runs act when a
// phase is first seen.
type steps struct {
	bytes.Buffer
	seen []string
	act  func(phase string) error
}

func (s *steps) Write(p []byte) (int, error) {
	var line appProgress
	if err := json.Unmarshal(p, &line); err != nil {
		return 0, fmt.Errorf("%q is not one line of JSON: %w", p, err)
	}
	if line.Phase != "" && (len(s.seen) == 0 || s.seen[len(s.seen)-1] != line.Phase) {
		s.seen = append(s.seen, line.Phase)
		if s.act != nil {
			if err := s.act(line.Phase); err != nil {
				return 0, err
			}
		}
	}
	return s.Buffer.Write(p)
}

func TestAppInstallReportsProgress(t *testing.T) {
	r := newAppRelease(t, nil)
	out := &steps{}
	env, h := releaseInstall(t, r, out)
	if err := runAppInstall([]string{"--progress", "--current", "0.1.0"}, env); err != nil {
		t.Fatal(err)
	}
	if got := strings.Join(out.seen, " "); got != "checking downloading preparing installing" {
		t.Errorf("phases %q", got)
	}
	lines := strings.Split(strings.TrimSpace(out.String()), "\n")
	var res appInstallResult
	if err := json.Unmarshal([]byte(lines[len(lines)-1]), &res); err != nil || res.State != installDone || res.To != "0.2.0" {
		t.Errorf("last line %q: %+v, %v", lines[len(lines)-1], res, err)
	}
	size := strconv.Itoa(len(r.zipped))
	if whole := `{"phase":"downloading","done":` + size + `,"total":` + size + `}`; !strings.Contains(out.String(), whole+"\n") {
		t.Errorf("no %s in\n%s", whole, out)
	}
	if fileText(t, h.file) != string(r.zipped) {
		t.Error("the release's file is not in place")
	}
}

// Asked to stop, by a signal or because its reader is gone, the install
// changes nothing and leaves nothing beside the app, right up to the
// exchange. After that it runs to its end.
func TestAppInstallStops(t *testing.T) {
	gone := errors.New("broken pipe")
	for _, phase := range []string{phaseChecking, phaseDownloading, phasePreparing, phaseInstalling} {
		for how, act := range map[string]func() error{
			"signal":      func() error { return syscall.Kill(os.Getpid(), syscall.SIGTERM) },
			"reader gone": func() error { return gone },
		} {
			t.Run(phase+", "+how, func(t *testing.T) {
				r := newAppRelease(t, nil)
				if phase == phaseDownloading {
					r.feed.stall = r.zip // so that the stop finds it under way
				}
				out := &steps{act: func(p string) error {
					if p != phase {
						return nil
					}
					return act()
				}}
				env, h := releaseInstall(t, r, out)
				began := time.Now()
				err := runAppInstall([]string{"--current", "0.1.0", "--progress"}, env)
				if took := time.Since(began); took > 10*time.Second {
					t.Errorf("took %s to stop", took)
				}
				if phase == phaseInstalling && how == "signal" {
					if err != nil || fileText(t, h.file) != string(r.zipped) {
						t.Errorf("err %v, installed %q: past the exchange it finishes", err, fileText(t, h.file))
					}
					return
				}
				if !errors.Is(err, errInstallStopped) {
					t.Errorf("error = %v", err)
				}
				if fileText(t, h.file) != "good" {
					t.Error("the installed app changed")
				}
				for _, name := range beside(t, h) {
					if name != appInstallLock && name != "0.2.0" {
						t.Errorf("left behind: %s", name)
					}
				}
				if parts, _ := filepath.Glob(filepath.Join(h.support, "updates", "*", ".*")); len(parts) != 0 {
					t.Errorf("partial downloads left: %v", parts)
				}
			})
		}
	}
}

// A broken connection raises SIGPIPE as a reader that went away does, and is
// no reason to stop. Only Linux can fail this: on macOS Go passes the signal
// on for stdout and stderr alone.
func TestAppInstallOutlivesABrokenConnection(t *testing.T) {
	r := newAppRelease(t, nil)
	out := &steps{act: func(p string) error {
		if p == phaseDownloading || p == phasePreparing {
			return syscall.Kill(os.Getpid(), syscall.SIGPIPE)
		}
		return nil
	}}
	env, h := releaseInstall(t, r, out)
	if err := runAppInstall([]string{"--current", "0.1.0", "--progress"}, env); err != nil {
		t.Fatal(err)
	}
	if fileText(t, h.file) != string(r.zipped) {
		t.Error("the new version is not in place")
	}
}
