package objstore

import "testing"

func TestKeyIsScoped(t *testing.T) {
	got := Key("org_1", "gam_2", "env_3", "crashes", "abc.json.gz")
	if got != "org_1/gam_2/env_3/crashes/abc.json.gz" {
		t.Fatalf("got %q", got)
	}
}

func TestOpenRejectsBadEndpoint(t *testing.T) {
	if _, err := Open(Config{Endpoint: "objects:8333"}); err == nil {
		t.Fatal("an endpoint without a scheme must be rejected")
	}
}
