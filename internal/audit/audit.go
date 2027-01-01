// Package audit writes the audit log (TECH_SPEC §4.4). Call Record with the
// transaction's queries, so the audit row commits or rolls back with the change.
package audit

import (
	"context"
	"encoding/json"
	"strings"

	"github.com/factoriato/guild-server/internal/db/dbq"
	"github.com/factoriato/guild-server/internal/scope"
)

// Retention is how long audit rows are kept (PRD §1.3: 1 year).
const RetentionDays = 365

// Entry is one change.
type Entry struct {
	Action string // e.g. "api_key.create", "member.role_change"
	Target string // the changed object's ID or name
	Before any
	After  any
	// Scope overrides the request scope (e.g. a game created at org level).
	Scope *scope.Scope
}

// Record writes e with the scope and principal from ctx.
func Record(ctx context.Context, q *dbq.Queries, e Entry) error {
	s, _ := scope.From(ctx)
	if e.Scope != nil {
		s = *e.Scope
	}
	p, ok := scope.PrincipalFrom(ctx)
	if !ok {
		p = scope.Principal{}
	}
	return q.InsertAudit(ctx, dbq.InsertAuditParams{
		OrgID:     s.OrgID,
		GameID:    nullable(s.GameID),
		EnvID:     nullable(s.EnvID),
		ActorType: p.ActorType(),
		ActorID:   p.ActorID(),
		ActorName: p.Name,
		Action:    e.Action,
		Target:    e.Target,
		Before:    redactJSON(e.Before),
		After:     redactJSON(e.After),
		Ip:        p.IP,
	})
}

func nullable(s string) *string {
	if s == "" {
		return nil
	}
	return &s
}

// redactJSON marshals v, replacing any field whose name suggests a secret.
func redactJSON(v any) []byte {
	if v == nil {
		return nil
	}
	b, err := json.Marshal(v)
	if err != nil {
		return nil
	}
	var generic any
	if json.Unmarshal(b, &generic) != nil {
		return b
	}
	out, _ := json.Marshal(redact(generic))
	return out
}

func redact(v any) any {
	switch t := v.(type) {
	case map[string]any:
		for k, val := range t {
			lk := strings.ToLower(k)
			if strings.Contains(lk, "secret") || strings.Contains(lk, "password") || strings.Contains(lk, "token") || lk == "hash" || strings.HasSuffix(lk, "_hash") {
				t[k] = "[redacted]"
				continue
			}
			t[k] = redact(val)
		}
		return t
	case []any:
		for i := range t {
			t[i] = redact(t[i])
		}
	}
	return v
}
