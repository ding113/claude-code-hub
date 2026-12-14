package main

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func TestLoad(t *testing.T) {
	path := filepath.Join(t.TempDir(), "observations.jsonl")
	const first = `{"test":"a","name":"b","value":{"z":1,"a":2}}` + "\n"
	for _, tail := range []string{"", `{"name":`, `{}`} {
		if err := os.WriteFile(path, []byte(first+tail), 0600); err != nil {
			t.Fatal(err)
		}
		got, err := load(path)
		if tail == "" {
			if err != nil || got["a :: b"] != `{"a":2,"z":1}` {
				t.Fatal(got, err)
			}
		} else if err == nil || !strings.Contains(err.Error(), path+":2") {
			t.Fatalf("expected error on line 2, got %v", err)
		}
	}
}
