// Self-update: replace the running LANdrop binary in place and restart.
//
// Two ways in, both gated like remote control (toggle on + passphrase):
//   - the "update" control op (MCP tool update_peer), which streams a binary;
//   - a file transfer of a file named like this platform's binary
//     (landrop.exe on Windows, landrop on macOS) from a sender with the
//     passphrase. Without the gate the file is just saved in Downloads.
//
// The swap: write <exe>.new, check it is an executable for this OS, rename the
// running <exe> to <exe>.old (allowed on Windows and Unix while it runs),
// rename .new into place, start it, exit. The new instance deletes .old.
package main

import (
	"bytes"
	"fmt"
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"strings"
	"time"
)

const maxBinary = 512 << 20

// updateName is the file name a dropped binary must have to trigger an update.
func updateName() string {
	if runtime.GOOS == "windows" {
		return "landrop.exe"
	}
	return "landrop"
}

func isUpdateFile(name string) bool {
	return strings.EqualFold(filepath.Base(filepath.FromSlash(name)), updateName())
}

// binaryMagic is the file signature of an executable for this OS.
func binaryMagic(b []byte) bool {
	switch runtime.GOOS {
	case "windows":
		return bytes.HasPrefix(b, []byte("MZ"))
	case "darwin":
		for _, m := range [][]byte{{0xcf, 0xfa, 0xed, 0xfe}, {0xca, 0xfe, 0xba, 0xbe}} { // Mach-O 64 LE, universal
			if bytes.HasPrefix(b, m) {
				return true
			}
		}
	}
	return false
}

func selfPath() (string, error) {
	exe, err := os.Executable()
	if err != nil {
		return "", err
	}
	return filepath.EvalSymlinks(exe)
}

// installUpdate puts the size bytes of r in place of the running binary.
// The caller restarts afterwards.
func installUpdate(r io.Reader, size int64) error {
	exe, err := selfPath()
	if err != nil {
		return err
	}
	return swapBinary(exe, r, size)
}

// swapBinary replaces the executable at exe with size bytes from r.
func swapBinary(exe string, r io.Reader, size int64) error {
	if size <= 0 || size > maxBinary {
		return fmt.Errorf("binary of %d bytes", size)
	}
	next, old := exe+".new", exe+".old"
	f, err := os.OpenFile(next, os.O_RDWR|os.O_CREATE|os.O_TRUNC, 0o755)
	if err != nil {
		return err
	}
	n, err := io.CopyN(f, r, size)
	if err == nil {
		head := make([]byte, 4)
		f.ReadAt(head, 0)
		if !binaryMagic(head) {
			err = fmt.Errorf("not a %s executable", runtime.GOOS)
		}
	}
	if cerr := f.Close(); err == nil {
		err = cerr
	}
	if err != nil || n != size {
		os.Remove(next)
		return fmt.Errorf("receiving binary: %v (%d of %d bytes)", err, n, size)
	}
	os.Remove(old)
	if err := os.Rename(exe, old); err != nil {
		os.Remove(next)
		return err
	}
	if err := os.Rename(next, exe); err != nil {
		os.Rename(old, exe) // put the running version back
		return err
	}
	return nil
}

// installUpdateFile installs a received file as the new binary.
func installUpdateFile(path string) error {
	f, err := os.Open(path)
	if err != nil {
		return err
	}
	defer f.Close()
	st, err := f.Stat()
	if err != nil {
		return err
	}
	return installUpdate(f, st.Size())
}

// restartSoon starts the (new) binary and exits this process, after a pause
// that lets the caller's reply reach the network.
func restartSoon() {
	appendLog("update installed, restarting")
	go func() {
		time.Sleep(time.Second)
		exe, err := selfPath()
		if err == nil {
			err = startDetached(exe)
		}
		if err != nil {
			appendLog("restart failed, start LANdrop by hand: " + err.Error())
			return
		}
		os.Exit(0)
	}()
}

// startDetached launches exe as a new app instance. Inside a macOS bundle it
// goes through LaunchServices so it is a proper app with Dock icon.
func startDetached(exe string) error {
	if bundle, _, ok := strings.Cut(exe, ".app/Contents/MacOS/"); ok && runtime.GOOS == "darwin" {
		return exec.Command("open", "-n", bundle+".app").Run()
	}
	return exec.Command(exe).Start()
}

// removeOldBinary deletes what an update left behind. The previous process
// may still be exiting, so keep trying for a while.
func removeOldBinary() {
	exe, err := selfPath()
	if err != nil {
		return
	}
	old := exe + ".old"
	for range 30 {
		if err := os.Remove(old); err == nil || os.IsNotExist(err) {
			return
		}
		time.Sleep(time.Second)
	}
	appendLog("could not remove " + old)
}

// passOK tells whether a request's passphrase unlocks remote operations here.
func passOK(pass string) bool {
	return remoteAllowed() && remotePass() != "" && pass == remotePass()
}
