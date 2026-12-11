package main

import "testing"

func TestExecShells(t *testing.T) {
	for _, sh := range []execShell{shellDefault, shellSh, shellZsh, shellBash} {
		if r := runExec(execArgs{Shell: sh, Line: `printf '%s' "a | b"`}, "tester"); !r.OK || r.Out != "a | b" {
			t.Errorf("%q: %+v", sh, r)
		}
	}
	if r := runExec(execArgs{Shell: shellCmd, Line: "echo"}, "tester"); r.OK || r.Err == "" {
		t.Errorf("cmd on macOS accepted: %+v", r)
	}
}
