//go:build !windows

package main

import (
	"os"
	"syscall"
)

// openNoFollow opens path for reading and refuses a symlink as its last
// step. It never waits: a FIFO opens at once and is then refused for not
// being a regular file.
func openNoFollow(path string) (*os.File, error) {
	return os.OpenFile(path, os.O_RDONLY|syscall.O_NOFOLLOW|syscall.O_NONBLOCK, 0)
}

// singleName reports whether the file has one name only. A hard link inside
// a plugin's folder can name a file outside it, and no path check sees
// through one.
func singleName(info os.FileInfo) bool {
	st, ok := info.Sys().(*syscall.Stat_t)
	return !ok || st.Nlink == 1
}
