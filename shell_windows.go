package main

import (
	"context"
	"os/exec"
	"syscall"
)

const defaultShell = shellCmd

var shells = []execShell{shellCmd, shellPowerShell, shellPwsh}

// hideWindow keeps a console window from popping up on the controlled desktop.
func hideWindow(cmd *exec.Cmd) {
	if cmd.SysProcAttr == nil {
		cmd.SysProcAttr = &syscall.SysProcAttr{}
	}
	cmd.SysProcAttr.HideWindow = true
}

// cmdCommand runs line through cmd.exe, handed over verbatim: Go's argv
// escaping turns " into \", which cmd does not understand. cmd itself still
// parses | & < > ^ in line.
func cmdCommand(ctx context.Context, line string) *exec.Cmd {
	cmd := exec.CommandContext(ctx, "cmd")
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
