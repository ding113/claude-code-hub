// Command obsdiff compares two E2E observation files (JSON lines written by the
// suite via CCH_E2E_OBSERVE_FILE) and prints observations that differ or exist
// on one side only. Exit status 1 means differences were found.
//
//	obsdiff base/results/observations-A.jsonl cand/results/observations-B.jsonl
package main

import (
	"bufio"
	"encoding/json"
	"fmt"
	"os"
	"sort"
)

type observation struct {
	Test  string          `json:"test"`
	Name  string          `json:"name"`
	Value json.RawMessage `json:"value"`
}

func load(path string) (map[string]string, error) {
	f, err := os.Open(path)
	if err != nil {
		return nil, err
	}
	defer f.Close()
	out := map[string]string{}
	sc := bufio.NewScanner(f)
	sc.Buffer(make([]byte, 1<<20), 1<<20)
	line := 0
	for sc.Scan() {
		line++
		var o observation
		if err := json.Unmarshal(sc.Bytes(), &o); err != nil {
			return nil, fmt.Errorf("%s:%d: %w", path, line, err)
		}
		if o.Test == "" || o.Name == "" || o.Value == nil {
			return nil, fmt.Errorf("%s:%d: incomplete observation", path, line)
		}
		// Re-encode for a canonical key order.
		var v any
		_ = json.Unmarshal(o.Value, &v)
		canon, _ := json.Marshal(v)
		out[o.Test+" :: "+o.Name] = string(canon)
	}
	if err := sc.Err(); err != nil {
		return nil, fmt.Errorf("%s:%d: %w", path, line+1, err)
	}
	return out, nil
}

func main() {
	if len(os.Args) != 3 {
		fmt.Fprintln(os.Stderr, "usage: obsdiff <a.jsonl> <b.jsonl>")
		os.Exit(2)
	}
	a, err := load(os.Args[1])
	if err != nil {
		fmt.Fprintln(os.Stderr, err)
		os.Exit(2)
	}
	b, err := load(os.Args[2])
	if err != nil {
		fmt.Fprintln(os.Stderr, err)
		os.Exit(2)
	}
	keys := map[string]bool{}
	for k := range a {
		keys[k] = true
	}
	for k := range b {
		keys[k] = true
	}
	sorted := make([]string, 0, len(keys))
	for k := range keys {
		sorted = append(sorted, k)
	}
	sort.Strings(sorted)
	diffs := 0
	for _, k := range sorted {
		va, okA := a[k]
		vb, okB := b[k]
		switch {
		case okA && okB && va == vb:
			fmt.Printf("same  %s = %s\n", k, va)
		default:
			diffs++
			if !okA {
				va = "(missing)"
			}
			if !okB {
				vb = "(missing)"
			}
			fmt.Printf("DIFF  %s\n      a: %s\n      b: %s\n", k, va, vb)
		}
	}
	if diffs > 0 {
		os.Exit(1)
	}
}
