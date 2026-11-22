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
	"fmt"
	"io/fs"
	"os"
	"path/filepath"
	"sort"
	"strings"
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
}

type scanArgs struct {
	Path string `json:"path"`
}

// prepareArgs readies a destination folder: first removes, then creates directories (root too).
type prepareArgs struct {
	Root   string   `json:"root"`
	Remove []string `json:"remove,omitempty"`
	Mkdir  []string `json:"mkdir,omitempty"`
}

// scanTree lists every file and folder below root. Sizes only feed the byte
// count; files are compared by block hash when copied. A missing root is not
// an error: exists is false.
func scanTree(root string) (exists, isDir bool, entries []scanEntry, err error) {
	root = expandHome(root)
	st, err := os.Stat(root)
	if os.IsNotExist(err) {
		return false, false, nil, nil
	}
	if err != nil {
		return false, false, nil, err
	}
	if !st.IsDir() { // a file: one entry, its size
		return true, false, []scanEntry{{Size: st.Size()}}, nil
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
			e.Size = info.Size()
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
// which directories to create, and the files to delta-copy (all of src's).
func syncPlan(src, dst []scanEntry, mode syncMode) (remove, mkdir []string, files []scanEntry, err error) {
	if mode != syncAdditive && mode != syncMirror {
		return nil, nil, nil, fmt.Errorf("unknown sync mode %q (additive, mirror)", mode)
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
				return nil, nil, nil, fmt.Errorf("%s is a folder on one side and a file on the other; mirror mode replaces it", d.Path)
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
		case !s.Dir:
			files = append(files, s)
		}
	}
	return remove, mkdir, files, nil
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
func push(p *peer, local, remote string, mode syncMode) (ctrlResp, error) {
	exists, isDir, src, err := scanTree(local)
	if err != nil {
		return ctrlResp{}, err
	}
	if !exists {
		return ctrlResp{}, fmt.Errorf("%s does not exist", local)
	}
	var r ctrlResp
	if isDir {
		r, err = pushDir(p, local, remote, mode, src)
	} else {
		r, err = copyOne(p, local, src[0].Size, sending, func(pr *progress) (ctrlResp, error) { return putFile(p, "put", local, remote, pr) })
	}
	if err == nil && r.OK {
		appendFileLog("pushed ", local, fmt.Sprintf(" to %s: %s (%s)", p.Name, leaf(remote), syncSummary(r)))
	}
	return r, err
}

// pull copies a file or folder remote on p to local, with a progress row and,
// when done, a log line linking the local path.
func pull(p *peer, remote, local string, mode syncMode) (ctrlResp, error) {
	l, err := callControl(p, "scan", scanArgs{Path: remote})
	if err != nil {
		return ctrlResp{}, err
	}
	var r ctrlResp
	if l.OK && l.IsDir { // !OK: a peer without scan; treat remote as a file
		r, err = pullDir(p, remote, local, mode, l.Entries)
	} else {
		r, err = copyOne(p, local, l.N, receiving, func(pr *progress) (ctrlResp, error) { return getFile(p, remote, local, pr) })
	}
	if err == nil && r.OK {
		appendFileLog("pulled ", local, fmt.Sprintf(" from %s: %s (%s)", p.Name, leaf(remote), syncSummary(r)))
	}
	return r, err
}

// copyOne runs one file copy of size bytes under its own progress row.
func copyOne(p *peer, local string, size int64, dir direction, run func(*progress) (ctrlResp, error)) (ctrlResp, error) {
	pr := newProgress(nil, nil, dir, filepath.Base(local), local, p.Name, 0, size)
	defer pr.done()
	return run(pr)
}

func syncSummary(r ctrlResp) string {
	s := humanBytes(float64(r.N)) + ", " + humanBytes(float64(r.Sent)) + " sent"
	if r.Files > 0 {
		s += fmt.Sprintf(", %d files", r.Files)
	}
	if r.Removed > 0 {
		s += fmt.Sprintf(", %d removed", r.Removed)
	}
	return s
}

// copyTree delta-copies every file of a sync plan under one progress row
// spanning the whole folder. copyFile copies one file by its relative path.
func copyTree(p *peer, root string, dir direction, files []scanEntry, out ctrlResp, copyFile func(rel string, pr *progress) (ctrlResp, error)) (ctrlResp, error) {
	var total int64
	for _, f := range files {
		total += f.Size
	}
	pr := newProgress(nil, nil, dir, filepath.Base(root)+"/", root, p.Name, 0, total)
	defer pr.done()
	for _, f := range files {
		if pr.cancelled.Load() {
			return out, errCancelled
		}
		fr, err := copyFile(f.Path, pr)
		if pr.cancelled.Load() {
			return out, errCancelled
		}
		if err == nil && !fr.OK {
			err = fmt.Errorf("%s", fr.Err)
		}
		if err != nil {
			return out, fmt.Errorf("%s: %w", f.Path, err)
		}
		out.Files++
		out.N += f.Size
		out.Sent += fr.Sent
	}
	return out, nil
}

// pushDir syncs the local folder into remote on p.
func pushDir(p *peer, local, remote string, mode syncMode, src []scanEntry) (ctrlResp, error) {
	r, err := callControl(p, "scan", scanArgs{Path: remote})
	if err != nil || !r.OK {
		return r, err
	}
	if r.Exists && !r.IsDir {
		return ctrlResp{}, fmt.Errorf("%s on %s is a file, not a folder", remote, p.Name)
	}
	remove, mkdir, files, err := syncPlan(src, r.Entries, mode)
	if err != nil {
		return ctrlResp{}, err
	}
	if t, err := callControl(p, "prepare", prepareArgs{Root: remote, Remove: remove, Mkdir: mkdir}); err != nil || !t.OK {
		return t, err
	}
	return copyTree(p, local, sending, files, ctrlResp{OK: true, Removed: len(remove)}, func(rel string, pr *progress) (ctrlResp, error) {
		return putFile(p, "put", filepath.Join(local, filepath.FromSlash(rel)), remote+"/"+rel, pr)
	})
}

// pullDir syncs remote on p into the local folder.
func pullDir(p *peer, remote, local string, mode syncMode, src []scanEntry) (ctrlResp, error) {
	exists, isDir, dst, err := scanTree(local)
	if err != nil {
		return ctrlResp{}, err
	}
	if exists && !isDir {
		return ctrlResp{}, fmt.Errorf("%s is a file, not a folder", local)
	}
	remove, mkdir, files, err := syncPlan(src, dst, mode)
	if err != nil {
		return ctrlResp{}, err
	}
	if err := prepareTree(prepareArgs{Root: local, Remove: remove, Mkdir: mkdir}); err != nil {
		return ctrlResp{}, err
	}
	return copyTree(p, local, receiving, files, ctrlResp{OK: true, Removed: len(remove)}, func(rel string, pr *progress) (ctrlResp, error) {
		return getFile(p, remote+"/"+rel, filepath.Join(local, filepath.FromSlash(rel)), pr)
	})
}
