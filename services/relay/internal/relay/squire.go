package relay

import (
	"bytes"
	"context"
	"crypto/ed25519"
	"encoding/json"
	"fmt"
	"log/slog"
	"net/http"
	"sync"
	"time"

	"github.com/factoriato/guild-server/internal/tokens"
)

// JWKS verifies bind tokens with Squire's public keys, cached for 5 minutes
// and refreshed (at most every 10 s) when an unknown kid appears.
type JWKS struct {
	URL    string
	client *http.Client
	mu     sync.Mutex
	keys   map[string]ed25519.PublicKey
	loaded time.Time
}

// NewJWKS returns a verifier for url (…/squire/.well-known/jwks.json).
func NewJWKS(url string) *JWKS {
	return &JWKS{URL: url, client: &http.Client{Timeout: 3 * time.Second}, keys: map[string]ed25519.PublicKey{}}
}

// PublicKey implements tokens.KeyFunc.
func (j *JWKS) PublicKey(ctx context.Context, kid string) (ed25519.PublicKey, error) {
	j.mu.Lock()
	k, ok := j.keys[kid]
	age := time.Since(j.loaded)
	j.mu.Unlock()
	if ok && age < 5*time.Minute {
		return k, nil
	}
	if !ok && age < 10*time.Second {
		return nil, tokens.ErrInvalid
	}
	if err := j.refresh(ctx); err != nil {
		if ok {
			return k, nil // keep serving with the cached key if Squire is briefly down
		}
		return nil, err
	}
	j.mu.Lock()
	defer j.mu.Unlock()
	if k, ok := j.keys[kid]; ok {
		return k, nil
	}
	return nil, tokens.ErrInvalid
}

func (j *JWKS) refresh(ctx context.Context) error {
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, j.URL, nil)
	if err != nil {
		return err
	}
	res, err := j.client.Do(req)
	if err != nil {
		return err
	}
	defer res.Body.Close()
	if res.StatusCode != http.StatusOK {
		return fmt.Errorf("jwks: %s", res.Status)
	}
	var set struct {
		Keys []tokens.JWK `json:"keys"`
	}
	if err := json.NewDecoder(res.Body).Decode(&set); err != nil {
		return err
	}
	keys := map[string]ed25519.PublicKey{}
	for _, k := range set.Keys {
		if pub, err := tokens.DecodeJWK(k); err == nil {
			keys[k.Kid] = pub
		}
	}
	j.mu.Lock()
	j.keys, j.loaded = keys, time.Now()
	j.mu.Unlock()
	return nil
}

// SquireSink posts events and stats to Squire's internal API.
type SquireSink struct {
	BaseURL string // http://squire:8080
	Token   string // GUILD_INTERNAL_TOKEN
	Region  string
	Log     *slog.Logger
	client  http.Client
}

func (k *SquireSink) post(ctx context.Context, path string, body any) {
	b, _ := json.Marshal(body)
	ctx, cancel := context.WithTimeout(context.WithoutCancel(ctx), 5*time.Second)
	defer cancel()
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, k.BaseURL+path, bytes.NewReader(b))
	if err != nil {
		return
	}
	req.Header.Set("Content-Type", "application/json")
	req.Header.Set("X-Guild-Internal", k.Token)
	res, err := k.client.Do(req)
	if err != nil {
		k.Log.Warn("squire unreachable", "path", path, "error", err.Error())
		return
	}
	res.Body.Close()
	if res.StatusCode >= 300 {
		k.Log.Warn("squire rejected relay call", "path", path, "status", res.StatusCode)
	}
}

// Event implements Sink.
func (k *SquireSink) Event(ctx context.Context, e Event) {
	k.post(ctx, "/squire/internal/relay/event", map[string]any{
		"org_id": e.Scope.Org, "game_id": e.Scope.Game, "env_id": e.Scope.Env, "lobby_id": e.Lobby, "type": e.Type, "player_id": e.PlayerID,
	})
}

// Report implements Sink.
func (k *SquireSink) Report(ctx context.Context, stats []Stat) {
	reports := make([]map[string]any, 0, len(stats))
	for _, s := range stats {
		reports = append(reports, map[string]any{
			"org_id": s.Scope.Org, "game_id": s.Scope.Game, "env_id": s.Scope.Env, "lobby_id": s.Lobby, "player_id": s.PlayerID,
			"rtt_ms": s.RTTms, "loss_pct": s.LossPct, "bytes_in": s.BytesIn, "bytes_out": s.BytesOut,
		})
	}
	k.post(ctx, "/squire/internal/relay/report", map[string]any{"region": k.Region, "reports": reports})
}
