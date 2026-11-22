// File sessions: push/pull copy many files over a few connections. Each
// connection opens with control op "pushfiles" (the peer receives) or
// "pullfiles" (the peer sends), then carries one file after another:
//
//	client → peer: frame fileReq
//	peer → client: frame fileAck (an error ends the session)
//	then one delta copy (delta.go), the receiver of the file hashing
//	pushfiles only: peer → client: frame fileDone
//
// The op's data is a sessionArgs: all sessions of one push/pull share its ID,
// and the peer shows them as one progress row and one log line for the root.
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

type sessionArgs struct {
	ID     string `json:"id"`     // one push/pull
	Root   string `json:"root"`   // the file or folder on the peer
	Folder bool   `json:"folder"` // Root is a folder
	Size   int64  `json:"size"`   // bytes to copy, all files
}

// peerSync is the peer side of one push/pull, shared by its sessions.
type peerSync struct {
	pr   *progress
	refs int
	sent int64 // file bytes that crossed the network
	path string
	size int64
	err  bool
}

var (
	peerSyncMu sync.Mutex
	peerSyncs  = map[string]*peerSync{}
)

// joinSync attaches session c to its push/pull's row, creating it first.
func joinSync(c net.Conn, a sessionArgs, dir direction, peer string) *peerSync {
	key := peer + "/" + a.ID
	peerSyncMu.Lock()
	defer peerSyncMu.Unlock()
	ps := peerSyncs[key]
	if ps == nil {
		path := filepath.Clean(expandHome(a.Root))
		name := leaf(path)
		if a.Folder {
			name += "/"
		}
		ps = &peerSync{pr: newProgress(nil, nil, dir, name, path, peer, 0, a.Size), path: path, size: a.Size}
		peerSyncs[key] = ps
	}
	ps.refs++
	ps.pr.addConn(c)
	return ps
}

// leaveSync detaches session c; the last one ends the row and logs.
func leaveSync(c net.Conn, a sessionArgs, peer string, ps *peerSync, sent int64, failed bool, verb, dir string) {
	ps.pr.removeConn(c)
	peerSyncMu.Lock()
	ps.sent += sent
	ps.err = ps.err || failed
	ps.refs--
	last := ps.refs == 0
	if last {
		delete(peerSyncs, peer+"/"+a.ID)
	}
	peerSyncMu.Unlock()
	if !last {
		return
	}
	ps.pr.done()
	if !ps.err {
		logCopied(verb, ps.path, dir, peer, ps.size, ps.sent)
	}
}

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
func serveIncoming(c net.Conn, r *bufio.Reader, a sessionArgs, from string) {
	ps := joinSync(c, a, receiving, from)
	var sent int64
	failed := false
	defer func() { leaveSync(c, a, from, ps, sent, failed, "received ", " from ") }()
	for {
		var q fileReq
		if err := readFrame(r, &q); err != nil {
			failed = err != io.EOF
			return
		}
		if err := writeFrame(c, fileAck{}); err != nil {
			failed = true
			return
		}
		n, err := recvInto(r, c, expandHome(q.Path), q.Size, q.Mtime, ps.pr)
		sent += n
		d := fileDone{Sent: n}
		if err != nil {
			d.Err, failed = err.Error(), true
		}
		if writeFrame(c, d) != nil || err != nil {
			failed = true
			return
		}
	}
}

// serveOutgoing is the peer side of "pullfiles".
func serveOutgoing(c net.Conn, r *bufio.Reader, a sessionArgs, to string) {
	ps := joinSync(c, a, sending, to)
	var sent int64
	failed := false
	defer func() { leaveSync(c, a, to, ps, sent, failed, "sent ", " to ") }()
	for {
		var q fileReq
		if err := readFrame(r, &q); err != nil {
			failed = err != io.EOF
			return
		}
		n, err := sendOne(c, r, expandHome(q.Path), ps.pr)
		sent += n
		if err != nil {
			failed = true
			return
		}
	}
}

// sendOne acks and delta-sends one file.
func sendOne(c net.Conn, r io.Reader, path string, pr *progress) (int64, error) {
	f, err := os.Open(path)
	if err != nil {
		writeFrame(c, fileAck{Err: err.Error()})
		return 0, err
	}
	defer f.Close()
	st, err := f.Stat()
	if err == nil && !st.Mode().IsRegular() {
		err = fmt.Errorf("%s is not a regular file", path)
	}
	if err != nil {
		writeFrame(c, fileAck{Err: err.Error()})
		return 0, err
	}
	if err := writeFrame(c, fileAck{Size: st.Size(), Mtime: st.ModTime().UnixNano()}); err != nil {
		return 0, err
	}
	return deltaSend(r, c, f, st.Size(), pr)
}

// fileJob is one file of a push/pull: Local here, Remote on the peer.
type fileJob struct {
	Local, Remote string
	Size, Mtime   int64 // the local source's, for a push
}

// copyFiles runs jobs over up to conns sessions with p, all counting
// into pr. It stops at the first error and returns the bytes sent.
func copyFiles(p *peer, op sessionOp, a sessionArgs, jobs []fileJob, conns int, pr *progress) (int64, error) {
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
			err := runSession(p, op, a, queue, pr, &sent, &failed)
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
func runSession(p *peer, op sessionOp, a sessionArgs, queue <-chan fileJob, pr *progress, sent *atomic.Int64, failed *atomic.Bool) error {
	c, err := net.DialTimeout("tcp", net.JoinHostPort(p.Addr, fmt.Sprint(p.Port)), 5*time.Second)
	if err != nil {
		return err
	}
	defer c.Close()
	pr.addConn(c)
	defer pr.removeConn(c)
	raw, err := json.Marshal(a)
	if err != nil {
		return err
	}
	h := header{Type: "control", From: myName(), Op: string(op), Pass: remotePass(), Data: raw}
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
