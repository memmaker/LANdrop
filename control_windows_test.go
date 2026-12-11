package main

import (
	"os/exec"
	"strings"
	"testing"
)

// Each shell gets the line verbatim: the quotes survive and the | is quoted,
// not piped.
func TestExecShells(t *testing.T) {
	cases := []struct {
		sh   execShell
		line string
		want string
	}{
		{shellDefault, `echo "a | b"`, `"a | b"`}, // cmd's echo keeps the quotes
		{shellCmd, `echo "a | b"`, `"a | b"`},
		{shellPowerShell, `Write-Output "a | b"`, "a | b"},
		{shellPwsh, `Write-Output "a | b"`, "a | b"},
	}
	for _, c := range cases {
		if c.sh == shellPwsh {
			if _, err := exec.LookPath("pwsh"); err != nil {
				t.Log("pwsh not installed, skipped")
				continue
			}
		}
		r := runExec(execArgs{Shell: c.sh, Line: c.line}, "tester")
		if !r.OK || strings.TrimSpace(r.Out) != c.want {
			t.Errorf("%q: %+v", c.sh, r)
		}
	}
	if r := runExec(execArgs{Shell: shellSh, Line: "echo"}, "tester"); r.OK || r.Err == "" {
		t.Errorf("sh on Windows accepted: %+v", r)
	}
}
