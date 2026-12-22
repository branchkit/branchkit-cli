package main

// `branchkit-cli app …`: BranchKit's own releases, as opposed to plugins'.
// The app never fetches anything itself; when it wants an update it runs
// these commands, whose network requests are this open-source CLI's.

import (
	"context"
	"fmt"
	"io"
	"net/http"
	"os"
	"path/filepath"
	"runtime"
	"time"
)

// appEnv is everything an app command reads from outside its arguments, so a
// test can run a whole command against a fake GitHub and a test Sigstore.
type appEnv struct {
	client  *http.Client
	stall   time.Duration // a response that sends nothing for this long fails (0: appStallTimeout)
	anchors []trustAnchor
	// freshGitHubRoot reads GitHub's current trusted root, which replaces
	// the GitHub entry of anchors for a download (nil: anchors as given).
	freshGitHubRoot func() (trustAnchor, error)
	appSupport      string
	goos            string
	goarch          string
	getenv          func(string) string
	// exe is this program's own path, links resolved: where the app it
	// ships in is installed is read from it (findAppInstall).
	exe      func() (string, error)
	writable func(path string) bool
	host     func(kind, target string) (appHost, error)
	stdout   io.Writer
	stderr   io.Writer
	// ctx ends when the command is asked to stop (nil: never).
	ctx context.Context
	// progress takes each step of an install (nil: nothing asked for it).
	progress func(appProgress) error
}

// appStallTimeout is how long a download may go without a byte. A release
// file is tens to hundreds of megabytes, so nothing bounds a download's
// total time: a slow link that keeps sending finishes, one that stops fails.
const appStallTimeout = 60 * time.Second

// liveAppEnv is the real machine: GitHub, the embedded trusted roots and the
// app-support folder this CLI targets.
func liveAppEnv() (appEnv, error) {
	anchors, err := trustAnchors()
	if err != nil {
		return appEnv{}, err
	}
	transport := http.DefaultTransport.(*http.Transport).Clone()
	transport.ResponseHeaderTimeout = appStallTimeout
	// TUF metadata is small, so its requests may carry a total timeout.
	tufClient := &http.Client{Transport: transport, Timeout: appStallTimeout}
	return appEnv{
		// No Client.Timeout: it would bound the whole body too (appGet
		// guards stalls instead).
		client:  &http.Client{Transport: transport},
		stall:   appStallTimeout,
		anchors: anchors,
		freshGitHubRoot: func() (trustAnchor, error) {
			return refreshGitHubAnchor(tufClient, githubTUFURL, githubTUFRoot)
		},
		appSupport: appSupportDir(),
		goos:       runtime.GOOS,
		goarch:     runtime.GOARCH,
		getenv:     os.Getenv,
		exe:        ownPath,
		writable:   pathWritable,
		host:       newAppHost,
		stdout:     os.Stdout,
		stderr:     os.Stderr,
	}, nil
}

func ownPath() (string, error) {
	exe, err := os.Executable()
	if err != nil {
		return "", err
	}
	return filepath.EvalSymlinks(exe)
}

// appCommands maps each `app` subcommand to its runner. finish-install is
// the half of install that runs as its own process, not a command for a
// person, so the usage text leaves it out.
var appCommands = map[string]func(args []string, env appEnv) error{
	"check-updates":  runAppCheckUpdates,
	"download":       runAppDownload,
	"install":        runAppInstall,
	"finish-install": runAppFinishInstall,
}

func cmdApp(args []string) {
	if len(args) == 0 {
		printAppUsage()
		os.Exit(1)
	}
	run, ok := appCommands[args[0]]
	if !ok {
		fmt.Fprintf(os.Stderr, "Unknown app command: %s\n", args[0])
		printAppUsage()
		os.Exit(1)
	}
	env, err := liveAppEnv()
	if err == nil {
		err = run(args[1:], env)
	}
	if err != nil {
		fmt.Fprintf(os.Stderr, "app %s: %v\n", args[0], err)
		os.Exit(1)
	}
}

func printAppUsage() {
	fmt.Println("Usage: branchkit-cli app <command>")
	fmt.Println()
	fmt.Println("Commands:")
	fmt.Println("  check-updates [--current vX.Y.Z]")
	fmt.Println("        Ask GitHub whether a BranchKit release newer than the installed one is out.")
	fmt.Println("        Downloads nothing. Prints JSON {current, latest, newer, notes_url, apply, size};")
	fmt.Println("        apply is self (app install can update it), package-manager for a Linux")
	fmt.Println("        .deb/.rpm install (updated by installing the release's new package), or")
	fmt.Println("        manual (a person installs the new version). size is what app install would")
	fmt.Println("        download, in bytes, when known. Stderr ends `CHECKED reached=N")
	fmt.Println("        unreached=M`. A repository with no release yet is reached, with nothing newer.")
	fmt.Println("        --current   the installed app's version (or BRANCHKIT_APP_VERSION)")
	fmt.Println("  download [--version vX.Y.Z] [--current vX.Y.Z] [--kind KIND] [--allow-downgrade]")
	fmt.Println("        Download a BranchKit release for this machine into the app's updates/")
	fmt.Println("        folder and verify it: GitHub's release attestation of branchkit/releases")
	fmt.Println("        must cover the release's SHA256SUMS, and the file must match its line")
	fmt.Println("        there. Prints JSON {version, tag, kind, path, sha256, identity}.")
	fmt.Println("        Installs nothing.")
	fmt.Println("        --version   the release to fetch (default: the latest)")
	fmt.Println("        --current   the installed app's version (or BRANCHKIT_APP_VERSION);")
	fmt.Println("                    a release that is not newer is refused")
	fmt.Println("        --kind      which file: the one the updater uses by default (macOS zip,")
	fmt.Println("                    Windows zip, Linux AppImage); also dmg, deb, rpm")
	fmt.Println("        --allow-downgrade  fetch an older or equal release, or with no --current")
	fmt.Println("  install [--version vX.Y.Z] [--current vX.Y.Z] [--progress]")
	fmt.Println("        Download and verify a newer release as `app download` does, put it in place")
	fmt.Println("        of the BranchKit this branchkit-cli ships in (BranchKit.app, or the AppImage)")
	fmt.Println("        and restart it if it is running. On macOS the update must be signed by the")
	fmt.Println("        certificate that signed the installed app. A new version that does not start")
	fmt.Println("        is taken out again and the previous one started. Prints JSON {state, from,")
	fmt.Println("        to, path, error, at}: state is installed, or restarting when BranchKit was")
	fmt.Println("        running. updates/last-install.json then holds how it ended: installed, kept")
	fmt.Println("        (the previous version is back in place, and error says why) or failed.")
	fmt.Println("        Ctrl-C or SIGTERM stops it and changes nothing, until the new version goes in.")
	fmt.Println("        --progress  print each step as a line of JSON {phase, done, total}, the result")
	fmt.Println("                    last, on one line. phase is checking, downloading (done and total")
	fmt.Println("                    in bytes), preparing, then installing, after which it cannot be")
	fmt.Println("                    stopped")
}
