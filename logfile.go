package main

import (
	"fmt"
	"log"
	"os"
	"path/filepath"
	"runtime"
	"runtime/debug"
	"strings"
	"time"
)

// The log file keeps what the window's log loses when LANdrop dies: its log
// lines, the errors Fyne and GLFW print through package log, and the panic or
// fatal error that ended a run (a Windows GUI build has no console for them).
// It spans runs and is moved to .old at startup once over logFileMax.
// ponytail: size checked only at startup; rotate while running if one run ever logs megabytes.
const logFileMax = 1 << 20

var logFile *os.File // nil until openLogFile (tests); guarded by logMu

// logFilePath is ~/Library/Logs/LANdrop.log on macOS, %LocalAppData%\LANdrop\LANdrop.log on Windows.
func logFilePath() (string, error) {
	if runtime.GOOS == "darwin" {
		home, err := os.UserHomeDir()
		return filepath.Join(home, "Library", "Logs", "LANdrop.log"), err
	}
	dir, err := os.UserCacheDir() // %LocalAppData%
	return filepath.Join(dir, "LANdrop", "LANdrop.log"), err
}

// openLogFile starts writing the log file and the crash output to it.
func openLogFile() error {
	path, err := logFilePath()
	if err != nil {
		return err
	}
	if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
		return err
	}
	if st, err := os.Stat(path); err == nil && st.Size() > logFileMax {
		if err := os.Rename(path, path+".old"); err != nil {
			return err
		}
	}
	f, err := os.OpenFile(path, os.O_CREATE|os.O_WRONLY|os.O_APPEND, 0o644)
	if err != nil {
		return err
	}
	if err := debug.SetCrashOutput(f, debug.CrashOptions{}); err != nil {
		f.Close()
		return err
	}
	log.SetOutput(f)
	logMu.Lock()
	logFile = f
	writeLogFile(time.Now().Format("15:04:05 ") + fmt.Sprintf("LANdrop %s started (pid %d)", buildID(), os.Getpid()))
	logMu.Unlock()
	return nil
}

// writeLogFile appends one line, dated. A failed write closes the file and
// says so in the window, once. Must be called with logMu held.
func writeLogFile(line string) {
	if logFile == nil {
		return
	}
	if _, err := logFile.WriteString(time.Now().Format("2006-01-02 ") + line + "\n"); err != nil {
		logFile.Close()
		logFile = nil
		go appendLog("log file: " + err.Error() + "; no longer written")
	}
}

// readLogFile returns the newest n lines of the log file (all if n <= 0).
func readLogFile(n int) ([]string, error) {
	path, err := logFilePath()
	if err != nil {
		return nil, err
	}
	b, err := os.ReadFile(path)
	if err != nil {
		return nil, err
	}
	lines := strings.Split(strings.TrimRight(string(b), "\n"), "\n")
	if n > 0 && n < len(lines) {
		lines = lines[len(lines)-n:]
	}
	return lines, nil
}
