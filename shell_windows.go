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

// revealFile shows path selected in Explorer. Explorer parses its own command
// line, so the quoting is spelled out. Its exit code is 1 even on success.
func revealFile(path string) error {
	cmd := exec.Command("explorer")
	cmd.SysProcAttr = &syscall.SysProcAttr{CmdLine: `explorer /select,"` + path + `"`}
	return cmd.Start()
}

// openFile opens path with its default application, as a double click would.
func openFile(path string) error {
	cmd := exec.Command("rundll32", "url.dll,FileProtocolHandler", path)
	return cmd.Start()
}
