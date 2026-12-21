//go:build !darwin && !freebsd && !openbsd && !netbsd && !linux && !windows

package main

import "os"

func isTerminalFile(f *os.File) bool {
	if f == nil {
		return false
	}
	st, err := f.Stat()
	return err == nil && st.Mode()&os.ModeCharDevice != 0
}
