package db

import (
	"os"
	"path/filepath"
	"regexp"
	"strings"
	"testing"
)

// scopedTables need the full scope in every query; gameTables need org and
// game; orgTables need org. Tables not listed here aren't tenant data
// (users, sessions) or are looked up by an unguessable credential.
var (
	envTables = []string{"core.api_keys", "core.usage_daily", "core.deletion_requests",
		"squire.players", "squire.refresh_tokens", "squire.player_storage", "squire.global_storage",
		"squire.config_versions", "squire.config_drafts", "squire.leaderboards", "squire.leaderboard_scores",
		"squire.coop_lobbies", "squire.coop_members", "squire.coop_session_stats",
		"lantern.event_schemas", "lantern.funnels", "lantern.export_destinations", "lantern.export_runs",
		"crossroads.experiments", "crossroads.live_snapshots"}
	gameTables = []string{"squire.game_modules"}
	// core.environments uses id (not env_id) for the environment.
	envByIDTables = []string{"core.environments"}
	orgTables     = []string{"core.games", "core.memberships", "core.invites", "core.org_limits", "core.audit_log"}
)

// Queries allowed to skip the rule, each with the reason.
var exempt = map[string]string{
	"ResolvePublicKey":              "resolves a scope from a public key value",
	"ResolveServerKey":              "resolves a scope from a server key hash",
	"GetInviteByToken":              "looked up by a secret token hash",
	"ListMyOrgs":                    "filtered by the signed-in user",
	"DeleteStaleInvites":            "retention job over all tenants",
	"DeleteAuditBefore":             "retention job over all tenants",
	"DeleteUsageBefore":             "retention job over all tenants",
	"RecentProbeResults":            "platform rows have an empty scope; env rows are filtered by scope",
	"DeleteProbeResultsBefore":      "retention job over all tenants",
	"OrgUsageSince":                 "org-wide monthly total for quotas, filtered by org",
	"OrgStorageBytes":               "org-wide storage total for the quota, filtered by org",
	"GetRefreshToken":               "looked up by a secret token hash; scope checked by the caller",
	"UseRefreshToken":               "looked up by a secret token hash",
	"ListAnonPurgeCandidates":       "purge job over games that opted in",
	"SumStorageBytesByEnv":          "metering job over all tenants",
	"OpenDeletionRequests":          "deletion job over all tenants",
	"MarkDeletionDone":              "by request id from OpenDeletionRequests",
	"OverdueDeletionRequests":       "SLA job over all tenants",
	"DeleteExpiredRefreshTokens":    "retention job over all tenants",
	"DeleteOldScores":               "retention job over all tenants",
	"DeleteOldSessionStats":         "retention job over all tenants",
	"DeleteOldLobbies":              "retention job over all tenants",
	"CloseStaleLobbies":             "expiry job over all tenants",
	"ListEnvTiers":                  "retention stamping over all tenants",
	"ListAllFunnels":                "rollup job over all tenants",
	"ListEnabledExportDestinations": "export job over all tenants",
	"FinishExportRun":               "by run id from StartExportRun",
	"DeleteOldExportRuns":           "retention job over all tenants",
	"ExperimentsForRollup":          "results job over all tenants",
	"ExperimentsToRestamp":          "retention job over all tenants",
}

var nameRe = regexp.MustCompile(`(?m)^-- name: (\w+)`)

func TestEveryQueryIsScoped(t *testing.T) {
	files, _ := filepath.Glob("queries/*.sql")
	if len(files) == 0 {
		t.Fatal("no query files found")
	}
	for _, f := range files {
		src, err := os.ReadFile(f)
		if err != nil {
			t.Fatal(err)
		}
		idx := nameRe.FindAllStringSubmatchIndex(string(src), -1)
		for i, m := range idx {
			name := string(src[m[2]:m[3]])
			end := len(src)
			if i+1 < len(idx) {
				end = idx[i+1][0]
			}
			body := strings.ToLower(string(src[m[1]:end]))
			if nl := strings.IndexByte(body, '\n'); nl >= 0 {
				body = body[nl+1:] // drop the rest of the "-- name:" line
			}
			if _, ok := exempt[name]; ok {
				continue
			}
			check := func(tables []string, cols ...string) {
				for _, tbl := range tables {
					if !regexp.MustCompile(`\b` + regexp.QuoteMeta(tbl) + `\b`).MatchString(body) {
						continue
					}
					if strings.HasPrefix(strings.TrimSpace(body), "insert") {
						continue // inserts write the scope columns themselves
					}
					for _, c := range cols {
						if !regexp.MustCompile(`\b(\w+\.)?` + c + `\s*=`).MatchString(body) {
							t.Errorf("%s: query %s uses %s without filtering on %s", f, name, tbl, c)
						}
					}
				}
			}
			check(envTables, "org_id", "game_id", "env_id")
			check(gameTables, "org_id", "game_id")
			check(envByIDTables, "org_id", "game_id")
			check(orgTables, "org_id")
		}
	}
}
