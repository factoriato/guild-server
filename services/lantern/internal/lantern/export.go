package lantern

import (
	"bytes"
	"compress/gzip"
	"context"
	"encoding/json"
	"fmt"
	"path"
	"time"

	"github.com/factoriato/guild-server/internal/db"
	"github.com/factoriato/guild-server/internal/db/dbq"
	"github.com/factoriato/guild-server/internal/objstore"
	"github.com/factoriato/guild-server/internal/scope"
	"github.com/google/uuid"
	"github.com/minio/minio-go/v7"
)

// ExportDelay is how long after a UTC day ends before it's exported, so
// late events are included (TECH_SPEC §6.6).
const ExportDelay = 2 * time.Hour

type exportLine struct {
	EventID      string            `json:"event_id"`
	Name         string            `json:"name"`
	TS           time.Time         `json:"ts"`
	PlayerID     string            `json:"player_id"`
	SessionID    string            `json:"session_id"`
	AppVersion   string            `json:"app_version"`
	Build        string            `json:"build"`
	Platform     string            `json:"platform"`
	Country      string            `json:"country,omitempty"`
	ExperimentID string            `json:"experiment_id,omitempty"`
	Variant      string            `json:"variant,omitempty"`
	SampleWeight float32           `json:"sample_weight"`
	Properties   map[string]string `json:"properties"`
}

// ExportKey is where one day of one environment goes in the customer bucket.
func ExportKey(prefix, game, env string, day time.Time) string {
	return path.Join(prefix, game, env, "events", "dt="+day.Format(time.DateOnly), "part-0000.ndjson.gz")
}

func (l *Lantern) destinationClient(d dbq.LanternExportDestination) (*objstore.Store, error) {
	secret, err := l.box.Open(d.SecretKeyEnc, []byte(d.EnvID))
	if err != nil {
		return nil, fmt.Errorf("decrypt export secret (wrong GUILD_MASTER_KEY?): %w", err)
	}
	return objstore.Open(objstore.Config{Endpoint: d.Endpoint, Region: d.Region, AccessKey: d.AccessKey, SecretKey: string(secret)})
}

// ExportDay writes one day of raw events to the destination as gzip NDJSON
// and records the run.
func (l *Lantern) ExportDay(ctx context.Context, d dbq.LanternExportDestination, day time.Time, manual bool) (dbq.LanternExportRun, error) {
	s := scopeOf(d.OrgID, d.GameID, d.EnvID)
	run, err := l.q.StartExportRun(ctx, dbq.StartExportRunParams{OrgID: s.OrgID, GameID: s.GameID, EnvID: s.EnvID, Day: day, Manual: manual})
	if err != nil {
		return run, err
	}
	n, size, key, err := l.writeDay(ctx, d, s, day)
	fin := dbq.FinishExportRunParams{ID: run.ID, Status: "done", Events: n, Bytes: size, ObjectKey: key}
	if err != nil {
		fin.Status, fin.Error = "failed", err.Error()
	}
	if ferr := l.q.FinishExportRun(ctx, fin); ferr != nil {
		return run, ferr
	}
	run.Status, run.Events, run.Bytes, run.ObjectKey, run.Error = fin.Status, n, size, key, fin.Error
	return run, err
}

func (l *Lantern) writeDay(ctx context.Context, d dbq.LanternExportDestination, s scope.Scope, day time.Time) (int64, int64, string, error) {
	dst, err := l.destinationClient(d)
	if err != nil {
		return 0, 0, "", err
	}
	rows, err := l.ch.Query(ctx, `SELECT event_id, name, ts, player_id, session_id, app_version, build, platform, country, experiment_id, variant, sample_weight, properties
		FROM `+l.table("events")+` FINAL WHERE org_id = ? AND game_id = ? AND env_id = ? AND day = ? ORDER BY ts`, s.OrgID, s.GameID, s.EnvID, day)
	if err != nil {
		return 0, 0, "", err
	}
	defer rows.Close()
	var buf bytes.Buffer
	zw := gzip.NewWriter(&buf)
	enc := json.NewEncoder(zw)
	var n int64
	for rows.Next() {
		var e exportLine
		var id uuid.UUID
		if err := rows.Scan(&id, &e.Name, &e.TS, &e.PlayerID, &e.SessionID, &e.AppVersion, &e.Build, &e.Platform, &e.Country, &e.ExperimentID, &e.Variant, &e.SampleWeight, &e.Properties); err != nil {
			return 0, 0, "", err
		}
		e.EventID = id.String()
		if err := enc.Encode(e); err != nil {
			return 0, 0, "", err
		}
		n++
	}
	if err := rows.Err(); err != nil {
		return 0, 0, "", err
	}
	if err := zw.Close(); err != nil {
		return 0, 0, "", err
	}
	key := ExportKey(d.Prefix, s.GameID, s.EnvID, day)
	size := int64(buf.Len())
	if _, err := dst.Client.PutObject(ctx, d.Bucket, key, &buf, size, minio.PutObjectOptions{ContentType: "application/x-ndjson", ContentEncoding: "gzip"}); err != nil {
		return 0, 0, "", fmt.Errorf("upload to %s/%s: %w", d.Bucket, key, err)
	}
	return n, size, key, nil
}

// ExportDue exports every closed day not yet exported, for every enabled
// destination (at most 7 days per destination per run).
func (l *Lantern) ExportDue(ctx context.Context) error {
	dests, err := l.q.ListEnabledExportDestinations(ctx)
	if err != nil {
		return err
	}
	now := l.now().UTC()
	lastClosed := now.Add(-ExportDelay).Truncate(24*time.Hour).AddDate(0, 0, -1)
	for _, d := range dests {
		s := scopeOf(d.OrgID, d.GameID, d.EnvID)
		tier, _, err := l.tierFor(ctx, s)
		if err != nil {
			return err
		}
		last, err := l.q.LastExportedDay(ctx, dbq.LastExportedDayParams{OrgID: s.OrgID, GameID: s.GameID, EnvID: s.EnvID})
		if err != nil && !db.IsNoRows(err) {
			return err
		}
		start := last.AddDate(0, 0, 1)
		if earliest := now.Truncate(24*time.Hour).AddDate(0, 0, -tier.Raw); start.Before(earliest) {
			start = earliest
		}
		for day, i := start, 0; !day.After(lastClosed) && i < 7; day, i = day.AddDate(0, 0, 1), i+1 {
			if _, err := l.ExportDay(ctx, d, day, false); err != nil {
				l.log.Warn("export failed", "env", d.EnvID, "day", day.Format(time.DateOnly), "error", err.Error())
				break // retry this day next run
			}
		}
	}
	return nil
}
