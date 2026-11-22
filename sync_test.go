package main

import (
	"os"
	"path/filepath"
	"reflect"
	"testing"
)

func TestSyncPlan(t *testing.T) {
	src := []scanEntry{{Path: "a", Dir: true}, {Path: "a/f", Size: 1}, {Path: "x"}}
	dst := []scanEntry{{Path: "a", Dir: true}, {Path: "a/old"}, {Path: "x", Dir: true}, {Path: "x/y"}, {Path: "gone", Dir: true}, {Path: "gone/z"}}
	if _, _, _, err := syncPlan(src, dst, syncAdditive); err == nil {
		t.Fatal("additive accepted a file/folder conflict")
	}
	rm, mk, files, err := syncPlan(src, dst, syncMirror)
	if err != nil {
		t.Fatal(err)
	}
	if want := []string{"a/old", "gone", "x"}; !reflect.DeepEqual(rm, want) {
		t.Errorf("remove %v, want %v", rm, want)
	}
	if len(mk) != 0 || len(files) != 2 {
		t.Errorf("mkdir %v files %v", mk, files)
	}
	rm, _, _, err = syncPlan(src[:2], dst[:2], syncAdditive)
	if err != nil || len(rm) != 0 {
		t.Errorf("additive removed %v (%v)", rm, err)
	}
}

func TestPrepareTreeStaysInside(t *testing.T) {
	root := t.TempDir()
	if err := prepareTree(prepareArgs{Root: root, Remove: []string{"../x"}}); err == nil {
		t.Fatal("removed outside root")
	}
	if err := prepareTree(prepareArgs{Root: filepath.Join(root, "r"), Mkdir: []string{"a/b"}}); err != nil {
		t.Fatal(err)
	}
	if _, err := os.Stat(filepath.Join(root, "r", "a", "b")); err != nil {
		t.Fatal(err)
	}
}

func TestLeaf(t *testing.T) {
	for in, want := range map[string]string{`C:\Users\Public\big\`: "big", "/tmp/x/y.bin": "y.bin", "C:/a/b": "b", "plain": "plain"} {
		if got := leaf(in); got != want {
			t.Errorf("leaf(%q) = %q, want %q", in, got, want)
		}
	}
}
