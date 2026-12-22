package main

// `app install` does not run on Windows yet: findAppInstall answers manual
// there, so none of this is reached.

import (
	"errors"
	"time"
)

var errNoWindowsInstall = errors.New("BranchKit cannot install its own updates on Windows yet")

func newAppHost(kind, target string) (appHost, error) { return nil, errNoWindowsInstall }

func pathWritable(string) bool { return false }

func lockInstall(string, time.Duration) (func(), error) { return nil, errNoWindowsInstall }
