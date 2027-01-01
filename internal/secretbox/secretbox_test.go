package secretbox

import "testing"

func TestRoundTripAndBinding(t *testing.T) {
	b, err := New("a-long-master-key-123", "export")
	if err != nil {
		t.Fatal(err)
	}
	sealed, _ := b.Seal([]byte("s3cret"), []byte("env_a"))
	if got, err := b.Open(sealed, []byte("env_a")); err != nil || string(got) != "s3cret" {
		t.Fatalf("open: %v %q", err, got)
	}
	if _, err := b.Open(sealed, []byte("env_b")); err == nil {
		t.Fatal("a secret sealed for one environment must not open for another")
	}
	other, _ := New("a-long-master-key-123", "signing")
	if _, err := other.Open(sealed, []byte("env_a")); err == nil {
		t.Fatal("purposes must use different keys")
	}
}
