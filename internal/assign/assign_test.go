package assign

import (
	"encoding/json"
	"flag"
	"fmt"
	"os"
	"testing"
	"time"
)

var update = flag.Bool("update", false, "rewrite contracts/testvectors/assignment.json")

const vectorsPath = "../../contracts/testvectors/assignment.json"

type vector struct {
	Salt          string    `json:"salt"`
	PlayerID      string    `json:"player_id"`
	AllocationPct float64   `json:"allocation_pct"`
	Variants      []Variant `json:"variants"`
	AllocBucket   int       `json:"alloc_bucket"`
	VariantBucket int       `json:"variant_bucket"`
	Expected      string    `json:"expected"`
}

type vectorFile struct {
	Description string   `json:"description"`
	Vectors     []vector `json:"vectors"`
}

func generate() vectorFile {
	f := vectorFile{Description: "Crossroads assignment (TECH_SPEC §7.2): h = SHA-256(salt + ':' + player_id); alloc_bucket = uint64_be(h[0:8]) % 10000; variant_bucket = uint64_be(h[8:16]) % 10000; in = alloc_bucket < allocation_pct * 100; variant = first whose cumulative weight > variant_bucket. expected is '' when outside the allocation. Go, C# and GDScript must all pass these."}
	splits := [][]Variant{
		{{"control", 5000}, {"b", 5000}},
		{{"control", 3334}, {"b", 3333}, {"c", 3333}},
		{{"rollout", 10000}},
		{{"control", 9000}, {"b", 1000}},
	}
	allocs := []float64{100, 50, 10, 1, 0.5, 0}
	i := 0
	for _, salt := range []string{"exp_cabin_chaos_v2", "exp_shop_layout", "rollout_winter_event"} {
		for p := range 12 {
			pid := fmt.Sprintf("p_%08x", uint32(p*2654435761+i))
			vs := splits[i%len(splits)]
			alloc := allocs[i%len(allocs)]
			a, b := Hash(salt, pid)
			f.Vectors = append(f.Vectors, vector{Salt: salt, PlayerID: pid, AllocationPct: alloc, Variants: vs, AllocBucket: a, VariantBucket: b, Expected: Assign(salt, pid, alloc, vs)})
			i++
		}
	}
	return f
}

func TestSharedVectors(t *testing.T) {
	want := generate()
	if *update {
		b, _ := json.MarshalIndent(want, "", "  ")
		if err := os.WriteFile(vectorsPath, append(b, '\n'), 0o644); err != nil {
			t.Fatal(err)
		}
	}
	b, err := os.ReadFile(vectorsPath)
	if err != nil {
		t.Fatalf("read vectors (run go test -update once): %v", err)
	}
	var got vectorFile
	if err := json.Unmarshal(b, &got); err != nil {
		t.Fatal(err)
	}
	if len(got.Vectors) != len(want.Vectors) {
		t.Fatalf("vector count %d, want %d", len(got.Vectors), len(want.Vectors))
	}
	for i, v := range got.Vectors {
		a, vb := Hash(v.Salt, v.PlayerID)
		if a != v.AllocBucket || vb != v.VariantBucket || Assign(v.Salt, v.PlayerID, v.AllocationPct, v.Variants) != v.Expected {
			t.Errorf("vector %d (%s/%s) doesn't match the implementation", i, v.Salt, v.PlayerID)
		}
	}
}

func TestDistribution(t *testing.T) {
	counts := map[string]int{}
	for i := range 20000 {
		counts[Assign("exp_x", fmt.Sprintf("p_%08x", i), 100, []Variant{{"control", 5000}, {"b", 5000}})]++
	}
	if counts["control"] < 9600 || counts["b"] < 9600 || counts[""] != 0 {
		t.Fatalf("50/50 split off: %v", counts)
	}
	in := 0
	for i := range 20000 {
		if Assign("exp_y", fmt.Sprintf("p_%08x", i), 10, []Variant{{"rollout", 10000}}) != "" {
			in++
		}
	}
	if in < 1800 || in > 2200 {
		t.Fatalf("10%% allocation put %d of 20,000 in", in)
	}
	// Growing allocation keeps everyone already in (rollout steps).
	for i := range 2000 {
		pid := fmt.Sprintf("p_%08x", i)
		if Assign("r", pid, 5, []Variant{{"rollout", 10000}}) != "" && Assign("r", pid, 25, []Variant{{"rollout", 10000}}) == "" {
			t.Fatal("a player in the 5% step left at 25%")
		}
	}
}

func TestAudienceAndVersions(t *testing.T) {
	now := time.Date(2027, 1, 1, 12, 0, 0, 0, time.UTC)
	a := Audience{MinVersion: "1.4.0", NewPlayersDays: 7, Platforms: []string{"windows", "android"}}
	cases := []struct {
		p    Player
		want bool
	}{
		{Player{Platform: "Windows", AppVersion: "1.4.1", CreatedAt: now.Add(-48 * time.Hour)}, true},
		{Player{Platform: "windows", AppVersion: "1.5.0-beta", CreatedAt: now.Add(-time.Hour)}, true}, // beta included (BRIEF)
		{Player{Platform: "windows", AppVersion: "1.3.9", CreatedAt: now}, false},
		{Player{Platform: "ios", AppVersion: "1.4.1", CreatedAt: now}, false},
		{Player{Platform: "android", AppVersion: "1.4.1", CreatedAt: now.Add(-8 * 24 * time.Hour)}, false},
	}
	for i, c := range cases {
		if got := a.Matches(c.p, now); got != c.want {
			t.Errorf("case %d: %v, want %v", i, got, c.want)
		}
	}
	for _, c := range []struct {
		a, b string
		want int
	}{{"1.4.0", "1.4.0", 0}, {"1.10.0", "1.9.9", 1}, {"1.5.0-beta", "1.5.0", -1}, {"1.5.0-beta", "1.4.0", 1}, {"2", "1.99.99", 1}, {"v1.4", "1.4.0", 0}} {
		if got := CompareVersions(c.a, c.b); got != c.want {
			t.Errorf("CompareVersions(%s, %s) = %d, want %d", c.a, c.b, got, c.want)
		}
	}
}
