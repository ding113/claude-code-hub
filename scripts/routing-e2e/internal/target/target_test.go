package target

import "testing"

func TestCandidateChecks(t *testing.T) {
	const baseline = "ghcr.io/ding113/claude-code-hub:v0.9.8"
	for _, tc := range []struct {
		target, image string
		want          bool
	}{
		{"", baseline, false},
		{"", "local:dev", true},
		{"", "", true},
		{"baseline", "local:old", false},
		{"candidate", baseline, true},
	} {
		if got, err := CandidateChecks(tc.target, tc.image); err != nil || got != tc.want {
			t.Errorf("target %q image %q: got %v, %v", tc.target, tc.image, got, err)
		}
	}
	if _, err := CandidateChecks("typo", ""); err == nil {
		t.Fatal("invalid target accepted")
	}
}
