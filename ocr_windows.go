package main

import (
	"bufio"
	"bytes"
	"encoding/json"
	"errors"
	"fmt"
	"image"
	"image/png"
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"sync"
	"time"
)

// ocrScript runs in one long-lived hidden Windows PowerShell 5.1, which can
// call WinRT: it reads PNG paths, one per line, and answers each with one
// JSON line {lines: [{text, words: [{text, x, y, w, h}]}]} or {error}.
const ocrScript = `
$ErrorActionPreference = 'Stop'
[Console]::InputEncoding = [Text.UTF8Encoding]::new($false)
[Console]::OutputEncoding = [Text.UTF8Encoding]::new($false)
Add-Type -AssemblyName System.Runtime.WindowsRuntime
$null = [Windows.Storage.StorageFile, Windows.Storage, ContentType = WindowsRuntime]
$null = [Windows.Media.Ocr.OcrEngine, Windows.Foundation, ContentType = WindowsRuntime]
$null = [Windows.Graphics.Imaging.BitmapDecoder, Windows.Foundation, ContentType = WindowsRuntime]
$asTask = [System.WindowsRuntimeSystemExtensions].GetMethods() | Where-Object {
	$_.Name -eq 'AsTask' -and $_.GetParameters().Count -eq 1 -and $_.GetParameters()[0].ParameterType.Name -eq 'IAsyncOperation` + "`" + `1'
} | Select-Object -First 1
function Await($op, [Type]$type) {
	$task = $asTask.MakeGenericMethod($type).Invoke($null, @($op))
	$null = $task.Wait(-1)
	$task.Result
}
$engine = [Windows.Media.Ocr.OcrEngine]::TryCreateFromUserProfileLanguages()
while ($null -ne ($path = [Console]::In.ReadLine())) {
	try {
		if ($null -eq $engine) { throw 'no OCR language installed for this user (Settings > Language)' }
		$file = Await ([Windows.Storage.StorageFile]::GetFileFromPathAsync($path)) ([Windows.Storage.StorageFile])
		$stream = Await ($file.OpenAsync([Windows.Storage.FileAccessMode]::Read)) ([Windows.Storage.Streams.IRandomAccessStream])
		try {
			$dec = Await ([Windows.Graphics.Imaging.BitmapDecoder]::CreateAsync($stream)) ([Windows.Graphics.Imaging.BitmapDecoder])
			$bmp = Await ($dec.GetSoftwareBitmapAsync()) ([Windows.Graphics.Imaging.SoftwareBitmap])
			$res = Await ($engine.RecognizeAsync($bmp)) ([Windows.Media.Ocr.OcrResult])
		} finally { $stream.Dispose() }
		$lines = @(foreach ($l in $res.Lines) {
			@{ text = $l.Text; words = @(foreach ($w in $l.Words) {
				$b = $w.BoundingRect
				@{ text = $w.Text; x = $b.X; y = $b.Y; w = $b.Width; h = $b.Height }
			}) }
		})
		$out = ConvertTo-Json -Compress -Depth 6 @{ lines = $lines }
	} catch {
		$out = ConvertTo-Json -Compress @{ error = "$_" }
	}
	[Console]::Out.WriteLine($out)
	[Console]::Out.Flush()
}
`

const ocrTimeout = 30 * time.Second

// ocrHelper is the running PowerShell; nil until first use or after a failure.
var ocrHelper struct {
	sync.Mutex
	cmd *exec.Cmd
	in  io.WriteCloser
	out *bufio.Reader
	dir string
}

func startOCR() error {
	h := &ocrHelper
	dir, err := os.MkdirTemp("", "landrop-ocr")
	if err != nil {
		return err
	}
	script := filepath.Join(dir, "ocr.ps1")
	if err := os.WriteFile(script, []byte("\ufeff"+ocrScript), 0o600); err != nil {
		return err
	}
	cmd := exec.Command("powershell", "-NoProfile", "-NonInteractive", "-ExecutionPolicy", "Bypass", "-File", script)
	hideWindow(cmd)
	var stderr bytes.Buffer
	cmd.Stderr = &stderr
	in, err := cmd.StdinPipe()
	if err != nil {
		return err
	}
	out, err := cmd.StdoutPipe()
	if err != nil {
		return err
	}
	if err := cmd.Start(); err != nil {
		return fmt.Errorf("start OCR helper: %w", err)
	}
	h.cmd, h.in, h.out, h.dir = cmd, in, bufio.NewReader(out), dir
	return nil
}

// stopOCR kills the helper so the next call starts a fresh one.
func stopOCR() {
	h := &ocrHelper
	if h.cmd != nil {
		h.cmd.Process.Kill()
		h.cmd.Wait()
		os.RemoveAll(h.dir)
		h.cmd = nil
	}
}

// ocrImage recognises the text in img with Windows.Media.Ocr.
func ocrImage(img *image.RGBA) ([]rawLine, error) {
	h := &ocrHelper
	h.Lock()
	defer h.Unlock()
	if h.cmd == nil {
		if err := startOCR(); err != nil {
			return nil, err
		}
	}
	path := filepath.Join(h.dir, "in.png")
	f, err := os.Create(path)
	if err != nil {
		return nil, err
	}
	err = png.Encode(f, img)
	if cerr := f.Close(); err == nil {
		err = cerr
	}
	if err != nil {
		return nil, err
	}
	type reply struct {
		line string
		err  error
	}
	got := make(chan reply, 1)
	go func(in io.Writer, out *bufio.Reader) {
		if _, err := io.WriteString(in, path+"\n"); err != nil {
			got <- reply{err: err}
			return
		}
		l, err := out.ReadString('\n')
		got <- reply{l, err}
	}(h.in, h.out)
	var r reply
	select {
	case r = <-got:
	case <-time.After(ocrTimeout):
		r.err = errors.New("OCR helper did not answer within 30 s")
	}
	if r.err != nil {
		stopOCR()
		return nil, fmt.Errorf("OCR helper: %w", r.err)
	}
	var res struct {
		Lines []rawLine
		Error string
	}
	if err := json.Unmarshal([]byte(r.line), &res); err != nil {
		stopOCR()
		return nil, fmt.Errorf("OCR helper reply %q: %w", r.line, err)
	}
	if res.Error != "" {
		return nil, fmt.Errorf("OCR: %s", res.Error)
	}
	return res.Lines, nil
}
