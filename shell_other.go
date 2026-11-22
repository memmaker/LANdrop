//go:build !windows

package main

import (
	"context"
	"os/exec"
)

const defaultShell = shellSh

var shells = []execShell{shellSh, shellZsh, shellBash, shellPwsh}

func hideWindow(*exec.Cmd) {}

func cmdCommand(context.Context, string) *exec.Cmd { panic("cmd is not in shells here") }

// revealFile shows path selected in Finder.
func revealFile(path string) error { return exec.Command("open", "-R", path).Run() }

// openFile opens path with its default application.
func openFile(path string) error { return exec.Command("open", path).Run() }
