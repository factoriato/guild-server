#!/bin/sh
# Proves that ./guild backup + ./guild restore bring back everything: backs up
# the running stack, deletes every volume and .env, restores, and compares
# PostgreSQL rows, ClickHouse rows, stored objects and a console sign-in.
# DESTRUCTIVE for the local stack's data (it is restored at the end).
#   deploy/compose/tests/backup-restore.sh
set -eu
cd "$(dirname "$0")/.."
tmp=$(mktemp -d)
trap 'rm -rf "$tmp"' EXIT

pg_counts() {
  docker compose exec -T postgres psql -U guild -d guild -Atc "
    select 'users', count(*) from core.users union all
    select 'games', count(*) from core.games union all
    select 'signing_keys', count(*) from core.signing_keys union all
    select 'players', count(*) from squire.players union all
    select 'player_storage', count(*) from squire.player_storage union all
    select 'config_versions', count(*) from squire.config_versions union all
    select 'leaderboard_scores', count(*) from squire.leaderboard_scores union all
    select 'experiments', count(*) from crossroads.experiments union all
    select 'funnels', count(*) from lantern.funnels order by 1"
}
ch_counts() {
  docker compose exec -T clickhouse sh -c 'clickhouse-client --user "$CLICKHOUSE_USER" --password "$CLICKHOUSE_PASSWORD" -q "SELECT name, total_rows FROM system.tables WHERE database = '"'lantern'"' AND name != '"'schema_migrations'"' ORDER BY name FORMAT TSV"'
}
# FINAL counts survive merges; the live table may still hold duplicates.
ch_final() {
  docker compose exec -T clickhouse sh -c 'clickhouse-client --user "$CLICKHOUSE_USER" --password "$CLICKHOUSE_PASSWORD" -q "SELECT (SELECT count() FROM lantern.events FINAL), (SELECT count() FROM lantern.crashes FINAL), (SELECT count() FROM lantern.summaries_daily FINAL) FORMAT TSV"'
}
objects() { docker compose run --rm --no-deps -T lantern objects-backup 2>/dev/null | tar -tf - | sort; }

pg_counts > "$tmp/pg.before"
ch_final > "$tmp/ch.before"
objects > "$tmp/objects.before"
cp .env "$tmp/env.before"
echo "before: $(tr '\n' ' ' < "$tmp/pg.before")"
echo "before: events/crashes/summaries $(cat "$tmp/ch.before"), $(wc -l < "$tmp/objects.before" | tr -d ' ') objects"
[ "$(grep -c . "$tmp/objects.before")" -gt 0 ] || echo "note: no stored objects to compare"

./guild backup "$tmp/backup"

echo "Deleting every volume and .env…"
docker compose down -v
mv .env "$tmp/env.moved"

./guild restore "$tmp/backup"

fail=0
cmp -s .env "$tmp/env.before" || { echo "FAIL .env differs after restore"; fail=1; }
pg_counts > "$tmp/pg.after"
ch_final > "$tmp/ch.after"
objects > "$tmp/objects.after"
diff "$tmp/pg.before" "$tmp/pg.after" || { echo "FAIL PostgreSQL rows differ"; fail=1; }
# Raw events and crashes must match exactly. Summaries are derived: the
# restarted Lantern recomputes them from the restored events at startup, so
# a restore may add summary rows that weren't computed yet, but never lose any.
read -r ev_b cr_b su_b < "$tmp/ch.before"
read -r ev_a cr_a su_a < "$tmp/ch.after"
[ "$ev_a" = "$ev_b" ] || { echo "FAIL events: $ev_b before, $ev_a after"; fail=1; }
[ "$cr_a" = "$cr_b" ] || { echo "FAIL crashes: $cr_b before, $cr_a after"; fail=1; }
[ "$su_a" -ge "$su_b" ] || { echo "FAIL summaries: $su_b before, $su_a after"; fail=1; }
diff "$tmp/objects.before" "$tmp/objects.after" || { echo "FAIL stored objects differ"; fail=1; }

# The owner can sign in (password hashes and sessions table restored), and
# setup isn't offered again.
port=$(grep -E '^GUILD_HTTP_PORT=' .env | cut -d= -f2)
base="http://localhost:${port:-8700}"
curl -fsS "$base/squire/api/setup" | grep -q '"needed":false' || { echo "FAIL setup is offered again after restore"; fail=1; }
if [ -n "${GUILD_E2E_EMAIL:-alex@skyward.example}" ]; then
  jar="$tmp/jar"
  curl -fsS -c "$jar" -o /dev/null "$base/squire/api/setup"
  csrf=$(awk '$6 == "guild_csrf" { print $7 }' "$jar")
  code=$(curl -s -o /dev/null -w '%{http_code}' -b "$jar" -H "Content-Type: application/json" -H "X-Guild-CSRF: $csrf" \
    -d "{\"email\":\"${GUILD_E2E_EMAIL:-alex@skyward.example}\",\"password\":\"${GUILD_E2E_PASSWORD:-correct horse battery}\"}" "$base/squire/api/auth/signin")
  [ "$code" = 200 ] || { echo "FAIL console sign-in after restore: HTTP $code"; fail=1; }
fi

[ $fail = 0 ] && echo "backup-restore: ok (PostgreSQL, ClickHouse, objects, .env and sign-in match)"
exit $fail
