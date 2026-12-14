package main

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func TestLatest(t *testing.T) {
	dir := t.TempDir()
	write := func(name, text string) {
		t.Helper()
		if err := os.WriteFile(filepath.Join(dir, name), []byte(text), 0600); err != nil {
			t.Fatal(err)
		}
	}
	write("bench-long-20260101T000001.json", `{"image":"old","scenario":"long"}`)
	write("bench-long-20260101T000002-accounting.json", `{"ok":1}`)
	write("bench-long-20260101T000002-load.json", `{}`)
	write("bench-long-20260101T000002-cgroup.json", `{}`)
	const newest = "bench-long-20260101T000002.json"
	write(newest, `{"image":"latest","scenario":"long"}`)
	got, err := latest(dir)
	if err != nil || len(got) != 1 || got["long"].Image != "latest" {
		t.Fatal(got, err)
	}
	for _, corrupt := range []string{`{"image":`, `{}`} {
		write(newest, corrupt)
		if _, err := latest(dir); err == nil || !strings.Contains(err.Error(), newest) {
			t.Fatalf("expected error for %s, got %v", newest, err)
		}
	}
}
