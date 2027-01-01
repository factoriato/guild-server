package remoteconfig

import (
	"encoding/json"
	"strings"
	"testing"
)

func e(t, v string) Entry { return Entry{Type: t, Value: json.RawMessage(v)} }

func TestValidateEntry(t *testing.T) {
	cases := []struct {
		key  string
		in   Entry
		code string
	}{
		{"enemy_spawn_rate", e("float", "1.15"), ""},
		{"cabin_chaos_level", e("int", "3"), ""},
		{"cabin_chaos_level", e("int", "3.5"), "type_mismatch"},
		{"winter_event_enabled", e("bool", "true"), ""},
		{"winter_event_enabled", e("bool", `"true"`), "type_mismatch"},
		{"motd", e("string", `"Welcome aboard"`), ""},
		{"shop", e("json", `{"week":52,"items":[1,2]}`), ""},
		{"Bad Key", e("int", "1"), "invalid_key"},
		{"x", e("integer", "1"), "invalid_type"},
		{"x", e("json", "{"), "invalid_value"},
		{"big", e("string", `"`+strings.Repeat("a", MaxValueBytes)+`"`), "value_too_large"},
	}
	for _, c := range cases {
		_, err := ValidateEntry(c.key, c.in)
		got := ""
		if err != nil {
			got = err.(*Error).Code
		}
		if got != c.code {
			t.Errorf("%s %s: got %q, want %q", c.key, c.in.Value, got, c.code)
		}
	}
	ce, _ := ValidateEntry("shop", e("json", "{ \"a\" : 1 }"))
	if string(ce.Value) != `{"a":1}` {
		t.Fatalf("values are stored compact, got %s", ce.Value)
	}
}

func TestValidateItemsLimits(t *testing.T) {
	items := Items{}
	for i := range MaxKeys + 1 {
		items["k"+strings.Repeat("x", i%100)+string(rune('a'+i%26))+"_"+itoa(i)] = e("int", "1")
	}
	if err := ValidateItems(items); err == nil || err.(*Error).Code != "too_many_keys" {
		t.Fatalf("want too_many_keys, got %v", err)
	}
	big := Items{}
	chunk := `"` + strings.Repeat("a", 60*1024) + `"`
	for i := range 20 {
		big["k"+itoa(i)] = e("string", chunk)
	}
	if err := ValidateItems(big); err == nil || err.(*Error).Code != "config_too_large" {
		t.Fatalf("want config_too_large, got %v", err)
	}
}

func itoa(i int) string { b, _ := json.Marshal(i); return string(b) }

func TestDiff(t *testing.T) {
	a := Items{"enemy_spawn_rate": e("float", "1.0"), "legacy_tutorial": e("bool", "true"), "same": e("int", "1")}
	b := Items{"enemy_spawn_rate": e("float", "1.15"), "winter_event_enabled": e("bool", "true"), "same": e("int", "1")}
	d := Diff(a, b)
	if len(d) != 3 || d[0].Key != "enemy_spawn_rate" || d[0].Change != "changed" ||
		d[1].Key != "legacy_tutorial" || d[1].Change != "removed" || d[2].Change != "added" {
		t.Fatalf("unexpected diff: %+v", d)
	}
}

func TestRebaseKeepsDraftChanges(t *testing.T) {
	base := Items{"a": e("int", "1"), "b": e("int", "1"), "c": e("int", "1")}
	// Draft changed a and removed c.
	draft := Items{"a": e("int", "2"), "b": e("int", "1")}
	changes := []Change{{Key: "a", Op: "set"}, {Key: "c", Op: "delete"}}
	// Meanwhile live changed b (untouched by the draft) and a (conflict).
	live := Items{"a": e("int", "5"), "b": e("int", "9"), "c": e("int", "1"), "d": e("int", "1")}
	out, conflicts := Rebase(base, draft, live, changes)
	if string(out["a"].Value) != "2" || string(out["b"].Value) != "9" || string(out["d"].Value) != "1" {
		t.Fatalf("rebased items wrong: %+v", out)
	}
	if _, ok := out["c"]; ok {
		t.Fatal("the draft's removal must survive the rebase")
	}
	if len(conflicts) != 1 || conflicts[0] != "a" {
		t.Fatalf("conflicts = %v, want [a]", conflicts)
	}
}
