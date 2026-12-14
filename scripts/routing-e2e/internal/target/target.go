// Package target resolves which behavior to assert for a routing test image.
package target

import "fmt"

// CandidateChecks enables stricter assertions even for source builds reporting
// the previous release. Only relax checks for the known or explicit baseline.
func CandidateChecks(target, image string) (bool, error) {
	switch target {
	case "baseline":
		return false, nil
	case "candidate":
		return true, nil
	case "":
		return image != "ghcr.io/ding113/claude-code-hub:v0.9.8", nil
	default:
		return false, fmt.Errorf("unknown CCH_E2E_TARGET %q", target)
	}
}
