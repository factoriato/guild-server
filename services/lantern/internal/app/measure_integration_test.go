//go:build integration

package app

import (
	"context"
	"fmt"
	"os"
	"testing"
	"time"

	"github.com/factoriato/guild-server/services/lantern/internal/lantern"
	"github.com/google/uuid"
)

// TestMeasureCost records ingest throughput and stored bytes per event for
// TECH_SPEC §13. Run with GUILD_MEASURE=1 (skipped otherwise).
func TestMeasureCost(t *testing.T) {
	if os.Getenv("GUILD_MEASURE") != "1" {
		t.Skip("set GUILD_MEASURE=1 to measure")
	}
	e := newLantern(t)
	ctx := context.Background()
	_, pid := e.tn.Player(e.srv.URL, e.tn.Prod)
	s := scopeOf(e.tn, e.tn.Prod)
	names := []string{"session_start", "level_start", "level_complete", "shop_open", "item_equip", "tutorial_step", "session_end"}
	const batches, per = 400, 500
	start := time.Now()
	for b := range batches {
		evs := make([]lantern.Event, per)
		for i := range evs {
			evs[i] = lantern.Event{EventID: uuid.NewString(), Name: names[i%len(names)], TS: time.Now(), SessionID: fmt.Sprintf("s%d", b),
				AppVersion: "1.4.1", Build: "311", Platform: "windows",
				Properties: map[string]any{"level": i % 40, "difficulty": "normal", "coins": i * 3, "seconds": 42.5}}
		}
		if _, err := e.app.L.Ingest(ctx, s, pid, "", evs); err != nil {
			t.Fatal(err)
		}
	}
	elapsed := time.Since(start)
	total := batches * per
	if err := e.ch.Exec(ctx, "OPTIMIZE TABLE "+e.db+".events FINAL"); err != nil {
		t.Fatal(err)
	}
	var rows, compressed, uncompressed uint64
	if err := e.ch.QueryRow(ctx, "SELECT sum(rows), sum(data_compressed_bytes), sum(data_uncompressed_bytes) FROM system.parts WHERE database = ? AND table = 'events' AND active", e.db).
		Scan(&rows, &compressed, &uncompressed); err != nil {
		t.Fatal(err)
	}
	start = time.Now()
	if err := e.app.L.Rollup(ctx, time.Now()); err != nil {
		t.Fatal(err)
	}
	t.Logf("ingested %d events in %s: %.0f events/s (one client, batches of %d, in-process)", total, elapsed.Round(time.Millisecond), float64(total)/elapsed.Seconds(), per)
	t.Logf("stored %d rows: %.1f bytes/event compressed, %.1f uncompressed", rows, float64(compressed)/float64(rows), float64(uncompressed)/float64(rows))
	t.Logf("daily rollup for %d events: %s", total, time.Since(start).Round(time.Millisecond))
}
