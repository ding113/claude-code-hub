package e2e

import "testing"

func TestVersionAtLeast(t *testing.T) {
	cases := []struct {
		have, want string
		ok         bool
	}{
		{"0.10.0", "0.10.0", true},
		{"0.10.1", "0.10.0", true},
		{"0.9.8", "0.10.0", false},
		{"1.0", "0.10.0", true},
		{"0.10", "0.10.0", true},
		{"", "0.10.0", false},
		{"0.x.0", "0.10.0", false},
	}
	for _, c := range cases {
		if got := versionAtLeast(c.have, c.want); got != c.ok {
			t.Errorf("versionAtLeast(%q, %q) = %v, want %v", c.have, c.want, got, c.ok)
		}
	}
}
