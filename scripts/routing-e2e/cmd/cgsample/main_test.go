package main

import (
	"os"
	"path/filepath"
	"testing"
)

func TestDetectRecreatedGroup(t *testing.T) {
	dir := filepath.Join(t.TempDir(), "group")
	if err := os.Mkdir(dir, 0700); err != nil {
		t.Fatal(err)
	}
	g, err := os.Open(dir)
	if err != nil {
		t.Fatal(err)
	}
	defer g.Close()
	if !sameGroup(g) {
		t.Fatal("missing original group")
	}
	if err := os.Rename(dir, dir+".old"); err != nil {
		t.Fatal(err)
	}
	if sameGroup(g) {
		t.Fatal("missing group accepted")
	}
	if err := os.Mkdir(dir, 0700); err != nil {
		t.Fatal(err)
	}
	if sameGroup(g) {
		t.Fatal("recreated group accepted")
	}
}
