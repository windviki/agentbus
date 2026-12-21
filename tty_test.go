package main

import (
	"os"
	"testing"
)

func TestIsTerminalFileRejectsDevNullAndRegularFiles(t *testing.T) {
	if isTerminalFile(nil) {
		t.Fatal("isTerminalFile(nil) = true")
	}
	devNull, err := os.Open(os.DevNull)
	if err != nil {
		t.Fatal(err)
	}
	defer devNull.Close()
	if isTerminalFile(devNull) {
		t.Fatalf("isTerminalFile(%s) = true, want false", os.DevNull)
	}
	f, err := os.CreateTemp(t.TempDir(), "non-tty-*")
	if err != nil {
		t.Fatal(err)
	}
	defer f.Close()
	if isTerminalFile(f) {
		t.Fatal("isTerminalFile(regular file) = true, want false")
	}
}
