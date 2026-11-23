// Delta copy, used by every file transfer (drops, push, pull): the receiver
// hashes the blocks it already has and streams the hashes to the sender as it
// goes; the sender reads and hashes its own blocks at the same time and sends
// only those that differ, which the receiver writes in place. Both machines
// read their disks in parallel. Resuming a partial file is the same operation:
// its complete blocks match and are skipped.
//
// Wire format, on one full-duplex connection:
//
//	receiver → sender: uint32 count, then count SHA-256 sums, one per block
//	sender → receiver, per block in order:
//	  uint32 index, uint32 length (deltaSkip set = receiver already has it, no data), data
//	  ending with index deltaEnd. The receiver then truncates to the sender's size.
package main

import (
	"bufio"
	"crypto/sha256"
	"encoding/binary"
	"fmt"
	"io"
	"os"
)

const (
	deltaBlock = 1 << 20
	deltaEnd   = ^uint32(0)
	deltaSkip  = uint32(1) << 31
	// sumFlush is how many block sums the receiver batches per network write.
	sumFlush = 16
)

// deltaSend sends the size bytes of src as a delta against the receiver's sums,
// read from r while the receiver computes them. It returns the bytes of file
// data actually sent.
func deltaSend(r io.Reader, w io.Writer, src io.ReaderAt, size int64, pr *progress) (int64, error) {
	var cnt [4]byte
	if _, err := io.ReadFull(r, cnt[:]); err != nil {
		return 0, err
	}
	count := int(binary.BigEndian.Uint32(cnt[:]))
	bw := bufio.NewWriterSize(w, 4*deltaBlock)
	buf := make([]byte, deltaBlock)
	var sent int64
	var hdr [8]byte
	var theirs [sha256.Size]byte
	for i := 0; int64(i)*deltaBlock < size; i++ {
		off := int64(i) * deltaBlock
		var n int
		err := pr.diskIO("read", off, func() (err error) {
			n, err = src.ReadAt(buf[:min(deltaBlock, size-off)], off)
			return err
		})
		if err != nil && err != io.EOF {
			return sent, err
		}
		if int64(n) != min(deltaBlock, size-off) {
			return sent, fmt.Errorf("source shrank while sending")
		}
		length := uint32(n)
		if i < count {
			if _, err := io.ReadFull(r, theirs[:]); err != nil {
				return sent, err
			}
			if sha256.Sum256(buf[:n]) == theirs {
				length |= deltaSkip
			}
		}
		binary.BigEndian.PutUint32(hdr[:4], uint32(i))
		binary.BigEndian.PutUint32(hdr[4:], length)
		if _, err := bw.Write(hdr[:]); err != nil {
			return sent, err
		}
		if length&deltaSkip == 0 {
			if _, err := bw.Write(buf[:n]); err != nil {
				return sent, err
			}
			sent += int64(n)
		}
		pr.add(int64(n))
	}
	binary.BigEndian.PutUint32(hdr[:4], deltaEnd)
	binary.BigEndian.PutUint32(hdr[4:], 0)
	if _, err := bw.Write(hdr[:]); err != nil {
		return sent, err
	}
	return sent, bw.Flush()
}

// deltaRecv makes f an exact copy of the sender's size-byte file: it streams
// the sums of what f already has to w while applying the blocks read from r.
// It returns the bytes of file data received.
func deltaRecv(r io.Reader, w io.Writer, f *os.File, size int64, pr *progress) (int64, error) {
	st, err := f.Stat()
	if err != nil {
		return 0, err
	}
	have := min(st.Size(), size)
	count := int((have + deltaBlock - 1) / deltaBlock)
	hashed := make(chan error, 1)
	go func() { hashed <- sendSums(w, f, have, count, pr) }()

	buf := make([]byte, deltaBlock)
	var got int64
	var hdr [8]byte
	for {
		if _, err := io.ReadFull(r, hdr[:]); err != nil {
			return got, err
		}
		i, length := binary.BigEndian.Uint32(hdr[:4]), binary.BigEndian.Uint32(hdr[4:])
		if i == deltaEnd {
			// The sender ends only after reading every sum, so hashing is done.
			if err := <-hashed; err != nil {
				return got, err
			}
			return got, f.Truncate(size)
		}
		n, off := int64(length&^deltaSkip), int64(i)*deltaBlock
		if n > deltaBlock || off+n > size {
			return got, fmt.Errorf("delta block %d of %d bytes is outside the file", i, n)
		}
		// Block i is only sent after its sum, so hashing is past it: writing
		// here never changes a block still to be hashed.
		if length&deltaSkip == 0 {
			if _, err := io.ReadFull(r, buf[:n]); err != nil {
				return got, err
			}
			if err := pr.diskIO("write", off, func() error { _, err := f.WriteAt(buf[:n], off); return err }); err != nil {
				return got, err
			}
			got += n
		}
		pr.add(n)
	}
}

// sendSums writes count, then the sum of each of the count blocks in the first
// have bytes of f. If reading f fails, the remaining sums are zeros (no block
// matches, so the sender sends them all) and the read error is returned once
// the copy is done.
func sendSums(w io.Writer, f io.ReaderAt, have int64, count int, pr *progress) error {
	bw := bufio.NewWriter(w)
	var cnt [4]byte
	binary.BigEndian.PutUint32(cnt[:], uint32(count))
	if _, err := bw.Write(cnt[:]); err != nil {
		return err
	}
	buf := make([]byte, deltaBlock)
	var readErr error
	for i := range count {
		var s [sha256.Size]byte
		if readErr == nil {
			off := int64(i) * deltaBlock
			var n int
			err := pr.diskIO("read", off, func() (err error) {
				n, err = f.ReadAt(buf[:min(deltaBlock, have-off)], off)
				return err
			})
			if err != nil && err != io.EOF {
				readErr = err
			} else {
				s = sha256.Sum256(buf[:n])
			}
		}
		if _, err := bw.Write(s[:]); err != nil {
			return err
		}
		if (i+1)%sumFlush == 0 {
			if err := bw.Flush(); err != nil {
				return err
			}
		}
	}
	if err := bw.Flush(); err != nil {
		return err
	}
	return readErr
}
