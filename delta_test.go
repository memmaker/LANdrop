package main

import (
	"bytes"
	"io"
	"math/rand"
	"os"
	"path/filepath"
	"testing"
)

// deltaCopy runs a delta from src over old, both ends at once as on a real
// connection, and returns the result and bytes sent.
func deltaCopy(t *testing.T, old, src []byte) ([]byte, int64) {
	path := filepath.Join(t.TempDir(), "f")
	os.WriteFile(path, old, 0o644)
	f, _ := os.OpenFile(path, os.O_RDWR, 0)
	defer f.Close()
	sumsR, sumsW := io.Pipe() // receiver -> sender
	dataR, dataW := io.Pipe() // sender -> receiver
	type res struct {
		n   int64
		err error
	}
	done := make(chan res, 1)
	go func() {
		n, err := deltaSend(sumsR, dataW, bytes.NewReader(src), int64(len(src)), nil)
		dataW.CloseWithError(err)
		done <- res{n, err}
	}()
	got, err := deltaRecv(dataR, sumsW, f, int64(len(src)), nil)
	s := <-done
	if err != nil || s.err != nil || got != s.n {
		t.Fatalf("recv %d of %d: %v / %v", got, s.n, err, s.err)
	}
	out, _ := os.ReadFile(path)
	return out, s.n
}

func TestDelta(t *testing.T) {
	src := make([]byte, 5*deltaBlock+123)
	rand.New(rand.NewSource(1)).Read(src)
	changed := bytes.Clone(src)
	changed[2*deltaBlock+7] ^= 1
	for _, c := range []struct {
		name     string
		old      []byte
		wantSent int64
	}{
		{"new file", nil, int64(len(src))},
		{"identical", src, 0},
		{"one block changed", changed, deltaBlock},
		{"resume partial", src[:3*deltaBlock+50], 2*deltaBlock + 123},
		{"shrink", append(bytes.Clone(src), make([]byte, 3*deltaBlock)...), 0},
	} {
		out, sent := deltaCopy(t, c.old, src)
		if !bytes.Equal(out, src) {
			t.Errorf("%s: result differs", c.name)
		}
		if sent != c.wantSent {
			t.Errorf("%s: sent %d, want %d", c.name, sent, c.wantSent)
		}
	}
}
