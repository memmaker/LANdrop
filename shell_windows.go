package main

import (
	"context"
	"encoding/base64"
	"encoding/binary"
	"fmt"
	"os/exec"
	"syscall"
	"unicode/utf16"
)

// shellCommand runs line through cmd.exe or PowerShell, without a console window.
func shellCommand(ctx context.Context, sh execShell, line string) (*exec.Cmd, error) {
	switch sh {
	case shellDefault, shellCmd:
		// The line is handed over verbatim: Go's argv escaping turns " into \",
		// which cmd does not understand. cmd itself still parses | & < > ^.
		cmd := exec.CommandContext(ctx, "cmd")
		cmd.SysProcAttr = &syscall.SysProcAttr{CmdLine: `cmd /s /c "` + line + `"`, HideWindow: true}
		return cmd, nil
	case shellPowerShell:
		// Base64 of UTF-16LE: no layer between here and PowerShell can mangle it.
		u := utf16.Encode([]rune(line))
		b := make([]byte, 2*len(u))
		for i, c := range u {
			binary.LittleEndian.PutUint16(b[2*i:], c)
		}
		cmd := exec.CommandContext(ctx, "powershell", "-NoProfile", "-NonInteractive", "-ExecutionPolicy", "Bypass",
			"-EncodedCommand", base64.StdEncoding.EncodeToString(b))
		cmd.SysProcAttr = &syscall.SysProcAttr{HideWindow: true}
		return cmd, nil
	}
	return nil, fmt.Errorf("shell %q is not available on Windows (cmd, powershell)", sh)
}

// argvCommand runs argv without a shell; Go quotes each argument for the
// standard Windows argument parser.
func argvCommand(ctx context.Context, argv []string) *exec.Cmd {
	cmd := exec.CommandContext(ctx, argv[0], argv[1:]...)
	cmd.SysProcAttr = &syscall.SysProcAttr{HideWindow: true}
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
