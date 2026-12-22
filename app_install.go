package main

// `branchkit-cli app install`: put a verified BranchKit release in place of
// the installed app and restart it as the new version.
//
// The order keeps a working BranchKit at every step:
//
//  1. Download and verify (downloadAppRelease), then prepare a complete new
//     copy in a hidden folder beside the installed one, so the swap is a
//     rename on one volume and a full disk fails here.
//  2. Exchange the two while the app still runs. It keeps running from its
//     old files, which move aside with it. The likeliest refusal (macOS or
//     a file's owner saying no) therefore reaches a person whose app is
//     still up.
//  3. A second process, `app finish-install`, stops the app, starts the new
//     version and waits for it to say it is up. This one cannot do it: it is
//     the app's child, and on Linux it ends with the app.
//  4. A new version that does not come up is exchanged back and the previous
//     one started. updates/last-install.json says which way it went.

import (
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"time"
)

const (
	// stagingPrefix starts the hidden folder beside the installed app that
	// holds the new version before the exchange and the previous one after.
	stagingPrefix = ".BranchKit-update-"
	// finisherPrefix starts the folder in updates/ that holds the second
	// process's program and its plan.
	finisherPrefix = "finish-"

	appInstallRecord = "last-install.json"
	appInstallLog    = "last-install.log"
	appInstallLock   = "install.lock"
)

// What became of an install.
const (
	// The new version is in place and its restart was handed on; the record
	// says how that ended.
	installRestarting = "restarting"
	// The new version is in place (and running, if BranchKit was).
	installDone = "installed"
	// The previous version is still the installed one; Error says why.
	installKept = "kept"
	// The new version is in place but did not start, and the previous one
	// could not be put back; Error says where it is.
	installFailed = "failed"
)

// appInstallResult is what `app install` prints, and what last-install.json
// holds once the install has ended.
type appInstallResult struct {
	State string `json:"state"`
	From  string `json:"from,omitempty"`
	To    string `json:"to"`
	Path  string `json:"path"` // the installed app
	Error string `json:"error,omitempty"`
	At    int64  `json:"at"` // unix seconds
}

// appProcess is the running BranchKit an install restarts.
type appProcess struct {
	PID int `json:"pid"`
	// Unit is BranchKit's own systemd user service when it runs as that, ""
	// otherwise. No other service is ever stopped: BranchKit started in a
	// terminal runs in the terminal's.
	Unit string `json:"unit,omitempty"`
	// InService: it runs in some systemd service, its own or not. What it
	// leaves behind there ends with that service.
	InService bool `json:"in_service,omitempty"`
}

// appHost is one kind of installed app: how its new version is prepared, and
// how the app is found, stopped and started. macApp and appImage are the two.
type appHost interface {
	// target is the installed app: the .app bundle, or the .AppImage file.
	target() string
	// prepare turns a verified release file into a complete copy of the new
	// version inside staging, and returns its path. It refuses a copy that
	// should not replace the installed one, or that does not run here
	// (checkRuns).
	prepare(file appDownloadResult, staging string) (string, error)
	// running finds this person's BranchKit started from target, if any.
	running() (appProcess, bool, error)
	stop(appProcess) error
	// start starts the app the way p was started.
	start(p appProcess) error
	// detach starts argv so that it outlives this process and p, its output
	// going to log.
	detach(argv []string, log *os.File, p appProcess) error
	// refused explains a failed exchange in words a person can act on.
	refused(err error) error
}

// installPlan is what the first process hands the second.
type installPlan struct {
	From       string     `json:"from"`
	To         string     `json:"to"`
	Kind       string     `json:"kind"`     // the release file's kind, which names the host
	Target     string     `json:"target"`   // the installed app, already the new version
	Previous   string     `json:"previous"` // the version it replaced
	Staging    string     `json:"staging"`  // the folder holding Previous
	AppSupport string     `json:"app_support"`
	App        appProcess `json:"app"`
	// Leftovers are earlier installs' folders (installLeftovers). They go
	// only once To has come up: one can hold the last version that worked,
	// or be what App runs from.
	Leftovers []string `json:"leftovers,omitempty"`
}

// folders says whether every folder the second process may delete is one
// app install makes: its own in updates/, and staging beside the target.
func (p installPlan) folders(updates, work string) bool {
	ours := func(dir string) bool {
		return filepath.Dir(dir) == updates && strings.HasPrefix(filepath.Base(dir), finisherPrefix)
	}
	staging := func(dir string) bool {
		return filepath.Dir(dir) == filepath.Dir(p.Target) && strings.HasPrefix(filepath.Base(dir), stagingPrefix)
	}
	for _, dir := range p.Leftovers {
		if !ours(dir) && !staging(dir) {
			return false
		}
	}
	return ours(work) && staging(p.Staging) && filepath.Dir(p.Previous) == p.Staging
}

// installTimes bounds the second process's waits.
type installTimes struct {
	// quit: how long the app may take to stop. It gives up on its own
	// shutdown after 6 s on macOS; systemd kills the service after 10 s.
	quit time.Duration
	// up: how long the new version may take to say it is running. A first
	// start after an update is scanned by the OS before it runs.
	up time.Duration
	// gone: how long nothing at all may be running before the new version
	// is given up on. Shorter than up, since the person is without BranchKit.
	gone time.Duration
	poll time.Duration
}

var liveInstallTimes = installTimes{quit: 30 * time.Second, up: 120 * time.Second, gone: 30 * time.Second, poll: 250 * time.Millisecond}

func runAppInstall(args []string, env appEnv) error {
	args = slices.Clone(args)
	if i := slices.Index(args, "--progress"); i >= 0 {
		args = slices.Delete(args, i, i+1)
		env.progress = progressLines(env.stdout)
	}
	opts, err := parseAppDownloadArgs(args, env)
	if err != nil {
		return err
	}
	if opts.kind != "" || opts.allowDowngrade {
		return fmt.Errorf("--kind and --allow-downgrade are for app download: an install takes this machine's update file, and only a newer one")
	}
	where := findAppInstall(env)
	if where.apply != applySelf {
		return errors.New(where.why)
	}
	host, err := env.host(where.kind, where.target)
	if err != nil {
		return err
	}
	env, done := env.stoppable()
	defer done()
	updates := filepath.Join(env.appSupport, "updates")
	if err := os.MkdirAll(updates, 0o700); err != nil {
		return err
	}
	unlock, err := lockInstall(filepath.Join(updates, appInstallLock), 0)
	if err != nil {
		return err
	}
	defer unlock()
	if restartPending(updates) {
		return errInstallBusy
	}

	if err := env.report(appProgress{Phase: phaseChecking}); err != nil {
		return err
	}
	file, err := downloadAppRelease(env, opts)
	if err != nil {
		return env.orStopped(err)
	}
	fmt.Fprintf(env.stderr, "Preparing BranchKit %s...\n", file.Version)
	if err := env.report(appProgress{Phase: phasePreparing}); err != nil {
		return err
	}
	result, finisher, err := swapInstalledApp(env, host, *file, opts.current)
	if err != nil {
		return err
	}
	if finisher != nil {
		// The last record is another install's; the second process writes
		// this one's. It waits for the lock.
		os.Remove(filepath.Join(updates, appInstallRecord))
		unlock()
		if err := finisher(); err != nil {
			if errors.Is(err, errNotPutBack) {
				// Not as it was, so it is recorded and printed: an error
				// with no result means that nothing changed.
				result.State, result.Error = installFailed, err.Error()
				if err := writeInstallRecord(updates, result); err != nil {
					fmt.Fprintf(env.stderr, "WARN: could not record the install: %v\n", err)
				}
				printInstallResult(env, result)
			}
			return err
		}
	} else {
		removeStagedReleases(updates)
		if err := writeInstallRecord(updates, result); err != nil {
			fmt.Fprintf(env.stderr, "WARN: could not record the install: %v\n", err)
		}
	}
	printInstallResult(env, result)
	return nil
}

func printInstallResult(env appEnv, result appInstallResult) {
	out, _ := json.MarshalIndent(result, "", "  ")
	if env.progress != nil {
		out, _ = json.Marshal(result) // one line, as every other
	}
	fmt.Fprintln(env.stdout, string(out))
}

// errNotPutBack: the new version is in place, could not be started, and could
// not be exchanged for the previous one again.
var errNotPutBack = errors.New("the previous version could not be put back")

// swapInstalledApp prepares the new version and exchanges it with the
// installed one. When BranchKit is running it also returns the step that
// hands the restart to the second process; that step puts the previous
// version back if it cannot. On any error but errNotPutBack the installed app
// is the one that was there, and nothing is left beside it.
func swapInstalledApp(env appEnv, host appHost, file appDownloadResult, from string) (result appInstallResult, finisher func() error, err error) {
	target := host.target()
	leftovers := installLeftovers(filepath.Join(env.appSupport, "updates"), target)
	staging, err := os.MkdirTemp(filepath.Dir(target), stagingPrefix+"*")
	if err != nil {
		return result, nil, fmt.Errorf("make a folder beside %s: %w", target, err)
	}
	swapped := false
	var workDir string
	defer func() {
		// Once exchanged, staging holds the previous version.
		if err != nil && !swapped {
			os.RemoveAll(staging)
			if workDir != "" {
				os.RemoveAll(workDir)
			}
		}
	}()

	next, err := host.prepare(file, staging)
	if err != nil {
		return result, nil, env.orStopped(err)
	}
	app, running, err := host.running()
	if err != nil {
		return result, nil, fmt.Errorf("look for a running BranchKit: %w", err)
	}
	result = appInstallResult{State: installDone, From: from, To: file.Version, Path: target, At: time.Now().Unix()}

	var argv []string
	if running {
		// Made before the exchange, so a failure here changes nothing.
		plan := installPlan{From: from, To: file.Version, Kind: file.Kind, Target: target,
			Previous: next, Staging: staging, AppSupport: env.appSupport, App: app, Leftovers: leftovers}
		if workDir, argv, err = prepareFinisher(env, plan); err != nil {
			return result, nil, err
		}
	}
	// The last moment to stop. Reported before the exchange, not after: a
	// reader told of it knows that stopping is over.
	if env.context().Err() != nil || env.report(appProgress{Phase: phaseInstalling}) != nil {
		err = errInstallStopped
		return result, nil, err
	}
	if err = exchangePaths(target, next); err != nil {
		return result, nil, host.refused(err)
	}
	swapped = true
	if !running {
		os.RemoveAll(staging)
		return result, nil, nil
	}

	result.State = installRestarting
	return result, func() error {
		log, err := os.OpenFile(filepath.Join(env.appSupport, "updates", appInstallLog), os.O_CREATE|os.O_WRONLY|os.O_TRUNC, 0o600)
		if err == nil {
			defer log.Close()
			err = host.detach(argv, log, app)
		}
		if err == nil {
			return nil
		}
		err = fmt.Errorf("could not start the restart: %w", err)
		// No second process runs, so its plan must not say one does.
		os.RemoveAll(workDir)
		if back := exchangePaths(target, next); back != nil {
			return fmt.Errorf("%w; and %w (%v): it is %s", err, errNotPutBack, back, next)
		}
		os.RemoveAll(staging)
		return err
	}, nil
}

// prepareFinisher copies this program into updates/ beside its plan, and
// returns that folder and the command to run. A copy, because the installed
// one is about to be another version's, and an AppImage's is gone the moment
// the app stops.
func prepareFinisher(env appEnv, plan installPlan) (dir string, argv []string, err error) {
	dir, err = os.MkdirTemp(filepath.Join(env.appSupport, "updates"), finisherPrefix+"*")
	if err != nil {
		return "", nil, err
	}
	defer func() {
		if err != nil {
			os.RemoveAll(dir)
		}
	}()
	self, err := env.exe()
	if err != nil {
		return dir, nil, err
	}
	program := filepath.Join(dir, "branchkit-cli")
	if _, err := copyWithDigest(self, program, 0o700); err != nil {
		return dir, nil, err
	}
	data, _ := json.MarshalIndent(plan, "", "  ")
	planPath := filepath.Join(dir, "plan.json")
	if err := os.WriteFile(planPath, data, 0o600); err != nil {
		return dir, nil, err
	}
	return dir, []string{program, "app", "finish-install", planPath}, nil
}

// runAppFinishInstall is the second process. It is started by `app install`
// and by nothing else.
func runAppFinishInstall(args []string, env appEnv) error {
	if len(args) != 1 {
		return fmt.Errorf("finish-install is run by app install, with its plan")
	}
	data, err := os.ReadFile(args[0])
	if err != nil {
		return err
	}
	var plan installPlan
	if err := json.Unmarshal(data, &plan); err != nil {
		return fmt.Errorf("read the plan: %w", err)
	}
	// It deletes folders when it is done, so it takes only a plan that names
	// app install's own.
	updates, work := filepath.Join(plan.AppSupport, "updates"), filepath.Dir(args[0])
	if !plan.folders(updates, work) {
		return fmt.Errorf("%s is not a plan app install made", args[0])
	}
	host, err := env.host(plan.Kind, plan.Target)
	if err != nil {
		return err
	}
	unlock, err := lockInstall(filepath.Join(updates, appInstallLock), 10*time.Second)
	if err != nil {
		return err
	}
	defer unlock()

	result := finishInstall(host, plan, liveInstallTimes, env.stderr)
	if err := writeInstallRecord(updates, result); err != nil {
		fmt.Fprintf(env.stderr, "could not record the result: %v\n", err)
	}
	// Staging holds whichever version is not in use, unless putting the
	// previous one back failed: then it is the only copy of it.
	if result.State != installFailed {
		if err := os.RemoveAll(plan.Staging); err != nil {
			fmt.Fprintf(env.stderr, "could not remove %s (%v); the next install does\n", plan.Staging, err)
		}
	}
	if result.State == installDone {
		removeStagedReleases(updates)
		for _, dir := range plan.Leftovers {
			os.RemoveAll(dir)
		}
	}
	os.RemoveAll(work)
	return nil
}

// finishInstall restarts BranchKit as the version now in place, and puts the
// previous one back if the new one does not come up.
func finishInstall(host appHost, plan installPlan, times installTimes, log io.Writer) appInstallResult {
	result := appInstallResult{State: installDone, From: plan.From, To: plan.To, Path: plan.Target}
	say := func(format string, a ...any) {
		fmt.Fprintf(log, time.Now().Format("15:04:05")+" "+format+"\n", a...)
	}
	end := func(state string, err error) appInstallResult {
		result.State = state
		if err != nil {
			result.Error = err.Error()
		}
		result.At = time.Now().Unix()
		say("%s %s", state, result.Error)
		return result
	}

	say("stopping BranchKit %s (pid %d)", plan.From, plan.App.PID)
	if err := stopApp(host, plan.App, times); err != nil {
		err = fmt.Errorf("BranchKit did not quit, so it was not updated: %w", err)
		if back := exchangePaths(plan.Target, plan.Previous); back != nil {
			return end(installFailed, fmt.Errorf("%w; and the previous version could not be put back (%v): it is %s", err, back, plan.Previous))
		}
		return end(installKept, err)
	}

	say("starting BranchKit %s", plan.To)
	why := startApp(host, plan, times)
	if why == nil {
		return end(installDone, nil)
	}
	why = fmt.Errorf("BranchKit %s did not start: %w", plan.To, why)
	say("%v; putting %s back", why, plan.From)

	// It may be running without having come up.
	if p, ok, err := host.running(); err == nil && ok {
		if err := stopApp(host, p, times); err != nil {
			say("the new version did not quit: %v", err)
		}
	}
	if err := exchangePaths(plan.Target, plan.Previous); err != nil {
		return end(installFailed, fmt.Errorf("%w; and the previous version could not be put back (%v): it is %s", why, err, plan.Previous))
	}
	if err := startApp(host, plan, times); err != nil {
		return end(installKept, fmt.Errorf("%w. BranchKit %s is back in place but did not start either (%v)", why, plan.From, err))
	}
	return end(installKept, why)
}

// stopApp stops p and waits until it is gone.
func stopApp(host appHost, p appProcess, times installTimes) error {
	if err := host.stop(p); err != nil && pidAlive(p.PID) {
		return err
	}
	for deadline := time.Now().Add(times.quit); pidAlive(p.PID); time.Sleep(times.poll) {
		if time.Now().After(deadline) {
			return fmt.Errorf("it was still running after %s", times.quit)
		}
	}
	return nil
}

// startApp starts the app and waits until it says it is up: a live BranchKit
// from the target, named by the address file the platform writes once its
// server answers.
func startApp(host appHost, plan installPlan, times installTimes) error {
	deadline := time.Now().Add(times.up)
	err := host.start(plan.App)
	// The system can still be closing the last run when the next is asked for.
	for tries := 0; err != nil && tries < 5; tries++ {
		time.Sleep(4 * times.poll)
		err = host.start(plan.App)
	}
	if err != nil {
		return err
	}
	seen, last := false, time.Now()
	for {
		p, ok, err := host.running()
		up := err == nil && ok && p.PID != plan.App.PID
		if up && publishedPID(plan.AppSupport) == p.PID {
			return nil
		}
		if up {
			seen, last = true, time.Now()
		}
		switch {
		case up && time.Now().After(deadline):
			return fmt.Errorf("it was running but not ready after %s", times.up)
		case time.Since(last) > times.gone || time.Now().After(deadline):
			if seen {
				return errors.New("it started and then quit")
			}
			return errors.New("nothing was running")
		}
		time.Sleep(times.poll)
	}
}

// publishedPID is the process run/address.json names, 0 when there is none.
// The app writes it once its server is up and removes it as it stops.
func publishedPID(appSupport string) int {
	data, err := os.ReadFile(filepath.Join(appSupport, "run", "address.json"))
	if err != nil {
		return 0
	}
	var address struct {
		PID int `json:"pid"`
	}
	if json.Unmarshal(data, &address) != nil {
		return 0
	}
	return address.PID
}

// writeInstallRecord replaces updates/last-install.json, which outlives both
// processes: the app that asked for the install is not the one that reads it.
func writeInstallRecord(updates string, result appInstallResult) error {
	data, _ := json.MarshalIndent(result, "", "  ")
	path := filepath.Join(updates, appInstallRecord)
	tmp := path + partSuffix
	if err := os.WriteFile(tmp, append(data, '\n'), 0o600); err != nil {
		return err
	}
	return os.Rename(tmp, path)
}

var errInstallBusy = errors.New("another BranchKit update is being installed")

// restartPending reports whether a second process has a restart to do. The
// lock alone does not say: it is free for the moment between the first
// process and the second. A plan older than the longest restart belongs to
// one that was cut off.
func restartPending(updates string) bool {
	for _, dir := range foldersStarting(updates, finisherPrefix) {
		plan, err := os.Stat(filepath.Join(dir, "plan.json"))
		if err == nil && time.Since(plan.ModTime()) < 2*(liveInstallTimes.quit+liveInstallTimes.up) {
			return true
		}
	}
	return false
}

// installLeftovers is what earlier installs left behind: one that was cut
// off (a power loss, a kill), or that could not put the previous version
// back. Read under the install lock and with no restart pending, so none of
// it is an install's still going on.
func installLeftovers(updates, target string) []string {
	return append(foldersStarting(filepath.Dir(target), stagingPrefix), foldersStarting(updates, finisherPrefix)...)
}

func foldersStarting(parent, prefix string) []string {
	var found []string
	entries, _ := os.ReadDir(parent)
	for _, e := range entries {
		if e.IsDir() && strings.HasPrefix(e.Name(), prefix) {
			found = append(found, filepath.Join(parent, e.Name()))
		}
	}
	return found
}

// removeStagedReleases deletes updates/<version>/ for every version: once a
// release is installed, none is waiting to be.
func removeStagedReleases(updates string) {
	entries, _ := os.ReadDir(updates)
	for _, e := range entries {
		if e.IsDir() && appVersionPattern.MatchString(e.Name()) {
			os.RemoveAll(filepath.Join(updates, e.Name()))
		}
	}
}

// exchangePaths swaps what two paths on one volume name. Atomic where the
// file system can (atomicExchange), so the installed path never names
// nothing; elsewhere two renames, the first undone if the second fails.
func exchangePaths(target, other string) error {
	err := atomicExchange(target, other)
	if !errors.Is(err, errors.ErrUnsupported) {
		return err
	}
	aside := other + ".aside"
	if err := os.Rename(target, aside); err != nil {
		return err
	}
	if err := os.Rename(other, target); err != nil {
		if back := os.Rename(aside, target); back != nil {
			return fmt.Errorf("%w; and %s could not be moved back (%v): it is %s", err, target, back, aside)
		}
		return err
	}
	if err := os.Rename(aside, other); err != nil {
		// Undone, so that an error always means nothing was exchanged.
		_ = os.Rename(target, other)
		if back := os.Rename(aside, target); back != nil {
			return fmt.Errorf("%w; and %s could not be moved back (%v): it is %s", err, target, back, aside)
		}
		return err
	}
	return nil
}

// copyWithDigest copies a file, flushed to disk, and returns the SHA-256 of
// what it wrote.
func copyWithDigest(from, to string, mode os.FileMode) (string, error) {
	in, err := os.Open(from)
	if err != nil {
		return "", err
	}
	defer in.Close()
	out, err := os.OpenFile(to, os.O_CREATE|os.O_EXCL|os.O_WRONLY, mode)
	if err != nil {
		return "", err
	}
	defer out.Close()
	h := sha256.New()
	if _, err := io.Copy(io.MultiWriter(out, h), in); err != nil {
		return "", err
	}
	// The umask may have taken bits from the mode OpenFile was given.
	if err := out.Chmod(mode); err != nil {
		return "", err
	}
	if err := out.Sync(); err != nil {
		return "", err
	}
	return hex.EncodeToString(h.Sum(nil)), out.Close()
}

// appInstall is where the app this CLI ships in is installed, and who
// updates it.
type appInstall struct {
	apply  string // applySelf, applyPackageManager or applyManual
	kind   string // the release file that updates it: "zip" (macOS), "appimage"
	target string // the installed app, for applySelf
	why    string // for the other two: why `app install` refuses, and what to do
}

const releasesPage = "https://github.com/" + appReleaseRepo + "/releases"

// findAppInstall reads the install from where this program is, never from
// the environment alone: $APPIMAGE is inherited, so in a terminal some other
// AppImage opened it names that program's file.
func findAppInstall(env appEnv) appInstall {
	manual := func(format string, a ...any) appInstall {
		return appInstall{apply: applyManual,
			why: fmt.Sprintf(format, a...) + ". Install the new version from " + releasesPage}
	}
	exe, err := env.exe()
	if err != nil {
		return manual("branchkit-cli cannot tell where it is installed (%v)", err)
	}
	switch env.goos {
	case "darwin":
		return findMacInstall(env, exe, manual)
	case "linux":
		return findLinuxInstall(env, exe, manual)
	}
	return manual("BranchKit cannot install its own updates on this system yet")
}

// findMacInstall finds the bundle around <app>/Contents/Resources/branchkit-cli.
func findMacInstall(env appEnv, exe string, manual func(string, ...any) appInstall) appInstall {
	resources := filepath.Dir(exe)
	contents := filepath.Dir(resources)
	bundle := filepath.Dir(contents)
	if filepath.Base(resources) != "Resources" || filepath.Base(contents) != "Contents" || !strings.HasSuffix(bundle, ".app") {
		return manual("this branchkit-cli (%s) is not inside BranchKit.app", exe)
	}
	// macOS runs an app opened where a browser saved it from a read-only
	// copy at a random path.
	if strings.Contains(bundle, "/AppTranslocation/") {
		return manual("macOS is running BranchKit from a temporary copy: move BranchKit.app to Applications and open it there, then try again")
	}
	if !env.writable(filepath.Dir(bundle)) || !env.writable(bundle) || !env.writable(contents) {
		return manual("this account cannot change %s", bundle)
	}
	return appInstall{apply: applySelf, kind: "zip", target: bundle}
}

// findLinuxInstall tells the three Linux installs apart by the layout
// packaging/linux gives them. The AppImage's CLI is $APPDIR/usr/bin/branchkit-cli,
// inside the image its runtime mounted; the packages' is /usr/bin/branchkit-cli;
// anything else (an unpacked AppImage, a source build) nobody updates.
func findLinuxInstall(env appEnv, exe string, manual func(string, ...any) appInstall) appInstall {
	image, mount := env.getenv("APPIMAGE"), env.getenv("APPDIR")
	// exe has its links resolved, and a temp folder can be one.
	if real, err := filepath.EvalSymlinks(mount); err == nil && mount != "" {
		mount = real
	}
	if image != "" && mount != "" && exe == filepath.Join(mount, "usr", "bin", "branchkit-cli") {
		if !env.writable(filepath.Dir(image)) || !env.writable(image) {
			return manual("this account cannot change %s", image)
		}
		return appInstall{apply: applySelf, kind: "appimage", target: image}
	}
	if exe == "/usr/bin/branchkit-cli" {
		return appInstall{apply: applyPackageManager,
			why: "BranchKit was installed from a .deb or .rpm package: install the release's new package from " + releasesPage}
	}
	return manual("this branchkit-cli (%s) is not from an installed BranchKit", exe)
}
