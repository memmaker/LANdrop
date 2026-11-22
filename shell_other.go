//go:build !windows

package main

import (
	"context"
	"os/exec"
)

// shellCommand runs line through sh.
func shellCommand(ctx context.Context, line string) *exec.Cmd {
	return exec.CommandContext(ctx, "sh", "-c", line)
}

// revealFile shows path selected in Finder.
func revealFile(path string) error { return exec.Command("open", "-R", path).Run() }

// openFile opens path with its default application.
func openFile(path string) error { return exec.Command("open", path).Run() }
