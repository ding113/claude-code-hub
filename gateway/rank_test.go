package main

import (
	"net/http"
	"net/http/httptest"
	"strconv"
	"strings"
	"testing"
)

func TestManual(t *testing.T) {
	for _, test := range []struct {
		name          string
		providers     []candidate
		first, second int
		want          float64
	}{
		{"lower priority number wins", []candidate{{8, 4, 100}, {7, 1, 1}}, 7, 0, 1},
		{"weight within tier", []candidate{{7, 1, 3}, {8, 1, 1}, {9, 2, 100}}, 7, 8, 0.75},
		{"mixed zero", []candidate{{7, 2, 0}, {8, 2, 100}}, 8, 0, 1},
		{"zero tier before weighted tier", []candidate{{9, 6, 100}, {7, 3, 0}, {8, 3, 0}}, 7, 8, 0.5},
		{"one survivor", []candidate{{5, 8, 0}}, 5, 0, 1},
	} {
		t.Run(test.name, func(t *testing.T) {
			first := 0
			for i := range 4000 {
				id := chooseProvider(test.providers, strconv.Itoa(i))
				if id == test.first {
					first++
				} else if id != test.second || id == 0 {
					t.Fatalf("unexpected provider %d", id)
				}
			}
			if p := float64(first) / 4000; p < test.want-.03 || p > test.want+.03 {
				t.Fatalf("got %g, want %g", p, test.want)
			}
		})
	}
}

func TestRankRPC(t *testing.T) {
	for _, b := range []string{"[]", "null", "bad", `[{"id":5,"priority":4,"weight":10}]`} {
		w := httptest.NewRecorder()
		rank(w, httptest.NewRequest("POST", "/rank", strings.NewReader(b)))
		if strings.Contains(b, "id") {
			if w.Code != http.StatusOK || w.Body.String() != "5\n" {
				t.Fatal(w)
			}
		} else if w.Code != http.StatusBadRequest {
			t.Fatal(w.Code)
		}
	}
}
