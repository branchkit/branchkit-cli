//go:build windows

package main

import (
	"fmt"
	"os"
)

// openNoFollow opens path for reading and refuses a link (symlink or
// junction) as its last step. Windows has no open flag for that, so the
// name is examined first; openPluginFile then checks the opened file
// against the path's resolved location.
func openNoFollow(path string) (*os.File, error) {
	info, err := os.Lstat(path)
	if err != nil {
		return nil, err
	}
	if !info.Mode().IsRegular() {
		return nil, fmt.Errorf("%s is not a regular file", path)
	}
	return os.Open(path)
}

// singleName is not checked on Windows: creating a hard link there needs
// write access to the target file's attributes, which a sandboxed plugin
// does not hold outside its own folders.
func singleName(os.FileInfo) bool { return true }
