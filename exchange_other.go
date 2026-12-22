//go:build !darwin && !linux

package main

import "errors"

func atomicExchange(a, b string) error { return errors.ErrUnsupported }
