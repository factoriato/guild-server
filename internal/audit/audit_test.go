package audit

import (
	"strings"
	"testing"
)

func TestRedact(t *testing.T) {
	out := string(redactJSON(map[string]any{
		"name":          "Game server tools",
		"secret":        "sk_live_abc",
		"password_hash": "x",
		"nested":        map[string]any{"access_token": "t", "ok": 1},
	}))
	for _, leaked := range []string{"sk_live_abc", `"t"`, `"x"`} {
		if strings.Contains(out, leaked) {
			t.Fatalf("secret leaked into audit: %s", out)
		}
	}
	if !strings.Contains(out, "Game server tools") {
		t.Fatalf("non-secret fields must stay: %s", out)
	}
	if redactJSON(nil) != nil {
		t.Fatal("nil stays nil")
	}
}
