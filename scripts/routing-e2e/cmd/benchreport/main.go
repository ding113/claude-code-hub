// Command benchreport compares bench results of two stacks (for example the
// 0.9.8 baseline and the candidate) and prints a Markdown table. For each
// scenario it uses the newest bench-<scenario>-<ts>.json in each results dir.
//
//	benchreport -a ~/.cache/cch-routing-e2e/base/results -b ~/.cache/cch-routing-e2e/cand/results
package main

import (
	"encoding/json"
	"flag"
	"fmt"
	"log"
	"os"
	"path/filepath"
	"sort"
	"strings"
)

type benchResult struct {
	Image    string `json:"image"`
	Scenario string `json:"scenario"`
	Load     struct {
		Requests      int            `json:"requests"`
		OK            int            `json:"ok"`
		ErrorRate     float64        `json:"errorRate"`
		Errors        map[string]int `json:"errors"`
		RPS           float64        `json:"rps"`
		TTFB          latency        `json:"ttfbMs"`
		OverheadTotal latency        `json:"overheadTotalMs"`
		PeakInflight  int64          `json:"peakInflight"`
	} `json:"load"`
	App struct {
		PeakMemoryMiB float64 `json:"peakMemoryMiB"`
		CgroupPeakMiB float64 `json:"cgroupPeakMiB"`
		AvgCPUCores   float64 `json:"avgCpuCores"`
		OOMKillEvents int64   `json:"oomKillEvents"`
	} `json:"app"`
	Accounting *struct {
		OK              int `json:"ok"`
		Unfinished      int `json:"unfinished"`
		OKWithoutTokens int `json:"okWithoutTokens"`
		OKWithoutCost   int `json:"okWithoutCost"`
	} `json:"accounting"`
}

type latency struct {
	P50 float64 `json:"p50"`
	P99 float64 `json:"p99"`
}

// latest maps scenario -> newest result in dir.
func latest(dir string) (map[string]benchResult, error) {
	entries, err := os.ReadDir(dir) // Sorted by name, including the timestamp.
	if err != nil {
		return nil, err
	}
	out := map[string]benchResult{}
	for _, entry := range entries {
		name := entry.Name()
		if entry.IsDir() || !strings.HasPrefix(name, "bench-") || !strings.HasSuffix(name, ".json") ||
			strings.HasSuffix(name, "-cgroup.json") || strings.HasSuffix(name, "-load.json") || strings.HasSuffix(name, "-accounting.json") {
			continue
		}
		f := filepath.Join(dir, name)
		data, err := os.ReadFile(f)
		if err != nil {
			return nil, err
		}
		var r benchResult
		if err := json.Unmarshal(data, &r); err != nil {
			return nil, fmt.Errorf("%s: %w", f, err)
		}
		if r.Scenario == "" {
			return nil, fmt.Errorf("%s: missing scenario", f)
		}
		out[r.Scenario] = r
	}
	return out, nil
}

func errs(m map[string]int) string {
	if len(m) == 0 {
		return "0"
	}
	keys := make([]string, 0, len(m))
	for k := range m {
		keys = append(keys, k)
	}
	sort.Strings(keys)
	parts := make([]string, 0, len(keys))
	for _, k := range keys {
		parts = append(parts, fmt.Sprintf("%s:%d", k, m[k]))
	}
	return strings.Join(parts, " ")
}

func row(label string, r benchResult, ok bool) string {
	if !ok {
		return fmt.Sprintf("| %s | - | - | - | - | - | - | - | - | - |", label)
	}
	acct := "-"
	if a := r.Accounting; a != nil {
		acct = fmt.Sprintf("rows ok %d, unfinished %d, no tokens %d, no cost %d", a.OK, a.Unfinished, a.OKWithoutTokens, a.OKWithoutCost)
	}
	return fmt.Sprintf("| %s | %d/%d | %s | %.1f | %.0f | %.0f | %.0f | %.2f | %d | %s |",
		label, r.Load.OK, r.Load.Requests, errs(r.Load.Errors), r.Load.RPS,
		r.Load.OverheadTotal.P50, r.Load.OverheadTotal.P99,
		max(r.App.PeakMemoryMiB, r.App.CgroupPeakMiB), r.App.AvgCPUCores, r.App.OOMKillEvents, acct)
}

func main() {
	a := flag.String("a", "", "results dir of stack A (baseline)")
	b := flag.String("b", "", "results dir of stack B (candidate)")
	flag.Parse()
	if *a == "" {
		log.Fatal("-a is required")
	}
	ra, err := latest(*a)
	if err != nil {
		log.Fatal(err)
	}
	rb := map[string]benchResult{}
	if *b != "" {
		rb, err = latest(*b)
		if err != nil {
			log.Fatal(err)
		}
	}
	names := map[string]bool{}
	for k := range ra {
		names[k] = true
	}
	for k := range rb {
		names[k] = true
	}
	sorted := make([]string, 0, len(names))
	for k := range names {
		sorted = append(sorted, k)
	}
	sort.Strings(sorted)
	fmt.Println("| scenario / image | ok/requests | errors | rps | overhead p50 ms | overhead p99 ms | peak MiB | avg CPU | OOM kills | accounting |")
	fmt.Println("|---|---|---|---|---|---|---|---|---|---|")
	for _, name := range sorted {
		x, okA := ra[name]
		y, okB := rb[name]
		fmt.Println(row(name+" / "+imageOr(x, okA, "A"), x, okA))
		if *b != "" {
			fmt.Println(row(name+" / "+imageOr(y, okB, "B"), y, okB))
		}
	}
}

func imageOr(r benchResult, ok bool, fallback string) string {
	if !ok || r.Image == "" {
		return fallback
	}
	if i := strings.LastIndex(r.Image, "/"); i >= 0 {
		return r.Image[i+1:]
	}
	return r.Image
}
