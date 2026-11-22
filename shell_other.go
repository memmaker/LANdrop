//go:build !windows

package main

import (
	"context"
	"fmt"
	"os/exec"
)

// shellCommand runs line through sh.
func shellCommand(ctx context.Context, sh execShell, line string) (*exec.Cmd, error) {
	if sh != shellDefault && sh != shellSh {
		return nil, fmt.Errorf("shell %q is not available on this machine (sh)", sh)
	}
	return exec.CommandContext(ctx, "sh", "-c", line), nil
}

// argvCommand runs argv without a shell.
func argvCommand(ctx context.Context, argv []string) *exec.Cmd {
	return exec.CommandContext(ctx, argv[0], argv[1:]...)
}

// revealFile shows path selected in Finder.
func revealFile(path string) error { return exec.Command("open", "-R", path).Run() }

// openFile opens path with its default application.
func openFile(path string) error { return exec.Command("open", path).Run() }
