// Folder sync: push/pull on a directory. Every regular file is a delta
// copy (delta.go), so unchanged files cost only their block hashes on the wire
// and changed ones only their differing blocks, patched in place.
//
// Modes:
//   - additive: create and update; never removes anything on the destination.
//   - mirror: additive, plus remove what the source lacks (and replace entries
//     whose type differs), leaving both trees identical.
//
// Symlinks and other special files are skipped on both sides.
package main

import (
	"crypto/rand"
	"errors"
	"fmt"
	"io/fs"
	"os"
	"path/filepath"
	"sort"
	"strings"
	"time"
)

type syncMode string

const (
	syncAdditive syncMode = "additive"
	syncMirror   syncMode = "mirror"
)

// scanEntry is one file or directory below a sync root; Path is relative,
// slash-separated.
type scanEntry struct {
	Path string `json:"p"`
	Dir  bool   `json:"d,omitempty"`
	Size int64  `json:"s,omitempty"`
	// Mtime is the modification time, UnixNano; with Size it is the quick check.
	Mtime int64 `json:"m,omitempty"`
}

// syncOpts are a push/pull's choices.
type syncOpts struct {
	Mode syncMode
	// Checksum compares every file by block hash, even when size and mtime match.
	Checksum bool
	Conns    int // parallel connections, 1..maxConns
}

// mtimeWindow is how far mtimes may differ and still count as equal (FAT
// keeps 2 s resolution).
const mtimeWindow = 2 * time.Second

type scanArgs struct {
	Path string `json:"path"`
}

// prepareArgs readies a destination folder: first removes, then creates directories (root too).
type prepareArgs struct {
	Root   string   `json:"root"`
	Remove []string `json:"remove,omitempty"`
	Mkdir  []string `json:"mkdir,omitempty"`
}

// scanTree lists every file and folder below root. A missing root is not an
// error: exists is false.
func scanTree(root string) (exists, isDir bool, entries []scanEntry, err error) {
	root = expandHome(root)
	st, err := os.Stat(root)
	if os.IsNotExist(err) {
		return false, false, nil, nil
	}
	if err != nil {
		return false, false, nil, err
	}
	if !st.IsDir() { // a file: one entry with an empty path
		return true, false, []scanEntry{{Size: st.Size(), Mtime: st.ModTime().UnixNano()}}, nil
	}
	err = filepath.WalkDir(root, func(path string, d fs.DirEntry, err error) error {
		if err != nil {
			return err
		}
		if path == root || !(d.IsDir() || d.Type().IsRegular()) {
			return nil
		}
		rel, err := filepath.Rel(root, path)
		if err != nil {
			return err
		}
		e := scanEntry{Path: filepath.ToSlash(rel), Dir: d.IsDir()}
		if !e.Dir {
			info, err := d.Info()
			if err != nil {
				return err
			}
			e.Size, e.Mtime = info.Size(), info.ModTime().UnixNano()
		}
		entries = append(entries, e)
		return nil
	})
	return true, true, entries, err
}

// prepareTree applies a prepareArgs below its root. Paths must stay inside it.
func prepareTree(a prepareArgs) error {
	root := expandHome(a.Root)
	if root == "" {
		return fmt.Errorf("empty root")
	}
	under := func(rel string) (string, error) {
		p := filepath.FromSlash(rel)
		if !filepath.IsLocal(p) {
			return "", fmt.Errorf("%q is outside %s", rel, root)
		}
		return filepath.Join(root, p), nil
	}
	for _, rel := range a.Remove {
		p, err := under(rel)
		if err != nil {
			return err
		}
		if err := os.RemoveAll(p); err != nil {
			return err
		}
	}
	if err := os.MkdirAll(root, 0o755); err != nil {
		return err
	}
	for _, rel := range a.Mkdir {
		p, err := under(rel)
		if err != nil {
			return err
		}
		if err := os.MkdirAll(p, 0o755); err != nil {
			return err
		}
	}
	return nil
}

// syncPlan works out how to turn dst into src: what to remove (mirror only),
// which directories to create, and the files to delta-copy. A file whose
// destination has the same size and mtime is skipped (counted in skipped)
// unless checksum is set.
func syncPlan(src, dst []scanEntry, mode syncMode, checksum bool) (remove, mkdir []string, files []scanEntry, skipped int, err error) {
	if mode != syncAdditive && mode != syncMirror {
		return nil, nil, nil, 0, fmt.Errorf("unknown sync mode %q (additive, mirror)", mode)
	}
	srcBy := map[string]scanEntry{}
	for _, e := range src {
		srcBy[e.Path] = e
	}
	dstBy := map[string]scanEntry{}
	for _, e := range dst {
		dstBy[e.Path] = e
	}
	sort.Slice(dst, func(i, j int) bool { return dst[i].Path < dst[j].Path })
	gone := map[string]bool{}
	for _, d := range dst {
		s, ok := srcBy[d.Path]
		if ok && s.Dir == d.Dir {
			continue
		}
		if mode == syncAdditive {
			if ok {
				return nil, nil, nil, 0, fmt.Errorf("%s is a folder on one side and a file on the other; mirror mode replaces it", d.Path)
			}
			continue
		}
		if removedAncestor(d.Path, gone) {
			continue
		}
		gone[d.Path] = true
		remove = append(remove, d.Path)
	}
	for _, s := range src {
		d, ok := dstBy[s.Path]
		have := ok && d.Dir == s.Dir && !gone[s.Path] && !removedAncestor(s.Path, gone)
		switch {
		case s.Dir && !have:
			mkdir = append(mkdir, s.Path)
		case !s.Dir && have && !checksum && sameFile(s, d):
			skipped++
		case !s.Dir:
			files = append(files, s)
		}
	}
	return remove, mkdir, files, skipped, nil
}

func sameFile(a, b scanEntry) bool {
	return a.Size == b.Size && time.Duration(a.Mtime-b.Mtime).Abs() <= mtimeWindow
}

func removedAncestor(p string, gone map[string]bool) bool {
	for i := strings.LastIndexByte(p, '/'); i > 0; i = strings.LastIndexByte(p[:i], '/') {
		if gone[p[:i]] {
			return true
		}
	}
	return false
}

// push copies a local file or folder to remote on p, with a progress row
// and, when done, a log line linking the local path.
func push(p *peer, local, remote string, o syncOpts) (ctrlResp, error) {
	exists, isDir, src, err := scanTree(local)
	if err != nil {
		return ctrlResp{}, err
	}
	if !exists {
		return ctrlResp{}, fmt.Errorf("%s does not exist", local)
	}
	d, err := callControl(p, "scan", scanArgs{Path: remote})
	if err != nil || !d.OK {
		return d, err
	}
	if d.Exists && d.IsDir != isDir {
		return ctrlResp{}, fmt.Errorf("%s is a %s here and a %s on %s", leaf(local), kind(isDir), kind(d.IsDir), p.Name)
	}
	r, err := syncTree(p, local, remote, isDir, src, d.Entries, o, sending, func(a prepareArgs) error {
		t, err := callControl(p, "prepare", a)
		if err == nil && !t.OK {
			err = errors.New(t.Err)
		}
		return err
	})
	if err == nil {
		appendFileLog("pushed ", local, fmt.Sprintf(" to %s: %s (%s)", p.Name, leaf(remote), syncSummary(r)))
	}
	return r, err
}

// pull copies a file or folder remote on p to local, with a progress row and,
// when done, a log line linking the local path.
func pull(p *peer, remote, local string, o syncOpts) (ctrlResp, error) {
	s, err := callControl(p, "scan", scanArgs{Path: remote})
	if err != nil || !s.OK {
		return s, err
	}
	if !s.Exists {
		return ctrlResp{}, fmt.Errorf("%s does not exist on %s", remote, p.Name)
	}
	exists, isDir, dst, err := scanTree(local)
	if err != nil {
		return ctrlResp{}, err
	}
	if exists && isDir != s.IsDir {
		return ctrlResp{}, fmt.Errorf("%s is a %s on %s and a %s here", leaf(remote), kind(s.IsDir), p.Name, kind(isDir))
	}
	r, err := syncTree(p, local, remote, s.IsDir, s.Entries, dst, o, receiving, prepareTree)
	if err == nil {
		appendFileLog("pulled ", local, fmt.Sprintf(" from %s: %s (%s)", p.Name, leaf(remote), syncSummary(r)))
	}
	return r, err
}

func kind(isDir bool) string {
	if isDir {
		return "folder"
	}
	return "file"
}

// syncTree turns the destination into the source: plans, prepares the
// destination folder (prepare runs on the destination side), then copies the
// files over parallel sessions under one progress row.
func syncTree(p *peer, local, remote string, isDir bool, src, dst []scanEntry, o syncOpts, dir direction, prepare func(prepareArgs) error) (ctrlResp, error) {
	if o.Conns < 1 || o.Conns > maxConns {
		return ctrlResp{}, fmt.Errorf("connections must be 1..%d, not %d", maxConns, o.Conns)
	}
	remove, mkdir, files, skipped, err := syncPlan(src, dst, o.Mode, o.Checksum)
	if err != nil {
		return ctrlResp{}, err
	}
	destRoot, op := remote, opPushFiles
	if dir == receiving {
		destRoot, op = local, opPullFiles
	}
	if isDir {
		if err := prepare(prepareArgs{Root: destRoot, Remove: remove, Mkdir: mkdir}); err != nil {
			return ctrlResp{}, err
		}
	}
	out := ctrlResp{OK: true, Files: len(files), Skipped: skipped, Removed: len(remove)}
	jobs := make([]fileJob, len(files))
	var total int64
	for i, f := range files {
		j := fileJob{Local: local, Remote: remote, Size: f.Size, Mtime: f.Mtime}
		if isDir {
			j.Local, j.Remote = filepath.Join(local, filepath.FromSlash(f.Path)), remote+"/"+f.Path
		}
		jobs[i] = j
		total += f.Size
	}
	for _, f := range src {
		out.N += f.Size
	}
	name := filepath.Base(local)
	if isDir {
		name += "/"
	}
	pr := newProgress(nil, nil, dir, name, local, p.Name, 0, total)
	defer pr.done()
	out.Sent, err = copyFiles(p, op, sessionArgs{ID: rand.Text(), Root: remote, Folder: isDir, Size: total}, jobs, o.Conns, pr)
	if err != nil {
		return ctrlResp{}, err
	}
	return out, nil
}

func syncSummary(r ctrlResp) string {
	s := humanBytes(float64(r.N)) + ", " + humanBytes(float64(r.Sent)) + " sent"
	if r.Files > 0 {
		s += fmt.Sprintf(", %d files copied", r.Files)
	}
	if r.Skipped > 0 {
		s += fmt.Sprintf(", %d unchanged", r.Skipped)
	}
	if r.Removed > 0 {
		s += fmt.Sprintf(", %d removed", r.Removed)
	}
	return s
}
