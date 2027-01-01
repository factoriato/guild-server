// Package tokens issues and verifies EdDSA (Ed25519) JWTs for player access
// and relay allocations (TECH_SPEC §5.1, §5.5, §11).
//
// Squire holds the private keys (encrypted at rest with GUILD_MASTER_KEY).
// Lantern and Crossroads verify with the public keys in Postgres; the relay
// verifies with Squire's JWKS endpoint.
package tokens

import (
	"context"
	"crypto/aes"
	"crypto/cipher"
	"crypto/ed25519"
	"crypto/rand"
	"crypto/sha256"
	"encoding/base64"
	"encoding/json"
	"errors"
	"fmt"
	"strings"
	"sync"
	"time"

	"github.com/factoriato/guild-server/internal/db/dbq"
	"github.com/factoriato/guild-server/internal/ids"
)

// Audiences.
const (
	AudPlayer = "squire"
	AudRelay  = "relay"
)

// Claims carried by Guild tokens. Scope claims are always present.
type Claims struct {
	Sub  string `json:"sub"` // player ID
	Org  string `json:"org"`
	Game string `json:"game"`
	Env  string `json:"env"`
	Aud  string `json:"aud"`
	Iat  int64  `json:"iat"`
	Exp  int64  `json:"exp"`
	Jti  string `json:"jti"`
	// Relay allocation only.
	Lobby string `json:"lobby,omitempty"`
	Slot  *int   `json:"slot,omitempty"`
}

var (
	ErrInvalid = errors.New("invalid token")
	ErrExpired = errors.New("token expired")
)

type header struct {
	Alg string `json:"alg"`
	Typ string `json:"typ"`
	Kid string `json:"kid"`
}

var b64 = base64.RawURLEncoding

// Sign returns a compact JWT.
func Sign(kid string, priv ed25519.PrivateKey, c Claims) (string, error) {
	h, _ := json.Marshal(header{Alg: "EdDSA", Typ: "JWT", Kid: kid})
	p, err := json.Marshal(c)
	if err != nil {
		return "", err
	}
	signing := b64.EncodeToString(h) + "." + b64.EncodeToString(p)
	sig := ed25519.Sign(priv, []byte(signing))
	return signing + "." + b64.EncodeToString(sig), nil
}

// KeyFunc returns the public key for a kid.
type KeyFunc func(ctx context.Context, kid string) (ed25519.PublicKey, error)

// Verify checks the signature, audience and expiry.
func Verify(ctx context.Context, token, aud string, keys KeyFunc, now time.Time) (Claims, error) {
	parts := strings.Split(token, ".")
	if len(parts) != 3 {
		return Claims{}, ErrInvalid
	}
	hb, err := b64.DecodeString(parts[0])
	if err != nil {
		return Claims{}, ErrInvalid
	}
	var h header
	if json.Unmarshal(hb, &h) != nil || h.Alg != "EdDSA" || h.Kid == "" {
		return Claims{}, ErrInvalid
	}
	pub, err := keys(ctx, h.Kid)
	if err != nil {
		return Claims{}, ErrInvalid
	}
	sig, err := b64.DecodeString(parts[2])
	if err != nil || !ed25519.Verify(pub, []byte(parts[0]+"."+parts[1]), sig) {
		return Claims{}, ErrInvalid
	}
	pb, err := b64.DecodeString(parts[1])
	if err != nil {
		return Claims{}, ErrInvalid
	}
	var c Claims
	if json.Unmarshal(pb, &c) != nil || c.Aud != aud || c.Sub == "" || c.Org == "" || c.Game == "" || c.Env == "" {
		return Claims{}, ErrInvalid
	}
	if now.Unix() >= c.Exp {
		return Claims{}, ErrExpired
	}
	return c, nil
}

// --- key storage ---

// Store keeps signing keys in core.signing_keys.
type Store struct {
	q      *dbq.Queries
	aead   cipher.AEAD // nil for verify-only stores
	mu     sync.Mutex
	kid    string
	priv   ed25519.PrivateKey
	pubs   map[string]ed25519.PublicKey
	loaded time.Time
}

// NewSigner returns a store that can sign; masterKey is GUILD_MASTER_KEY.
func NewSigner(q *dbq.Queries, masterKey string) (*Store, error) {
	if len(masterKey) < 16 {
		return nil, errors.New("GUILD_MASTER_KEY must be at least 16 characters")
	}
	k := sha256.Sum256([]byte("guild.signing-keys." + masterKey))
	block, err := aes.NewCipher(k[:])
	if err != nil {
		return nil, err
	}
	aead, err := cipher.NewGCM(block)
	if err != nil {
		return nil, err
	}
	return &Store{q: q, aead: aead, pubs: map[string]ed25519.PublicKey{}}, nil
}

// NewVerifier returns a store that only reads public keys.
func NewVerifier(q *dbq.Queries) *Store {
	return &Store{q: q, pubs: map[string]ed25519.PublicKey{}}
}

// Init loads the active signing key, creating one if none exists.
func (s *Store) Init(ctx context.Context) error {
	if s.aead == nil {
		return errors.New("verify-only store")
	}
	row, err := s.q.ActiveSigningKey(ctx)
	if err != nil {
		pub, priv, gerr := ed25519.GenerateKey(rand.Reader)
		if gerr != nil {
			return gerr
		}
		kid := ids.Random(12)
		nonce := make([]byte, s.aead.NonceSize())
		if _, err := rand.Read(nonce); err != nil {
			return err
		}
		enc := s.aead.Seal(nonce, nonce, priv.Seed(), []byte(kid))
		if err := s.q.InsertSigningKey(ctx, dbq.InsertSigningKeyParams{Kid: kid, PublicKey: pub, PrivateKeyEnc: enc}); err != nil {
			return err
		}
		row, err = s.q.ActiveSigningKey(ctx)
		if err != nil {
			return err
		}
	}
	ns := s.aead.NonceSize()
	if len(row.PrivateKeyEnc) < ns {
		return errors.New("corrupt signing key")
	}
	seed, err := s.aead.Open(nil, row.PrivateKeyEnc[:ns], row.PrivateKeyEnc[ns:], []byte(row.Kid))
	if err != nil {
		return fmt.Errorf("decrypt signing key (wrong GUILD_MASTER_KEY?): %w", err)
	}
	s.mu.Lock()
	s.kid, s.priv = row.Kid, ed25519.NewKeyFromSeed(seed)
	s.pubs[row.Kid] = row.PublicKey
	s.mu.Unlock()
	return nil
}

// Sign signs claims with the active key.
func (s *Store) Sign(c Claims) (string, error) {
	s.mu.Lock()
	kid, priv := s.kid, s.priv
	s.mu.Unlock()
	if priv == nil {
		return "", errors.New("signing key not loaded")
	}
	if c.Jti == "" {
		c.Jti = ids.Random(16)
	}
	return Sign(kid, priv, c)
}

// PublicKey implements KeyFunc, reloading public keys at most once a minute
// when a kid is unknown.
func (s *Store) PublicKey(ctx context.Context, kid string) (ed25519.PublicKey, error) {
	s.mu.Lock()
	pub, ok := s.pubs[kid]
	stale := time.Since(s.loaded) > time.Minute
	s.mu.Unlock()
	if ok {
		return pub, nil
	}
	if !stale {
		return nil, ErrInvalid
	}
	rows, err := s.q.ListSigningKeys(ctx)
	if err != nil {
		return nil, err
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	s.loaded = time.Now()
	for _, r := range rows {
		s.pubs[r.Kid] = r.PublicKey
	}
	if pub, ok := s.pubs[kid]; ok {
		return pub, nil
	}
	return nil, ErrInvalid
}

// JWKS returns the public keys as a JSON Web Key Set.
func (s *Store) JWKS(ctx context.Context) ([]JWK, error) {
	rows, err := s.q.ListSigningKeys(ctx)
	if err != nil {
		return nil, err
	}
	out := make([]JWK, 0, len(rows))
	for _, r := range rows {
		out = append(out, JWK{Kty: "OKP", Crv: "Ed25519", Kid: r.Kid, X: b64.EncodeToString(r.PublicKey), Use: "sig", Alg: "EdDSA"})
	}
	return out, nil
}

// JWK is one public key.
type JWK struct {
	Kty string `json:"kty"`
	Crv string `json:"crv"`
	Kid string `json:"kid"`
	X   string `json:"x"`
	Use string `json:"use"`
	Alg string `json:"alg"`
}

// DecodeJWK returns the Ed25519 public key of j.
func DecodeJWK(j JWK) (ed25519.PublicKey, error) {
	if j.Kty != "OKP" || j.Crv != "Ed25519" {
		return nil, ErrInvalid
	}
	b, err := b64.DecodeString(j.X)
	if err != nil || len(b) != ed25519.PublicKeySize {
		return nil, ErrInvalid
	}
	return ed25519.PublicKey(b), nil
}
