package main

import (
	"bytes"
	"os"
	"path/filepath"
	"runtime"
	"testing"
)

func TestSwapBinary(t *testing.T) {
	exe := filepath.Join(t.TempDir(), updateName())
	os.WriteFile(exe, []byte("old"), 0o755)
	good := []byte{0xcf, 0xfa, 0xed, 0xfe, 1, 2}
	if runtime.GOOS == "windows" {
		good = []byte("MZ\x90\x00\x01\x02")
	}
	if err := swapBinary(exe, bytes.NewReader([]byte("#!/bin/sh evil")), 14); err == nil {
		t.Fatal("accepted a non-executable")
	}
	if b, _ := os.ReadFile(exe); string(b) != "old" {
		t.Fatalf("rejected update touched the binary: %q", b)
	}
	if _, err := os.Stat(exe + ".new"); !os.IsNotExist(err) {
		t.Fatal("rejected update left .new behind")
	}
	if err := swapBinary(exe, bytes.NewReader(good), int64(len(good))); err != nil {
		t.Fatal(err)
	}
	if b, _ := os.ReadFile(exe); !bytes.Equal(b, good) {
		t.Fatalf("binary not replaced: %q", b)
	}
	if b, _ := os.ReadFile(exe + ".old"); string(b) != "old" {
		t.Fatalf("previous binary not kept as .old: %q", b)
	}
	if !isUpdateFile("sub/" + updateName()) || isUpdateFile("landrop.txt") {
		t.Fatal("isUpdateFile")
	}
}
