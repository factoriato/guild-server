// Package assign implements Crossroads' deterministic assignment
// (TECH_SPEC §7.2). The Unity and Godot SDKs implement the same function and
// run the shared vectors in contracts/testvectors/assignment.json.
package assign

import (
	"crypto/sha256"
	"encoding/binary"
	"strconv"
	"strings"
	"time"
)

// Buckets is the assignment resolution: 10,000 buckets (0.01%).
const Buckets = 10000

// Variant is one arm with a weight out of Buckets (weights sum to Buckets).
type Variant struct {
	ID     string `json:"id"`
	Weight int    `json:"weight"`
}

// Audience restricts who enters an experiment. Empty fields match everyone.
type Audience struct {
	Platforms      []string `json:"platforms,omitempty"`
	MinVersion     string   `json:"min_version,omitempty"`
	MaxVersion     string   `json:"max_version,omitempty"`
	NewPlayersDays int      `json:"new_players_days,omitempty"`
}

// Player is what the audience is checked against.
type Player struct {
	ID         string
	Platform   string
	AppVersion string
	CreatedAt  time.Time
}

// Hash returns the two bucket numbers for a player in an experiment.
func Hash(salt, playerID string) (allocBucket, variantBucket int) {
	h := sha256.Sum256([]byte(salt + ":" + playerID))
	return int(binary.BigEndian.Uint64(h[0:8]) % Buckets), int(binary.BigEndian.Uint64(h[8:16]) % Buckets)
}

// Assign returns the variant ID, or "" when the player is outside the
// allocation. allocationPct is 0–100 (two decimals are meaningful).
func Assign(salt, playerID string, allocationPct float64, variants []Variant) string {
	a, v := Hash(salt, playerID)
	if float64(a) >= allocationPct*100 {
		return ""
	}
	cum := 0
	for _, x := range variants {
		cum += x.Weight
		if v < cum {
			return x.ID
		}
	}
	return ""
}

// Matches reports whether the player is in the audience at now.
func (a Audience) Matches(p Player, now time.Time) bool {
	if len(a.Platforms) > 0 {
		ok := false
		for _, pl := range a.Platforms {
			ok = ok || strings.EqualFold(pl, p.Platform)
		}
		if !ok {
			return false
		}
	}
	if a.MinVersion != "" && CompareVersions(p.AppVersion, a.MinVersion) < 0 {
		return false
	}
	if a.MaxVersion != "" && CompareVersions(p.AppVersion, a.MaxVersion) > 0 {
		return false
	}
	if a.NewPlayersDays > 0 && (p.CreatedAt.IsZero() || now.Sub(p.CreatedAt) > time.Duration(a.NewPlayersDays)*24*time.Hour) {
		return false
	}
	return true
}

// CompareVersions compares dotted versions numerically; a pre-release
// suffix ("1.5.0-beta") sorts with its release's numbers, so 1.5.0-beta ≥
// 1.4.0 (BRIEF: app_version ≥ 1.4.0 includes 1.5.0-beta), and below 1.5.0.
func CompareVersions(a, b string) int {
	na, pa := splitVersion(a)
	nb, pb := splitVersion(b)
	for i := range max(len(na), len(nb)) {
		var x, y int
		if i < len(na) {
			x = na[i]
		}
		if i < len(nb) {
			y = nb[i]
		}
		if x != y {
			if x < y {
				return -1
			}
			return 1
		}
	}
	switch {
	case pa == pb:
		return 0
	case pa == "": // release > pre-release
		return 1
	case pb == "":
		return -1
	case pa < pb:
		return -1
	}
	return 1
}

func splitVersion(v string) ([]int, string) {
	v = strings.TrimPrefix(strings.TrimSpace(v), "v")
	pre := ""
	if i := strings.IndexAny(v, "-+"); i >= 0 {
		v, pre = v[:i], v[i+1:]
	}
	var out []int
	for _, p := range strings.Split(v, ".") {
		n, _ := strconv.Atoi(p)
		out = append(out, n)
	}
	return out, pre
}
