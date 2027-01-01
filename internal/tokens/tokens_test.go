package tokens

import (
	"context"
	"crypto/ed25519"
	"crypto/rand"
	"strings"
	"testing"
	"time"
)

func TestSignVerify(t *testing.T) {
	pub, priv, _ := ed25519.GenerateKey(rand.Reader)
	keys := func(_ context.Context, kid string) (ed25519.PublicKey, error) {
		if kid != "k1" {
			return nil, ErrInvalid
		}
		return pub, nil
	}
	now := time.Unix(1_800_000_000, 0)
	c := Claims{Sub: "p_8f3a21c4", Org: "org_a", Game: "gam_a", Env: "env_a", Aud: AudPlayer, Iat: now.Unix(), Exp: now.Add(15 * time.Minute).Unix()}
	tok, err := Sign("k1", priv, c)
	if err != nil {
		t.Fatal(err)
	}
	got, err := Verify(context.Background(), tok, AudPlayer, keys, now)
	if err != nil || got.Sub != c.Sub || got.Env != "env_a" {
		t.Fatalf("verify: %v %+v", err, got)
	}
	if _, err := Verify(context.Background(), tok, AudRelay, keys, now); err != ErrInvalid {
		t.Fatal("wrong audience must fail")
	}
	if _, err := Verify(context.Background(), tok, AudPlayer, keys, now.Add(16*time.Minute)); err != ErrExpired {
		t.Fatal("expired token must fail")
	}
	// Tampered payload.
	parts := strings.Split(tok, ".")
	forged, _ := Sign("k1", priv, Claims{Sub: "p_00000000", Org: "org_b", Game: "g", Env: "e", Aud: AudPlayer, Exp: c.Exp})
	if _, err := Verify(context.Background(), parts[0]+"."+strings.Split(forged, ".")[1]+"."+parts[2], AudPlayer, keys, now); err != ErrInvalid {
		t.Fatal("tampered token must fail")
	}
	// Signed by another key with the same kid.
	_, other, _ := ed25519.GenerateKey(rand.Reader)
	bad, _ := Sign("k1", other, c)
	if _, err := Verify(context.Background(), bad, AudPlayer, keys, now); err != ErrInvalid {
		t.Fatal("foreign signature must fail")
	}
}

func TestJWKRoundTrip(t *testing.T) {
	pub, _, _ := ed25519.GenerateKey(rand.Reader)
	j := JWK{Kty: "OKP", Crv: "Ed25519", Kid: "k", X: b64.EncodeToString(pub)}
	got, err := DecodeJWK(j)
	if err != nil || !got.Equal(pub) {
		t.Fatal("jwk round trip failed")
	}
}
