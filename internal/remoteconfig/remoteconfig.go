// Package remoteconfig holds Remote Config rules shared by Squire (console
// and client API) and Crossroads ("Ship variant"): typed values, limits,
// diffs, publishing and draft rebasing (TECH_SPEC §5.3).
package remoteconfig

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"math"
	"regexp"
	"sort"
	"time"

	"github.com/factoriato/guild-server/internal/db"
	"github.com/factoriato/guild-server/internal/db/dbq"
	"github.com/factoriato/guild-server/internal/scope"
)

// Limits (TECH_SPEC §5.3).
const (
	MaxKeys        = 500
	MaxValueBytes  = 64 * 1024
	MaxConfigBytes = 1024 * 1024
)

// Entry is one typed value.
type Entry struct {
	Type  string          `json:"type"`
	Value json.RawMessage `json:"value"`
}

// Items is a whole config: key → entry.
type Items map[string]Entry

// Change is one edit recorded in a draft.
type Change struct {
	Key        string    `json:"key"`
	Op         string    `json:"op"` // set | delete
	Author     string    `json:"author"`
	AuthorName string    `json:"author_name"`
	At         time.Time `json:"at"`
}

var keyRe = regexp.MustCompile(`^[a-z0-9_.-]{1,128}$`)

// Error is a validation error with a stable code.
type Error struct {
	Code, Message string
}

func (e *Error) Error() string { return e.Message }

func errf(code, format string, args ...any) *Error {
	return &Error{Code: code, Message: fmt.Sprintf(format, args...)}
}

// ValidateEntry checks a key and its typed value, and returns the value in
// compact form.
func ValidateEntry(key string, e Entry) (Entry, error) {
	if !keyRe.MatchString(key) {
		return e, errf("invalid_key", "Key names use a–z, 0–9, _ . - (up to 128 characters).")
	}
	var buf bytes.Buffer
	if err := json.Compact(&buf, e.Value); err != nil || buf.Len() == 0 {
		return e, errf("invalid_value", "%s: the value isn't valid JSON.", key)
	}
	if buf.Len() > MaxValueBytes {
		return e, errf("value_too_large", "%s: values are limited to 64 KB (this one is %d bytes).", key, buf.Len())
	}
	var v any
	dec := json.NewDecoder(bytes.NewReader(buf.Bytes()))
	dec.UseNumber()
	if err := dec.Decode(&v); err != nil {
		return e, errf("invalid_value", "%s: the value isn't valid JSON.", key)
	}
	ok := false
	switch e.Type {
	case "string":
		_, ok = v.(string)
	case "bool":
		_, ok = v.(bool)
	case "int":
		if n, isNum := v.(json.Number); isNum {
			_, err := n.Int64()
			ok = err == nil
		}
	case "float":
		if n, isNum := v.(json.Number); isNum {
			f, err := n.Float64()
			ok = err == nil && !math.IsInf(f, 0) && !math.IsNaN(f)
		}
	case "json":
		ok = true
	default:
		return e, errf("invalid_type", "%s: type must be string, int, float, bool or json.", key)
	}
	if !ok {
		return e, errf("type_mismatch", "%s: the value doesn't match type %s.", key, e.Type)
	}
	return Entry{Type: e.Type, Value: json.RawMessage(buf.Bytes())}, nil
}

// ValidateItems checks every entry and the whole-config limits.
func ValidateItems(items Items) error {
	if len(items) > MaxKeys {
		return errf("too_many_keys", "A config can have up to %d keys (this one has %d).", MaxKeys, len(items))
	}
	total := 0
	for k, e := range items {
		ce, err := ValidateEntry(k, e)
		if err != nil {
			return err
		}
		items[k] = ce
		total += len(k) + len(ce.Value)
	}
	if total > MaxConfigBytes {
		return errf("config_too_large", "A config is limited to 1 MB (this one is %d bytes).", total)
	}
	return nil
}

// Decode parses stored items.
func Decode(b []byte) (Items, error) {
	items := Items{}
	if len(b) == 0 {
		return items, nil
	}
	err := json.Unmarshal(b, &items)
	return items, err
}

// Values returns key → raw value, the client view of a config.
func (items Items) Values() map[string]json.RawMessage {
	out := make(map[string]json.RawMessage, len(items))
	for k, e := range items {
		out[k] = e.Value
	}
	return out
}

// Clone copies items.
func (items Items) Clone() Items {
	out := make(Items, len(items))
	for k, v := range items {
		out[k] = v
	}
	return out
}

// DiffEntry is one difference between two configs.
type DiffEntry struct {
	Key    string
	Change string // added | removed | changed
	Before *Entry
	After  *Entry
}

// Diff lists differences from a to b, sorted by key.
func Diff(a, b Items) []DiffEntry {
	var out []DiffEntry
	for k, av := range a {
		bv, ok := b[k]
		switch {
		case !ok:
			av := av
			out = append(out, DiffEntry{Key: k, Change: "removed", Before: &av})
		case av.Type != bv.Type || !bytes.Equal(av.Value, bv.Value):
			av, bv := av, bv
			out = append(out, DiffEntry{Key: k, Change: "changed", Before: &av, After: &bv})
		}
	}
	for k, bv := range b {
		if _, ok := a[k]; !ok {
			bv := bv
			out = append(out, DiffEntry{Key: k, Change: "added", After: &bv})
		}
	}
	sort.Slice(out, func(i, j int) bool { return out[i].Key < out[j].Key })
	return out
}

// Rebase re-applies a draft's changes on top of a newer live config: keys
// the draft touched take the draft's value (or are removed); everything else
// follows live. It returns the keys changed on both sides (conflicts, where
// the draft wins).
func Rebase(base, draft, live Items, changes []Change) (Items, []string) {
	out := live.Clone()
	touched := map[string]bool{}
	for _, c := range changes {
		touched[c.Key] = true
	}
	var conflicts []string
	for k := range touched {
		bv, inBase := base[k]
		lv, inLive := live[k]
		if inBase != inLive || (inBase && (bv.Type != lv.Type || !bytes.Equal(bv.Value, lv.Value))) {
			conflicts = append(conflicts, k)
		}
		if dv, ok := draft[k]; ok {
			out[k] = dv
		} else {
			delete(out, k)
		}
	}
	sort.Strings(conflicts)
	return out, conflicts
}

// Actor is who publishes.
type Actor struct {
	ID, Name string
}

// Live returns the live version (0 and empty items when nothing is published).
func Live(ctx context.Context, q *dbq.Queries, s scope.Scope) (int32, Items, error) {
	v, err := q.LatestConfigVersion(ctx, dbq.LatestConfigVersionParams{OrgID: s.OrgID, GameID: s.GameID, EnvID: s.EnvID})
	if db.IsNoRows(err) {
		return 0, Items{}, nil
	}
	if err != nil {
		return 0, nil, err
	}
	items, err := Decode(v.Items)
	return v.Version, items, err
}

// Publish writes items as the next version. Call it inside a transaction;
// it takes the environment's config lock. If a draft exists it is rebased
// onto the new version (kept, not discarded), unless keepDraft is false.
func Publish(ctx context.Context, q *dbq.Queries, s scope.Scope, items Items, source, message string, actor Actor, keepDraft bool) (dbq.SquireConfigVersion, error) {
	if err := q.LockEnvironmentConfig(ctx, dbq.LockEnvironmentConfigParams{OrgID: s.OrgID, GameID: s.GameID, EnvID: s.EnvID}); err != nil {
		return dbq.SquireConfigVersion{}, err
	}
	if err := ValidateItems(items); err != nil {
		return dbq.SquireConfigVersion{}, err
	}
	liveV, liveItems, err := Live(ctx, q, s)
	if err != nil {
		return dbq.SquireConfigVersion{}, err
	}
	raw, _ := json.Marshal(items)
	v, err := q.InsertConfigVersion(ctx, dbq.InsertConfigVersionParams{
		OrgID: s.OrgID, GameID: s.GameID, EnvID: s.EnvID, Version: liveV + 1, Items: raw,
		Message: message, Source: source, PublishedBy: actor.ID, PublishedByName: actor.Name,
	})
	if err != nil {
		return v, err
	}
	if !keepDraft {
		return v, nil
	}
	d, err := q.GetConfigDraftForUpdate(ctx, dbq.GetConfigDraftForUpdateParams{OrgID: s.OrgID, GameID: s.GameID, EnvID: s.EnvID})
	if db.IsNoRows(err) {
		return v, nil
	}
	if err != nil {
		return v, err
	}
	if d.BaseVersion != liveV {
		return v, nil // already stale against an older version; the console offers a rebase
	}
	draftItems, err := Decode(d.Items)
	if err != nil {
		return v, err
	}
	var changes []Change
	_ = json.Unmarshal(d.Changes, &changes)
	rebased, _ := Rebase(liveItems, draftItems, items, changes)
	rb, _ := json.Marshal(rebased)
	_, err = q.UpsertConfigDraft(ctx, dbq.UpsertConfigDraftParams{OrgID: s.OrgID, GameID: s.GameID, EnvID: s.EnvID, BaseVersion: v.Version, Items: rb, Changes: d.Changes})
	return v, err
}
