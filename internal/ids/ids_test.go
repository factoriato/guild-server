package ids

import (
	"regexp"
	"testing"
)

func TestFormats(t *testing.T) {
	cases := []struct {
		got string
		re  string
	}{
		{New("org"), `^org_[0-9a-hjkmnp-tv-z]{16}$`},
		{Player(), `^p_[0-9a-f]{8}$`},
		{ProjectID("Skyward Crew"), `^sc-[0-9a-f]{6}$`},
		{ProjectID("  !!  "), `^gm-[0-9a-f]{6}$`},
		{Token(32), `^[0-9A-Za-z]{32}$`},
	}
	for _, c := range cases {
		if !regexp.MustCompile(c.re).MatchString(c.got) {
			t.Errorf("%q doesn't match %s", c.got, c.re)
		}
	}
}

func TestUnique(t *testing.T) {
	seen := map[string]bool{}
	for range 10000 {
		id := New("x")
		if seen[id] {
			t.Fatal("duplicate id")
		}
		seen[id] = true
	}
}
