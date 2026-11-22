// File sessions: push/pull copy many files over a few connections. Each
// connection opens with control op "pushfiles" (the peer receives) or
// "pullfiles" (the peer sends), then carries one file after another:
//
//	client → peer: frame fileReq
//	peer → client: frame fileAck (an error ends the session)
//	then one delta copy (delta.go), the receiver of the file hashing
//	pushfiles only: peer → client: frame fileDone
//
// A frame is a uint32 length and that much JSON. The client closes the
// connection when it has no more files. The receiver sets each file's mtime
// to the source's, so the next sync's quick check (syncPlan) skips it.
package main

import (
	"bufio"
	"encoding/binary"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net"
	"os"
	"path/filepath"
	"sync"
	"sync/atomic"
	"time"
)

// sessionOp is the control op that opens a session.
type sessionOp string

const (
	opPushFiles sessionOp = "pushfiles" // the peer receives
	opPullFiles sessionOp = "pullfiles" // the peer sends
)

// Connections a push/pull runs in parallel: default, and the most allowed.
const (
	defaultConns = 4
	maxConns     = 16
)

const maxFrame = 1 << 20

type fileReq struct {
	Path  string `json:"path"`            // on the peer
	Size  int64  `json:"size,omitempty"`  // pushfiles: source size
	Mtime int64  `json:"mtime,omitempty"` // pushfiles: source mtime, UnixNano
}

type fileAck struct {
	Err   string `json:"err,omitempty"`
	Size  int64  `json:"size,omitempty"`  // pullfiles: source size
	Mtime int64  `json:"mtime,omitempty"` // pullfiles: source mtime
}

type fileDone struct {
	Err  string `json:"err,omitempty"`
	Sent int64  `json:"sent"` // file bytes that crossed the network
}

func writeFrame(w io.Writer, v any) error {
	b, err := json.Marshal(v)
	if err != nil {
		return err
	}
	var n [4]byte
	binary.BigEndian.PutUint32(n[:], uint32(len(b)))
	if _, err := w.Write(append(n[:], b...)); err != nil {
		return err
	}
	return nil
}

func readFrame(r io.Reader, v any) error {
	var n [4]byte
	if _, err := io.ReadFull(r, n[:]); err != nil {
		return err
	}
	size := binary.BigEndian.Uint32(n[:])
	if size > maxFrame {
		return fmt.Errorf("frame of %d bytes", size)
	}
	b := make([]byte, size)
	if _, err := io.ReadFull(r, b); err != nil {
		return err
	}
	return json.Unmarshal(b, v)
}

// openTarget opens (creating it and its folder) a file to be patched in place.
func openTarget(path string) (*os.File, error) {
	if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
		return nil, err
	}
	return os.OpenFile(path, os.O_RDWR|os.O_CREATE, 0o644)
}

// recvInto makes path a copy of the sender's file, mtime included.
func recvInto(r io.Reader, w io.Writer, path string, size, mtime int64, pr *progress) (int64, error) {
	f, err := openTarget(path)
	if err != nil {
		return 0, err
	}
	n, err := deltaRecv(r, w, f, size, pr)
	if cerr := f.Close(); err == nil {
		err = cerr
	}
	if err == nil {
		t := time.Unix(0, mtime)
		err = os.Chtimes(path, t, t)
	}
	return n, err
}

// serveIncoming is the peer side of "pushfiles".
func serveIncoming(c net.Conn, r *bufio.Reader, from string) {
	for {
		var q fileReq
		if err := readFrame(r, &q); err != nil {
			return // client done (EOF) or gone
		}
		path := expandHome(q.Path)
		pr := newProgress(nil, c, receiving, filepath.Base(path), path, from, 0, q.Size)
		if err := writeFrame(c, fileAck{}); err != nil {
			pr.done()
			return
		}
		n, err := recvInto(r, c, path, q.Size, q.Mtime, pr)
		pr.done()
		d := fileDone{Sent: n}
		if err != nil {
			d.Err = err.Error()
		} else {
			logCopied("received ", path, " from ", from, q.Size, n)
		}
		if writeFrame(c, d) != nil || err != nil {
			return
		}
	}
}

// serveOutgoing is the peer side of "pullfiles".
func serveOutgoing(c net.Conn, r *bufio.Reader, to string) {
	for {
		var q fileReq
		if err := readFrame(r, &q); err != nil {
			return
		}
		if !sendOne(c, r, expandHome(q.Path), to) {
			return
		}
	}
}

// sendOne acks and delta-sends one file; false ends the session.
func sendOne(c net.Conn, r io.Reader, path, to string) bool {
	f, err := os.Open(path)
	if err != nil {
		writeFrame(c, fileAck{Err: err.Error()})
		return false
	}
	defer f.Close()
	st, err := f.Stat()
	if err == nil && !st.Mode().IsRegular() {
		err = fmt.Errorf("%s is not a regular file", path)
	}
	if err != nil {
		writeFrame(c, fileAck{Err: err.Error()})
		return false
	}
	if writeFrame(c, fileAck{Size: st.Size(), Mtime: st.ModTime().UnixNano()}) != nil {
		return false
	}
	pr := newProgress(nil, c, sending, filepath.Base(path), path, to, 0, st.Size())
	defer pr.done()
	n, err := deltaSend(r, c, f, st.Size(), pr)
	if err != nil {
		return false
	}
	logCopied("sent ", path, " to ", to, st.Size(), n)
	return true
}

// fileJob is one file of a push/pull: Local here, Remote on the peer.
type fileJob struct {
	Local, Remote string
	Size, Mtime   int64 // the local source's, for a push
}

// copyFiles runs jobs over up to conns sessions with p, all counting
// into pr. It stops at the first error and returns the bytes sent.
func copyFiles(p *peer, op sessionOp, jobs []fileJob, conns int, pr *progress) (int64, error) {
	queue := make(chan fileJob, len(jobs))
	for _, j := range jobs {
		queue <- j
	}
	close(queue)
	var (
		sent   atomic.Int64
		failed atomic.Bool
		mu     sync.Mutex
		first  error
		wg     sync.WaitGroup
	)
	for range min(conns, len(jobs)) {
		wg.Go(func() {
			err := runSession(p, op, queue, pr, &sent, &failed)
			if err != nil {
				failed.Store(true)
				mu.Lock()
				if first == nil {
					first = err
				}
				mu.Unlock()
			}
		})
	}
	wg.Wait()
	if pr.cancelled.Load() {
		return sent.Load(), errCancelled
	}
	return sent.Load(), first
}

// runSession opens one session and copies files from queue until it is empty.
func runSession(p *peer, op sessionOp, queue <-chan fileJob, pr *progress, sent *atomic.Int64, failed *atomic.Bool) error {
	c, err := net.DialTimeout("tcp", net.JoinHostPort(p.Addr, fmt.Sprint(p.Port)), 5*time.Second)
	if err != nil {
		return err
	}
	defer c.Close()
	pr.addConn(c)
	defer pr.removeConn(c)
	h := header{Type: "control", From: myName(), Op: string(op), Pass: remotePass()}
	if err := json.NewEncoder(c).Encode(h); err != nil {
		return err
	}
	dec := json.NewDecoder(c)
	var ack ctrlResp
	if err := dec.Decode(&ack); err != nil {
		return err
	}
	if !ack.OK {
		return errors.New(ack.Err)
	}
	r := bufio.NewReader(io.MultiReader(dec.Buffered(), c))
	for j := range queue {
		if failed.Load() || pr.cancelled.Load() {
			return nil
		}
		n, err := copyJob(c, r, op, j, pr)
		sent.Add(n)
		if err != nil {
			return fmt.Errorf("%s: %w", filepath.Base(j.Local), err)
		}
	}
	return nil
}

// copyJob is the client side of one file in a session.
func copyJob(c net.Conn, r io.Reader, op sessionOp, j fileJob, pr *progress) (int64, error) {
	q := fileReq{Path: j.Remote}
	if op == opPushFiles {
		q.Size, q.Mtime = j.Size, j.Mtime
	}
	if err := writeFrame(c, q); err != nil {
		return 0, err
	}
	var a fileAck
	if err := readFrame(r, &a); err != nil {
		return 0, err
	}
	if a.Err != "" {
		return 0, errors.New(a.Err)
	}
	if op == opPullFiles {
		return recvInto(r, c, j.Local, a.Size, a.Mtime, pr)
	}
	f, err := os.Open(j.Local)
	if err != nil {
		return 0, err
	}
	defer f.Close()
	if _, err := deltaSend(r, c, f, j.Size, pr); err != nil {
		return 0, err
	}
	var d fileDone
	if err := readFrame(r, &d); err != nil {
		return 0, err
	}
	if d.Err != "" {
		return d.Sent, errors.New(d.Err)
	}
	return d.Sent, nil
}
