// Shells for the exec op. A line reaches its shell verbatim; argv (in
// execArgs) skips shells entirely.
package main

import (
	"context"
	"fmt"
	"os"
	"os/exec"
	"slices"
)

type execShell string

const (
	shellDefault    execShell = "" // cmd on Windows, sh on macOS
	shellCmd        execShell = "cmd"
	shellPowerShell execShell = "powershell" // Windows PowerShell 5.1
	shellPwsh       execShell = "pwsh"       // PowerShell 7, if installed
	shellSh         execShell = "sh"
	shellZsh        execShell = "zsh"
	shellBash       execShell = "bash"
)

// shellCommand runs line through sh (shellDefault = this platform's default).
func shellCommand(ctx context.Context, sh execShell, line string) (*exec.Cmd, func(), error) {
	if sh == shellDefault {
		sh = defaultShell
	}
	if !slices.Contains(shells, sh) {
		return nil, nil, fmt.Errorf("shell %q is not available here; have %v", sh, shells)
	}
	switch sh {
	case shellCmd:
		return cmdCommand(ctx, line), func() {}, nil
	case shellPowerShell, shellPwsh:
		return scriptCommand(ctx, string(sh), line)
	}
	cmd := exec.CommandContext(ctx, string(sh), "-c", line)
	hideWindow(cmd)
	return cmd, func() {}, nil
}

// utf8BOM makes Windows PowerShell 5.1 read the script as UTF-8, not ANSI.
var utf8BOM = []byte{0xEF, 0xBB, 0xBF}

// scriptCommand runs line as a temporary .ps1 file. -File gives plain-text
// errors and multi-line scripts; -Command and -EncodedCommand either re-parse
// quotes or wrap errors in CLIXML.
func scriptCommand(ctx context.Context, exe, line string) (*exec.Cmd, func(), error) {
	f, err := os.CreateTemp("", "landrop-*.ps1")
	if err != nil {
		return nil, nil, err
	}
	_, err = f.Write(append(utf8BOM, line...))
	if cerr := f.Close(); err == nil {
		err = cerr
	}
	if err != nil {
		os.Remove(f.Name())
		return nil, nil, err
	}
	cmd := exec.CommandContext(ctx, exe, "-NoProfile", "-NonInteractive", "-ExecutionPolicy", "Bypass", "-File", f.Name())
	hideWindow(cmd)
	return cmd, func() { os.Remove(f.Name()) }, nil
}
