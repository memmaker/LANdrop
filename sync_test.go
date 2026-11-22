package main

import (
	"os"
	"path/filepath"
	"reflect"
	"testing"
)

func TestSyncPlan(t *testing.T) {
	src := []treeEntry{{Path: "a", Dir: true}, {Path: "a/f", Size: 1}, {Path: "x"}}
	dst := []treeEntry{{Path: "a", Dir: true}, {Path: "a/old"}, {Path: "x", Dir: true}, {Path: "x/y"}, {Path: "gone", Dir: true}, {Path: "gone/z"}}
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

func TestEditTreeStaysInside(t *testing.T) {
	root := t.TempDir()
	if err := editTree(treeArgs{Root: root, Remove: []string{"../x"}}); err == nil {
		t.Fatal("removed outside root")
	}
	if err := editTree(treeArgs{Root: filepath.Join(root, "r"), Mkdir: []string{"a/b"}}); err != nil {
		t.Fatal(err)
	}
	if _, err := os.Stat(filepath.Join(root, "r", "a", "b")); err != nil {
		t.Fatal(err)
	}
}
