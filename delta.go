// Delta copy, used by every file transfer (drops, put_file, get_file): the
// receiver hashes the blocks it already has, the sender sends only the blocks
// that differ, and the receiver writes them in place. Resuming a partial file
// is the same operation: its complete blocks match and are skipped.
//
// Wire format after the offer, per block in order:
//
//	uint32 index, uint32 length (deltaSkip set = receiver already has it, no data), data
//
// ending with index deltaEnd. The receiver then truncates to the sender's size.
package main

import (
	"bufio"
	"crypto/sha256"
	"encoding/binary"
	"fmt"
	"io"
)

const (
	deltaBlock = 1 << 20
	deltaEnd   = ^uint32(0)
	deltaSkip  = uint32(1) << 31
)

// blockSums hashes the first size bytes of f, one SHA-256 per block, packed
// into one byte slice (compact in JSON as base64).
func blockSums(f io.ReaderAt, size int64) ([]byte, error) {
	buf := make([]byte, deltaBlock)
	var sums []byte
	for off := int64(0); off < size; off += deltaBlock {
		n, err := f.ReadAt(buf[:min(deltaBlock, size-off)], off)
		if err != nil && err != io.EOF {
			return nil, err
		}
		s := sha256.Sum256(buf[:n])
		sums = append(sums, s[:]...)
	}
	return sums, nil
}

// deltaSend writes the size bytes of src as a delta against the receiver's sums.
// It returns the bytes of file data actually sent.
func deltaSend(w io.Writer, src io.ReaderAt, size int64, sums []byte, pr *progress) (int64, error) {
	bw := bufio.NewWriterSize(w, 4*deltaBlock)
	buf := make([]byte, deltaBlock)
	var sent int64
	var hdr [8]byte
	for i := 0; int64(i)*deltaBlock < size; i++ {
		off := int64(i) * deltaBlock
		n, err := src.ReadAt(buf[:min(deltaBlock, size-off)], off)
		if err != nil && err != io.EOF {
			return sent, err
		}
		if int64(n) != min(deltaBlock, size-off) {
			return sent, fmt.Errorf("source shrank while sending")
		}
		length := uint32(n)
		if s := sha256.Sum256(buf[:n]); (i+1)*sha256.Size <= len(sums) && string(s[:]) == string(sums[i*sha256.Size:(i+1)*sha256.Size]) {
			length |= deltaSkip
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

// deltaRecv applies a delta to dst, which ends up exactly size bytes long.
// It returns the bytes of file data received.
func deltaRecv(r io.Reader, dst interface {
	io.WriterAt
	Truncate(int64) error
}, size int64, pr *progress) (int64, error) {
	buf := make([]byte, deltaBlock)
	var got int64
	var hdr [8]byte
	for {
		if _, err := io.ReadFull(r, hdr[:]); err != nil {
			return got, err
		}
		i, length := binary.BigEndian.Uint32(hdr[:4]), binary.BigEndian.Uint32(hdr[4:])
		if i == deltaEnd {
			return got, dst.Truncate(size)
		}
		n, off := int64(length&^deltaSkip), int64(i)*deltaBlock
		if n > deltaBlock || off+n > size {
			return got, fmt.Errorf("delta block %d of %d bytes is outside the file", i, n)
		}
		if length&deltaSkip == 0 {
			if _, err := io.ReadFull(r, buf[:n]); err != nil {
				return got, err
			}
			if _, err := dst.WriteAt(buf[:n], off); err != nil {
				return got, err
			}
			got += n
		}
		pr.add(n)
	}
}
