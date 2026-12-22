package main

// How `app install` tells the program that started it how far it is, and how
// it is stopped. BranchKit runs it with --progress to draw its own progress
// bar; a person in a terminal has the lines on stderr.

import (
	"context"
	"encoding/json"
	"errors"
	"io"
	"os"
	"os/signal"
	"syscall"
	"time"
)

// appProgress is one line `app install --progress` prints on stdout. The
// result is the last line, and has no phase.
type appProgress struct {
	Phase string `json:"phase"`
	// Bytes, while downloading. Total is left out when the server does not
	// say how large the file is.
	Done  int64 `json:"done,omitempty"`
	Total int64 `json:"total,omitempty"`
}

const (
	phaseChecking    = "checking"    // reading the release and its attestation
	phaseDownloading = "downloading" // with done and total
	phasePreparing   = "preparing"   // unpacking the new version and trying it
	// phaseInstalling comes just before the new version goes in place: from
	// here on the install runs to its end, whatever is asked of it.
	phaseInstalling = "installing"
)

var errInstallStopped = errors.New("stopped before anything was installed")

// stoppable gives env a context that ends when this process is asked to stop
// (Ctrl-C, SIGTERM). Until done is called neither ends the process by itself,
// so an install past the exchange is never cut off half way, and nor does
// SIGPIPE. That one does not stop the install: on Linux Go passes it on for
// any broken connection, a dropped one to GitHub included. A reader that is
// gone is found by report, whose write fails.
func (env appEnv) stoppable() (_ appEnv, done func()) {
	ctx, cancel := signal.NotifyContext(env.context(), os.Interrupt, syscall.SIGTERM)
	unread := make(chan os.Signal, 1)
	signal.Notify(unread, syscall.SIGPIPE)
	env.ctx = ctx
	return env, func() {
		signal.Stop(unread)
		cancel()
	}
}

func (env appEnv) context() context.Context {
	if env.ctx == nil {
		return context.Background()
	}
	return env.ctx
}

// orStopped is err, or errInstallStopped when the install was asked to stop:
// whatever failed, that is why.
func (env appEnv) orStopped(err error) error {
	if env.context().Err() != nil || errors.Is(err, errInstallStopped) {
		return errInstallStopped
	}
	return err
}

// report passes p on, if anything asked for progress. It fails with
// errInstallStopped: the reader is gone, and whoever asked for the install
// with it.
func (env appEnv) report(p appProgress) error {
	if env.progress == nil || env.progress(p) == nil {
		return nil
	}
	return errInstallStopped
}

// progressLines writes each appProgress as a line of JSON.
func progressLines(w io.Writer) func(appProgress) error {
	return func(p appProgress) error {
		line, _ := json.Marshal(p)
		_, err := w.Write(append(line, '\n'))
		return err
	}
}

// progressEvery is the least time between two reports of one download.
const progressEvery = 200 * time.Millisecond

// downloadMeter counts a download's bytes as they are written and reports
// them: the first, the last, and in between at most every progressEvery.
type downloadMeter struct {
	env   appEnv
	at    appProgress
	shown time.Time
}

func (m *downloadMeter) Write(p []byte) (int, error) {
	m.at.Done += int64(len(p))
	if m.at.Done != m.at.Total && time.Since(m.shown) < progressEvery {
		return len(p), nil
	}
	m.shown = time.Now()
	return len(p), m.env.report(m.at)
}
