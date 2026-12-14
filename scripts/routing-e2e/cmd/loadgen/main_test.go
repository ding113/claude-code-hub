package main

import (
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func TestWriteWorldKeepsKeyPrivate(t *testing.T) {
	dir := t.TempDir()
	path := filepath.Join(dir, "world.json")
	for _, id := range []int{1, 2} {
		if id == 2 {
			if err := os.Chmod(path, 0o644); err != nil {
				t.Fatal(err)
			}
		}
		if err := writeWorld(path, World{KeyID: id, Key: "test-only"}); err != nil {
			t.Fatal(err)
		}
		info, err := os.Stat(path)
		if err != nil {
			t.Fatal(err)
		}
		if info.Mode().Perm() != 0o600 {
			t.Fatalf("permissions %o", info.Mode().Perm())
		}
		data, err := os.ReadFile(path)
		if err != nil {
			t.Fatal(err)
		}
		var got World
		if json.Unmarshal(data, &got) != nil || got.KeyID != id || got.Key != "test-only" {
			t.Fatal("unexpected load world")
		}
	}
	if err := writeWorld(dir, World{}); err == nil {
		t.Fatal("expected failure when replacing a directory")
	}
	entries, err := os.ReadDir(dir)
	if err != nil || len(entries) != 1 {
		t.Fatalf("unexpected temporary files: %v, %v", entries, err)
	}
}

func TestRunTagIsUniqueForRepeatedLabels(t *testing.T) {
	a, b := uniqueRunTag("repeat"), uniqueRunTag("repeat")
	if !strings.HasPrefix(a, "repeat-") || !strings.HasPrefix(b, "repeat-") || a == b {
		t.Fatalf("unexpected run tags: %s and %s", a, b)
	}
}
