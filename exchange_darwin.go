package main

import (
	"errors"

	"golang.org/x/sys/unix"
)

// atomicExchange swaps what two paths name in one step, or returns
// errors.ErrUnsupported on a file system that cannot (APFS can).
func atomicExchange(a, b string) error {
	err := unix.RenamexNp(a, b, unix.RENAME_SWAP)
	if errors.Is(err, unix.ENOTSUP) || errors.Is(err, unix.EINVAL) {
		return errors.ErrUnsupported
	}
	return err
}
