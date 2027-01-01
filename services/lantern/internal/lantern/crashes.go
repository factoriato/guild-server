package lantern

import (
	"bytes"
	"compress/gzip"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"hash/fnv"
	"io"
	"net/http"
	"regexp"
	"strings"
	"time"

	"github.com/factoriato/guild-server/internal/httpx"
	"github.com/factoriato/guild-server/internal/objstore"
	"github.com/factoriato/guild-server/internal/quotas"
	"github.com/factoriato/guild-server/internal/scope"
	"github.com/google/uuid"
	"github.com/minio/minio-go/v7"
)

// Frame is one stack frame.
type Frame struct {
	Function string `json:"function,omitempty"`
	File     string `json:"file,omitempty"`
	Line     int    `json:"line,omitempty"`
	Module   string `json:"module,omitempty"`
}

// CrashReport is the ingestion form.
type CrashReport struct {
	ReportID      string           `json:"report_id"`
	TS            time.Time        `json:"ts"`
	Kind          string           `json:"kind,omitempty"`
	ExceptionType string           `json:"exception_type"`
	Message       string           `json:"message,omitempty"`
	Frames        []Frame          `json:"frames,omitempty"`
	SessionID     string           `json:"session_id,omitempty"`
	AppVersion    string           `json:"app_version,omitempty"`
	Build         string           `json:"build,omitempty"`
	Platform      string           `json:"platform,omitempty"`
	Device        map[string]any   `json:"device,omitempty"`
	Breadcrumbs   []map[string]any `json:"breadcrumbs,omitempty"`
}

var (
	hexAddr = regexp.MustCompile(`0x[0-9a-fA-F]+`)
	angle   = regexp.MustCompile(`<[^>]*>`)
	digits  = regexp.MustCompile(`[0-9]+`)
)

// normalizeFrame strips what changes between builds and runs: addresses,
// line numbers, compiler-generated names (TECH_SPEC §6.4).
func normalizeFrame(f Frame) string {
	// Compiler-generated names (<>c__DisplayClass12_0, <Run>b__3, lambda
	// and closure numbers) change between builds: drop angle-bracket parts
	// and every digit run, consistently for all frames.
	fn := hexAddr.ReplaceAllString(f.Function, "")
	fn = angle.ReplaceAllString(fn, "")
	fn = digits.ReplaceAllString(fn, "")
	mod := hexAddr.ReplaceAllString(f.Module, "")
	if fn == "" {
		// Native frames without symbols: fall back to the file name.
		fn = digits.ReplaceAllString(hexAddr.ReplaceAllString(f.File, ""), "")
	}
	return strings.TrimSpace(mod + "!" + fn)
}

// Signature groups identical crashes: exception type + top 5 normalized frames.
func Signature(exceptionType string, frames []Frame) string {
	parts := []string{strings.TrimSpace(exceptionType)}
	for i, f := range frames {
		if i == 5 {
			break
		}
		parts = append(parts, normalizeFrame(f))
	}
	sum := sha256.Sum256([]byte(strings.Join(parts, "\n")))
	return hex.EncodeToString(sum[:16])
}

func topFrame(frames []Frame) string {
	if len(frames) == 0 {
		return ""
	}
	f := frames[0]
	s := f.Function
	if f.File != "" {
		s += fmt.Sprintf(" (%s:%d)", f.File, f.Line)
	}
	return truncate(s, 256)
}

func truncate(s string, n int) string {
	if len(s) > n {
		return s[:n]
	}
	return s
}

// CrashResult is what the client learns.
type CrashResult struct {
	Signature     string
	PayloadStored bool
	Duplicate     bool
}

// IngestCrash stores crash metadata in ClickHouse, the payload in object
// storage (sampled after CrashStoreDaily a day per group), and a crash core
// event for release health.
func (l *Lantern) IngestCrash(ctx context.Context, s scope.Scope, playerID string, raw []byte, rep CrashReport) (CrashResult, error) {
	if len(raw) > MaxCrashBytes {
		return CrashResult{}, httpx.Errf(http.StatusRequestEntityTooLarge, "report_too_large", "Crash reports are limited to 1 MB (this is %d bytes).", len(raw))
	}
	id, err := uuid.Parse(rep.ReportID)
	if err != nil {
		return CrashResult{}, httpx.Errf(http.StatusBadRequest, "invalid_report_id", "report_id must be a UUID.")
	}
	if strings.TrimSpace(rep.ExceptionType) == "" {
		return CrashResult{}, httpx.Errf(http.StatusBadRequest, "missing_exception_type", "exception_type is required.")
	}
	if len(rep.Breadcrumbs) > 50 {
		return CrashResult{}, httpx.Errf(http.StatusRequestEntityTooLarge, "too_many_breadcrumbs", "Send up to 50 breadcrumbs.")
	}
	sig := Signature(rep.ExceptionType, rep.Frames)
	if l.dedupe.seen(s.Key("crash", id.String())) {
		return CrashResult{Signature: sig, Duplicate: true}, nil
	}
	tier, _, err := l.tierFor(ctx, s)
	if err != nil {
		return CrashResult{}, err
	}
	now := l.now().UTC()
	ts := rep.TS.UTC()
	if ts.IsZero() || ts.After(now.Add(24*time.Hour)) || ts.Before(now.AddDate(0, 0, -7)) {
		ts = now
	}
	day := ts.Truncate(24 * time.Hour)
	n, err := l.crashCount(ctx, s, day, sig)
	if err != nil {
		return CrashResult{}, err
	}
	h := fnv.New32a()
	h.Write(id[:])
	store := n < CrashStoreDaily || h.Sum32()%CrashSampleEvery == 0
	key := ""
	if store {
		key = objstore.Key(s.OrgID, s.GameID, s.EnvID, sig, day.Format(time.DateOnly), id.String()+".json.gz")
		var buf bytes.Buffer
		zw := gzip.NewWriter(&buf)
		_, _ = zw.Write(raw)
		_ = zw.Close()
		if _, err := l.store.Client.PutObject(ctx, BucketCrashes, key, &buf, int64(buf.Len()), minio.PutObjectOptions{ContentType: "application/json", ContentEncoding: "gzip"}); err != nil {
			return CrashResult{}, fmt.Errorf("store crash payload: %w", err)
		}
	}
	b, err := l.ch.PrepareBatch(ctx, "INSERT INTO "+l.table("crashes"))
	if err != nil {
		return CrashResult{}, err
	}
	if err := b.Append(s.OrgID, s.GameID, s.EnvID, day, ts, id, sig, truncate(rep.ExceptionType, 256), truncate(rep.Message, 1024), topFrame(rep.Frames),
		truncate(rep.Build, 64), truncate(rep.AppVersion, 64), truncate(rep.Platform, 64), playerID, truncate(rep.SessionID, 64), key, store, uint16(tier.Crashes)); err != nil {
		return CrashResult{}, err
	}
	if err := b.Send(); err != nil {
		return CrashResult{}, err
	}
	kind := "crash"
	if rep.Kind == "error" {
		kind = "error"
	}
	// The core event feeds release health (crash-free sessions per build).
	if _, err := l.Ingest(ctx, s, playerID, "", []Event{{EventID: uuid.NewSHA1(id, []byte("crash-event")).String(), Name: kind, TS: ts,
		SessionID: rep.SessionID, AppVersion: rep.AppVersion, Build: rep.Build, Platform: rep.Platform,
		Properties: map[string]any{"signature": sig}}}); err != nil {
		return CrashResult{}, err
	}
	l.meter.Add(s, quotas.CrashReports, 1)
	return CrashResult{Signature: sig, PayloadStored: store}, nil
}

// crashCount returns how many reports this group had today before this one,
// counting in memory after one ClickHouse read per group and day.
func (l *Lantern) crashCount(ctx context.Context, s scope.Scope, day time.Time, sig string) (int, error) {
	k := s.Key(day.Format(time.DateOnly), sig)
	l.crashMu.Lock()
	n, ok := l.crashCounts[k]
	if ok {
		l.crashCounts[k] = n + 1
		l.crashMu.Unlock()
		return n, nil
	}
	l.crashMu.Unlock()
	var c uint64
	if err := l.ch.QueryRow(ctx, "SELECT count() FROM "+l.table("crashes")+" WHERE org_id = ? AND game_id = ? AND env_id = ? AND day = ? AND signature = ?",
		s.OrgID, s.GameID, s.EnvID, day, sig).Scan(&c); err != nil {
		return 0, err
	}
	l.crashMu.Lock()
	defer l.crashMu.Unlock()
	if len(l.crashCounts) > 100_000 {
		l.crashCounts = map[string]int{}
	}
	n = max(int(c), l.crashCounts[k])
	l.crashCounts[k] = n + 1
	return n, nil
}

// CrashPayload reads a stored payload.
func (l *Lantern) CrashPayload(ctx context.Context, key string) (map[string]any, error) {
	obj, err := l.store.Client.GetObject(ctx, BucketCrashes, key, minio.GetObjectOptions{})
	if err != nil {
		return nil, err
	}
	defer obj.Close()
	zr, err := gzip.NewReader(obj)
	if err != nil {
		return nil, err
	}
	b, err := io.ReadAll(io.LimitReader(zr, MaxCrashBytes+1))
	if err != nil {
		return nil, err
	}
	out := map[string]any{}
	return out, json.Unmarshal(b, &out)
}
