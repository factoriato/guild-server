package lantern

import (
	"strings"
	"testing"
	"time"

	"github.com/google/uuid"
)

func TestSignatureIgnoresLinesAddressesAndGeneratedNames(t *testing.T) {
	a := Signature("NullReferenceException", []Frame{
		{Function: "CabinChaos.SpawnWave+<>c__DisplayClass12_0.<Run>b__3", File: "CabinChaos.cs", Line: 120, Module: "Assembly-CSharp"},
		{Function: "EnemySpawner.Update", Line: 88, Module: "Assembly-CSharp"},
	})
	b := Signature("NullReferenceException", []Frame{
		{Function: "CabinChaos.SpawnWave+<>c__DisplayClass14_0.<Run>b__7", File: "CabinChaos.cs", Line: 131, Module: "Assembly-CSharp"},
		{Function: "EnemySpawner.Update", Line: 97, Module: "Assembly-CSharp"},
	})
	if a != b {
		t.Fatal("line numbers and compiler-generated names must not change the signature")
	}
	if c := Signature("InvalidOperationException", []Frame{{Function: "EnemySpawner.Update", Module: "Assembly-CSharp"}}); c == a {
		t.Fatal("different exceptions must differ")
	}
	native := Signature("SIGSEGV", []Frame{{Function: "", File: "libunity.so+0x1a2b3c", Module: "libunity.so"}})
	native2 := Signature("SIGSEGV", []Frame{{Function: "", File: "libunity.so+0x9f8e7d", Module: "libunity.so"}})
	if native != native2 {
		t.Fatal("addresses must not change native signatures")
	}
	// Only the top 5 frames count.
	frames := make([]Frame, 8)
	for i := range frames {
		frames[i] = Frame{Function: "F" + strings.Repeat("x", i)}
	}
	deeper := append(append([]Frame{}, frames[:5]...), Frame{Function: "Other"})
	if Signature("E", frames) != Signature("E", deeper) {
		t.Fatal("frames below the top 5 must not count")
	}
}

func TestSamplingRate(t *testing.T) {
	cases := []struct {
		used, limit int64
		want        float64
	}{{5, -1, 1}, {99, 100, 1}, {100, 100, 0.5}, {109, 100, 0.5}, {110, 100, 0.1}, {10_000, 100, 0.1}}
	for _, c := range cases {
		if got := samplingRate(c.used, c.limit); got != c.want {
			t.Errorf("samplingRate(%d, %d) = %v, want %v", c.used, c.limit, got, c.want)
		}
	}
	kept := 0
	for range 10000 {
		if keep(uuid.New(), 0.1) {
			kept++
		}
	}
	if kept < 800 || kept > 1200 {
		t.Fatalf("10%% sampling kept %d of 10,000", kept)
	}
	id := uuid.New()
	first := keep(id, 0.5)
	for range 10 {
		if keep(id, 0.5) != first {
			t.Fatal("sampling must be deterministic per event ID")
		}
	}
}

func TestValidateLimits(t *testing.T) {
	base := Event{EventID: uuid.NewString(), Name: "level_complete", TS: time.Now()}
	if _, code := validate(base); code != "" {
		t.Fatalf("valid event rejected: %s", code)
	}
	props := map[string]any{}
	for i := range MaxProperties {
		props[strings.Repeat("p", 1)+string(rune('a'+i%26))+strings.Repeat("x", i/26)] = 1
	}
	base.Properties = props
	if _, code := validate(base); code != "" {
		t.Fatalf("50 properties must pass: %s", code)
	}
	base.Properties["one_more"] = 1
	if _, code := validate(base); code != "too_many_properties" {
		t.Fatalf("51 properties: %s", code)
	}
	base.Properties = map[string]any{"v": strings.Repeat("a", MaxPropertyBytes)}
	if _, code := validate(base); code != "" {
		t.Fatalf("a 1 KB property must pass: %s", code)
	}
	base.Properties = map[string]any{"v": strings.Repeat("a", MaxPropertyBytes+1)}
	if _, code := validate(base); code != "property_too_large" {
		t.Fatalf("oversized property: %s", code)
	}
}
