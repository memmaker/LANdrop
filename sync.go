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
	if err != nil || !st.IsDir() {
		return err == nil, false, nil, err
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

// pushDir syncs the local folder into remote on p.
func pushDir(p *peer, local, remote string, mode syncMode) (ctrlResp, error) {
	_, isDir, src, err := scanTree(local)
	if err != nil || !isDir {
		return ctrlResp{}, fmt.Errorf("%s is not a folder: %v", local, err)
	}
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
	out := ctrlResp{OK: true, Removed: len(remove)}
	for _, f := range files {
		fr, err := putFile(p, "put", filepath.Join(local, filepath.FromSlash(f.Path)), remote+"/"+f.Path)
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
	out := ctrlResp{OK: true, Removed: len(remove)}
	for _, f := range files {
		fr, err := getFile(p, remote+"/"+f.Path, filepath.Join(local, filepath.FromSlash(f.Path)))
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
