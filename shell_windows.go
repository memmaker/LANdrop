package main

import (
	"context"
	"os/exec"
	"syscall"
)

// shellCommand runs line through cmd.exe. The line is handed over verbatim:
// Go's default argv escaping turns " into \", which cmd does not understand.
// With /s, cmd strips exactly the outer quote pair and runs the rest as typed.
func shellCommand(ctx context.Context, line string) *exec.Cmd {
	cmd := exec.CommandContext(ctx, "cmd")
	// HideWindow: no console window pops up on the controlled machine's desktop.
	cmd.SysProcAttr = &syscall.SysProcAttr{CmdLine: `cmd /s /c "` + line + `"`, HideWindow: true}
	return cmd
}
