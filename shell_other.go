//go:build !windows

package main

import (
	"context"
	"fmt"
	"os/exec"
	"strings"
)

const defaultShell = shellSh

var shells = []execShell{shellSh, shellZsh, shellBash, shellPwsh}

func hideWindow(*exec.Cmd) {}

func cmdCommand(context.Context, string) *exec.Cmd { panic("cmd is not in shells here") }

// revealFile shows path selected in Finder.
func revealFile(path string) error { return runOpen("-R", path) }

// openFile opens path with its default application.
func openFile(path string) error { return runOpen(path) }

// runOpen runs macOS open, with its own message on failure.
func runOpen(args ...string) error {
	if out, err := exec.Command("open", args...).CombinedOutput(); err != nil {
		return fmt.Errorf("%v: %s", err, strings.TrimSpace(string(out)))
	}
	return nil
}
