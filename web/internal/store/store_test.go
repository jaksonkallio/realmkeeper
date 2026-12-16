package store

import (
	"context"
	"fmt"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"os"
	"strings"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/labstack/echo/v5"

	"github.com/jaksonkallio/realmkeeper/web/internal/events"
	"github.com/jaksonkallio/realmkeeper/web/internal/ingest"
	"github.com/jaksonkallio/realmkeeper/web/internal/projection"
)

// Integration tests run against a real Postgres when REALMKEEPER_TEST_DATABASE_URL is set, e.g.
//
//	REALMKEEPER_TEST_DATABASE_URL='postgres:///localdev?host=/run/postgresql&user=localdev' go test ./...
//
// Each test gets its own schema, dropped afterwards, so they never touch existing data.
func openTestStore(t *testing.T) *Store {
	t.Helper()
	base := os.Getenv("REALMKEEPER_TEST_DATABASE_URL")
	if base == "" {
		// In CI (GitHub sets CI) a missing database is a broken setup, not a reason to skip.
		if os.Getenv("CI") != "" {
			t.Fatal("REALMKEEPER_TEST_DATABASE_URL must be set in CI")
		}
		t.Skip("REALMKEEPER_TEST_DATABASE_URL not set")
	}
	ctx := context.Background()

	schema := fmt.Sprintf("realmkeeper_test_%d", time.Now().UnixNano())
	admin, err := pgx.Connect(ctx, base)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := admin.Exec(ctx, "CREATE SCHEMA "+schema); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() {
		_, _ = admin.Exec(context.Background(), "DROP SCHEMA "+schema+" CASCADE")
		admin.Close(context.Background())
	})

	sep := "?"
	if strings.Contains(base, "?") {
		sep = "&"
	}
	st, err := Open(ctx, base+sep+"search_path="+schema)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(st.Close)
	if err := st.Migrate(ctx); err != nil {
		t.Fatal(err)
	}
	return st
}

// post sends a raw batch through the real HTTP handler, as the mod would, then brings the stats
// projection up to date.
func post(t *testing.T, st *Store, body string) (int, string) {
	t.Helper()
	code, resp := postOnly(t, st, body)
	project(t, st)
	return code, resp
}

// project catches the stats projection up with the event log.
func project(t *testing.T, st *Store) {
	t.Helper()
	if err := statsRunner(t, st).CatchUp(context.Background()); err != nil {
		t.Fatal(err)
	}
}

func statsRunner(t *testing.T, st *Store) *projection.Runner {
	t.Helper()
	ctx := context.Background()
	r, err := projection.NewRunner(st.Events(), st.ProjectorBackend(), st, slog.New(slog.DiscardHandler), StatsProjector(nil))
	if err != nil {
		t.Fatal(err)
	}
	if err := r.RebuildChanged(ctx); err != nil {
		t.Fatal(err)
	}
	return r
}

// postOnly sends a raw batch through the real HTTP handler, as the mod would.
func postOnly(t *testing.T, st *Store, body string) (int, string) {
	t.Helper()
	e := echo.New()
	h := ingest.NewHandler(st, nil, nil, nil, slog.New(slog.DiscardHandler))
	e.POST("/api/v1/events", h.PostEvents)
	req := httptest.NewRequest(http.MethodPost, "/api/v1/events", strings.NewReader(body))
	req.Header.Set("Content-Type", "application/json")
	rec := httptest.NewRecorder()
	e.ServeHTTP(rec, req)
	return rec.Code, rec.Body.String()
}

func scalar[T any](t *testing.T, st *Store, sql string, args ...any) T {
	t.Helper()
	var v T
	if err := st.pool.QueryRow(context.Background(), sql, args...).Scan(&v); err != nil {
		t.Fatalf("%s: %v", sql, err)
	}
	return v
}

// batch builds a payload in the exact shape the mod sends (including its 7-digit fractional
// seconds and System.Text.Json's + escaping of '+').
func batch(worldID string, events ...string) string {
	return `{"schema_version":1,"server_id":"test-server","world_id":"` + worldID + `","mod_version":"0.1.0",` +
		`"sent_at":"2026-12-10T02:26:43.4438741Z","events":[` + strings.Join(events, ",") + `]}`
}

const alice = `"player":{"uid":"+aliceUID","name":"Alice"}`
const bob = `"player":{"uid":"bobUID","name":"Bob"}`
const gt = `"game_time":{"total_days":36.3644,"year":0,"month":5,"day_of_year":36,"hour_of_day":8.75}`
const pos = `"position":{"x":512012,"y":124,"z":511999,"dimension":0}`

func event(id, typ, at, player, data string) string {
	parts := []string{`"id":"` + id + `"`, `"type":"` + typ + `"`, `"occurred_at":"` + at + `"`, gt, pos}
	if player != "" {
		parts = append(parts, player)
	}
	return "{" + strings.Join(append(parts, `"data":`+data), ",") + "}"
}

// eventTypes lists the world's events in log order.
func eventTypes(t *testing.T, st *Store, worldID string) []string {
	t.Helper()
	rows, err := st.pool.Query(context.Background(),
		`SELECT event_type FROM events WHERE aggregate_type = $1 AND aggregate_id = $2 ORDER BY counter`, events.Aggregate, worldID)
	if err != nil {
		t.Fatal(err)
	}
	out, err := pgx.CollectRows(rows, pgx.RowTo[string])
	if err != nil {
		t.Fatal(err)
	}
	return out
}

func TestIngestEndToEnd(t *testing.T) {
	st := openTestStore(t)
	const world = "world-dec-2026"

	first := batch(world,
		event("e1", "server_start", "2026-12-10T02:21:49.435474Z", "", `{"game_version":"1.22.7","world_name":"A new world","seed":1394003223,"map_size":[1024000,256,1024000],"default_spawn":{"x":512000,"y":123,"z":512000,"dimension":0}}`),
		event("e2", "player_join", "2026-12-10T02:23:26.6352075Z", alice, `{"role":"suplayer"}`),
		event("e3", "player_first_join", "2026-12-10T02:23:26.6503552Z", alice, `{}`),
		event("e4", "block_broken", "2026-12-10T02:23:41.1Z", alice, `{"block_code":"game:fern-eaglefern","held_item_code":null}`),
		event("e5", "block_broken", "2026-12-10T02:23:55Z", alice, `{"block_code":"game:fern-eaglefern","held_item_code":"game:stick"}`),
		event("e6", "creature_killed", "2026-12-10T02:51:00Z", alice, `{"entity_code":"game:chicken-rooster","entity_id":42,"damage_source":"Player","damage_type":"BluntAttack"}`),
		event("e7", "player_snapshot", "2026-12-10T02:24:00Z", alice, `{"game_mode":"Survival","health":15,"max_health":15,"saturation":1478.3516}`),
		event("e8", "player_join", "2026-12-10T02:30:00Z", bob, `{"role":"suplayer"}`),
		event("e9", "player_death", "2026-12-10T02:55:00Z", bob, `{"damage_source":"Player","damage_type":"PiercingAttack","pvp":true,"killer_entity_code":"game:player","killer_player":{"uid":"+aliceUID","name":"Alice"},"source_entity_code":"game:arrow-flint"}`),
		event("e10", "player_leave", "2026-12-10T02:56:00Z", alice, `{"reason":"disconnect","session_seconds":75.1}`),
		event("e11", "brand_new_event", "2026-12-10T02:56:00Z", alice, `{}`),
	)

	code, body := post(t, st, first)
	if code != http.StatusOK {
		t.Fatalf("first post: %d %s", code, body)
	}
	if !strings.Contains(body, `"stored":10`) || !strings.Contains(body, `"duplicates":0`) {
		t.Errorf("unexpected result: %s", body)
	}

	// World namespace, filled in from server_start.
	// server_start carries the default spawn, which the site measures north/south from.
	if got := scalar[float64](t, st, "SELECT spawn_z FROM worlds WHERE world_id = $1", world); got != 512000 {
		t.Errorf("spawn_z = %v, want 512000", got)
	}
	if got := scalar[string](t, st, "SELECT world_name FROM worlds WHERE world_id = $1 AND server_id = 'test-server'", world); got != "A new world" {
		t.Errorf("world_name = %q", got)
	}

	// Counters: two fern breaks in the 02:23 minute collapse into one row.
	if got := scalar[int64](t, st, `SELECT count FROM player_action_counts
		WHERE world_id = $1 AND player_uid = '+aliceUID' AND action = 'block_broken' AND subject = 'game:fern-eaglefern'
		AND bucket = '2026-12-10T02:23:00Z'`, world); got != 2 {
		t.Errorf("fern count = %d, want 2", got)
	}
	if got := scalar[int64](t, st, `SELECT count FROM player_action_counts WHERE action = 'creature_killed' AND subject = 'game:chicken-rooster'`); got != 1 {
		t.Errorf("chicken count = %d, want 1", got)
	}

	// Discrete: the PvP kill keeps full fidelity, killer included.
	if got := scalar[string](t, st, "SELECT killer_player_uid FROM player_deaths WHERE world_id = $1 AND player_uid = 'bobUID'", world); got != "+aliceUID" {
		t.Errorf("killer = %q", got)
	}
	if got := scalar[float64](t, st, "SELECT session_seconds FROM player_leaves WHERE event_id = 'e10'"); got != 75.1 {
		t.Errorf("session_seconds = %v", got)
	}

	// The event log: the batch's events on the world's aggregate, in batch order, then Alice's
	// blocks counted into one event. The unknown event is skipped.
	if got, want := eventTypes(t, st, world), []string{
		events.ServerStarted, events.PlayerJoined, events.PlayerFirstJoined, events.CreatureKilled, events.PlayerJoined,
		events.PlayerDied, events.PlayerLeft, events.BlocksBroken,
	}; strings.Join(got, " ") != strings.Join(want, " ") {
		t.Errorf("event log:\n got %v\nwant %v", got, want)
	}
	if got := scalar[string](t, st, `SELECT payload->>'player_uid' FROM events WHERE event_type = $1`, events.PlayerFirstJoined); got != "+aliceUID" {
		t.Errorf("first join player = %q", got)
	}

	// Gauges.
	if got := scalar[float64](t, st, "SELECT saturation FROM player_snapshots WHERE world_id = $1 AND player_uid = '+aliceUID'", world); got != 1478.3516 {
		t.Errorf("saturation = %v", got)
	}

	// A retried batch must not double-count.
	code, body = post(t, st, first)
	if code != http.StatusOK || !strings.Contains(body, `"duplicates":11`) || !strings.Contains(body, `"stored":0`) {
		t.Fatalf("replay: %d %s", code, body)
	}
	if got := len(eventTypes(t, st, world)); got != 8 {
		t.Errorf("after replay the log has %d events, want 8", got)
	}
	if got := scalar[int64](t, st, `SELECT sum(count) FROM player_action_counts WHERE action = 'block_broken'`); got != 2 {
		t.Errorf("after replay block_broken total = %d, want 2", got)
	}

	// New events in the same minute increment the existing bucket.
	code, body = post(t, st, batch(world,
		event("e20", "block_broken", "2026-12-10T02:23:59Z", alice, `{"block_code":"game:fern-eaglefern"}`),
	))
	if code != http.StatusOK {
		t.Fatalf("third post: %d %s", code, body)
	}
	if got := scalar[int64](t, st, `SELECT count FROM player_action_counts WHERE subject = 'game:fern-eaglefern' AND bucket = '2026-12-10T02:23:00Z'`); got != 3 {
		t.Errorf("fern count after increment = %d, want 3", got)
	}

	// A new playthrough is namespaced separately; same player, independent stats.
	code, body = post(t, st, batch("world-jan-2027",
		event("j1", "block_broken", "2027-01-01T10:00:00Z", alice, `{"block_code":"game:fern-eaglefern"}`),
	))
	if code != http.StatusOK {
		t.Fatalf("new world post: %d %s", code, body)
	}
	if got := scalar[int64](t, st, `SELECT sum(count) FROM player_action_counts WHERE world_id = $1`, world); got != 4 {
		t.Errorf("december total = %d, want 4 (unchanged by january)", got)
	}
	if got := scalar[int](t, st, `SELECT count(*) FROM world_players WHERE player_uid = '+aliceUID'`); got != 2 {
		t.Errorf("alice should belong to 2 worlds, got %d", got)
	}
}

func TestSnapshotsKeepLatestPerMinute(t *testing.T) {
	st := openTestStore(t)
	const world = "world-snapshots"
	snap := func(id, at, health string) string {
		return event(id, "player_snapshot", at, alice, `{"game_mode":"Survival","health":`+health+`,"max_health":15,"saturation":800}`)
	}
	mustPost := func(body string) {
		t.Helper()
		if code, resp := post(t, st, body); code != http.StatusOK {
			t.Fatalf("post: %d %s", code, resp)
		}
	}

	// The mod's 5s cadence, spread over batches as it would be.
	mustPost(batch(world, snap("s1", "2026-12-10T03:00:05Z", "15"), snap("s2", "2026-12-10T03:00:10Z", "14")))
	mustPost(batch(world, snap("s3", "2026-12-10T03:00:55Z", "9")))
	// An older sample for the same minute arriving late must not overwrite the newer one.
	mustPost(batch(world, snap("s4", "2026-12-10T03:00:30Z", "12")))
	mustPost(batch(world, snap("s5", "2026-12-10T03:01:05Z", "8")))

	if got := scalar[int](t, st, "SELECT count(*) FROM player_snapshots WHERE world_id = $1", world); got != 2 {
		t.Fatalf("rows = %d, want 2 (one per minute)", got)
	}
	if got := scalar[float64](t, st, "SELECT health FROM player_snapshots WHERE world_id = $1 AND bucket = '2026-12-10T03:00:00Z'", world); got != 9 {
		t.Errorf("03:00 health = %v, want 9 (the 03:00:55 sample)", got)
	}
	if got := scalar[string](t, st, "SELECT event_id FROM player_snapshots WHERE world_id = $1 AND bucket = '2026-12-10T03:00:00Z'", world); got != "s3" {
		t.Errorf("03:00 kept event %q, want s3", got)
	}
	if got := scalar[float64](t, st, "SELECT health FROM player_snapshots WHERE world_id = $1 AND bucket = '2026-12-10T03:01:00Z'", world); got != 8 {
		t.Errorf("03:01 health = %v, want 8", got)
	}
}

func TestIngestRejectsBadEnvelope(t *testing.T) {
	st := openTestStore(t)
	for name, body := range map[string]string{
		"not json":       `{"events": [`,
		"wrong schema":   `{"schema_version":2,"server_id":"s","world_id":"w","events":[]}`,
		"missing world":  `{"schema_version":1,"server_id":"s","events":[]}`,
		"missing server": `{"schema_version":1,"world_id":"w","events":[]}`,
	} {
		// 400, not 500: the mod drops a 4xx batch instead of retrying it forever.
		if code, resp := post(t, st, body); code != http.StatusBadRequest {
			t.Errorf("%s: got %d %s, want 400", name, code, resp)
		}
	}
}

func TestReadQueries(t *testing.T) {
	st := openTestStore(t)
	ctx := context.Background()
	const world = "world-reads"
	snap := func(id, at string, health int) string {
		return event(id, "player_snapshot", at, alice, fmt.Sprintf(`{"game_mode":"Survival","health":%d,"max_health":15,"saturation":800}`, health))
	}
	body := batch(world,
		event("r1", "player_join", "2026-12-10T03:00:00Z", alice, `{"role":"suplayer"}`),
		snap("r2", "2026-12-10T03:00:05Z", 15),
		snap("r3", "2026-12-10T03:01:05Z", 14),
		snap("r4", "2026-12-10T04:10:05Z", 9), // a later minute, in the next hour
		event("r5", "block_broken", "2026-12-10T03:00:10Z", alice, `{"block_code":"game:rock-granite"}`),
		event("r6", "block_broken", "2026-12-10T03:00:20Z", alice, `{"block_code":"game:rock-granite"}`),
		event("r7", "block_broken", "2026-12-10T03:00:30Z", alice, `{"block_code":"game:soil-low-normal"}`),
		event("r8", "player_join", "2026-12-10T03:02:00Z", bob, `{"role":"suplayer"}`),
		event("r9", "player_death", "2026-12-10T03:03:00Z", bob, `{"damage_source":"Player","damage_type":"PiercingAttack","pvp":true,"killer_entity_code":"game:player","killer_player":{"uid":"+aliceUID","name":"Alice"}}`),
		event("r10", "player_leave", "2026-12-10T04:11:00Z", alice, `{"reason":"disconnect","session_seconds":4260}`),
	)
	if code, resp := post(t, st, body); code != http.StatusOK {
		t.Fatalf("post: %d %s", code, resp)
	}

	worlds, err := st.ListWorlds(ctx)
	if err != nil || len(worlds) != 1 || worlds[0].PlayerCount != 2 || worlds[0].DisplayName() != world {
		t.Fatalf("ListWorlds = %+v, %v", worlds, err)
	}
	if _, err := st.GetWorld(ctx, "missing"); err != ErrNotFound {
		t.Errorf("GetWorld(missing) err = %v, want ErrNotFound", err)
	}

	// Case-insensitive name lookup.
	p, err := st.PlayerSummaryByName(ctx, world, "ALICE")
	if err != nil {
		t.Fatal(err)
	}
	if p.OnlineMinutes != 3 {
		t.Errorf("OnlineMinutes = %d, want 3 (one per stored snapshot minute)", p.OnlineMinutes)
	}
	if p.BlocksBroken != 3 || p.PvPKills != 1 || p.Deaths != 0 {
		t.Errorf("broken=%d pvp=%d deaths=%d, want 3, 1, 0", p.BlocksBroken, p.PvPKills, p.Deaths)
	}
	if p.Health == nil || *p.Health != 9 || p.LastLeaveAt == nil || p.LastSnapshotAt == nil {
		t.Errorf("latest state = health %v, leave %v, snapshot %v", p.Health, p.LastLeaveAt, p.LastSnapshotAt)
	}
	if _, err := st.PlayerSummaryByName(ctx, world, "nobody"); err != ErrNotFound {
		t.Errorf("unknown player err = %v, want ErrNotFound", err)
	}

	players, err := st.ListPlayerSummaries(ctx, world)
	if err != nil || len(players) != 2 {
		t.Fatalf("ListPlayerSummaries = %d players, %v", len(players), err)
	}
	for _, pl := range players {
		if pl.Name == "Bob" && pl.Deaths != 1 {
			t.Errorf("Bob deaths = %d, want 1", pl.Deaths)
		}
	}

	since := time.Date(2026, 12, 10, 0, 0, 0, 0, time.UTC)
	if series, err := st.PlayerSeries(ctx, world, p.UID, since); err != nil || len(series) != 3 {
		t.Errorf("PlayerSeries = %d points, %v", len(series), err)
	}
	hours, err := st.PlayerHourlyMinutes(ctx, world, p.UID, since)
	if err != nil || len(hours) != 2 || hours[0].Minutes != 2 || hours[1].Minutes != 1 {
		t.Errorf("PlayerHourlyMinutes = %+v, %v", hours, err)
	}
	top, err := st.PlayerTopSubjects(ctx, world, p.UID, "block_broken", 8)
	if err != nil || len(top) != 2 || top[0].Subject != "game:rock-granite" || top[0].Count != 2 {
		t.Errorf("PlayerTopSubjects = %+v, %v", top, err)
	}
	deaths, err := st.PlayerRecentDeaths(ctx, world, "bobUID", 10)
	if err != nil || len(deaths) != 1 || deaths[0].KillerName != "Alice" {
		t.Errorf("PlayerRecentDeaths = %+v, %v", deaths, err)
	}
}

func TestGroupMembershipMirrorsLatestSnapshot(t *testing.T) {
	st := openTestStore(t)
	ctx := context.Background()
	const world = "world-groups"
	snap := func(id, at, player, groups string) string {
		data := `{"game_mode":"Survival","health":15,"max_health":15,"saturation":800`
		if groups != "" {
			data += `,"groups":` + groups
		}
		return event(id, "player_snapshot", at, player, data+"}")
	}
	mustPost := func(events ...string) {
		t.Helper()
		if code, resp := post(t, st, batch(world, events...)); code != http.StatusOK {
			t.Fatalf("post: %d %s", code, resp)
		}
	}
	members := func() string {
		t.Helper()
		ms, err := st.ListGroupMembers(ctx, world)
		if err != nil {
			t.Fatal(err)
		}
		var parts []string
		for _, m := range ms {
			parts = append(parts, fmt.Sprintf("%s:%s:%s", m.GroupName, m.PlayerUID, m.Level))
		}
		return strings.Join(parts, " ")
	}

	mustPost(
		snap("g1", "2026-12-10T03:00:05Z", alice, `[{"uid":1,"name":"The Iron Pact","level":"owner"},{"uid":2,"name":"Traders","level":"member"}]`),
		snap("g2", "2026-12-10T03:00:05Z", bob, `[{"uid":1,"name":"The Iron Pact","level":"member"}]`),
	)
	if got, want := members(), "The Iron Pact:+aliceUID:owner The Iron Pact:bobUID:member Traders:+aliceUID:member"; got != want {
		t.Fatalf("after first batch:\n got %s\nwant %s", got, want)
	}

	// Alice leaves the Pact; the Traders get renamed.
	mustPost(snap("g3", "2026-12-10T03:01:05Z", alice, `[{"uid":2,"name":"Saltmarsh Traders","level":"member"}]`))
	if got, want := members(), "Saltmarsh Traders:+aliceUID:member The Iron Pact:bobUID:member"; got != want {
		t.Fatalf("after leaving:\n got %s\nwant %s", got, want)
	}

	// A late, older snapshot must not roll that back.
	mustPost(snap("g4", "2026-12-10T03:00:30Z", alice, `[{"uid":1,"name":"The Iron Pact","level":"owner"}]`))
	// Nor may a snapshot from a mod that doesn't send groups at all.
	mustPost(snap("g5", "2026-12-10T03:02:05Z", alice, ""))
	if got, want := members(), "Saltmarsh Traders:+aliceUID:member The Iron Pact:bobUID:member"; got != want {
		t.Fatalf("after stale and groupless snapshots:\n got %s\nwant %s", got, want)
	}

	// An empty list means no groups.
	mustPost(snap("g6", "2026-12-10T03:03:05Z", alice, `[]`))
	if got, want := members(), "The Iron Pact:bobUID:member"; got != want {
		t.Fatalf("after leaving all groups:\n got %s\nwant %s", got, want)
	}

	// Each change of membership is in the log, once, dated to the snapshot that showed it.
	rows, err := st.pool.Query(ctx, `
		SELECT event_type || ' ' || (payload->>'player_uid') || ' ' || (payload->>'group_uid') || ' ' || to_char((payload->>'at')::timestamptz AT TIME ZONE 'UTC', 'HH24:MI')
		FROM events WHERE aggregate_id = $1 AND event_type IN ($2, $3) ORDER BY counter`, world, events.FactionJoined, events.FactionLeft)
	if err != nil {
		t.Fatal(err)
	}
	got, err := pgx.CollectRows(rows, pgx.RowTo[string])
	if err != nil {
		t.Fatal(err)
	}
	want := []string{
		"faction-joined +aliceUID 1 03:00", "faction-joined +aliceUID 2 03:00", "faction-joined bobUID 1 03:00",
		"faction-left +aliceUID 1 03:01",
		"faction-left +aliceUID 2 03:03",
	}
	if strings.Join(got, "\n") != strings.Join(want, "\n") {
		t.Errorf("faction events:\n got %v\nwant %v", got, want)
	}
}

func TestFactionHeraldry(t *testing.T) {
	st := openTestStore(t)
	ctx := context.Background()
	const world = "world-heraldry"
	snap := func(id, at, groups string) string {
		return event(id, "player_snapshot", at, alice, `{"game_mode":"Survival","health":15,"max_health":15,"saturation":800,"groups":`+groups+`}`)
	}
	post1 := func(e string) {
		t.Helper()
		if code, resp := post(t, st, batch(world, e)); code != http.StatusOK {
			t.Fatalf("post: %d %s", code, resp)
		}
	}
	heraldry := func() string {
		t.Helper()
		ms, err := st.ListGroupMembers(ctx, world)
		if err != nil || len(ms) != 1 {
			t.Fatalf("ListGroupMembers = %+v, %v", ms, err)
		}
		m := ms[0]
		return fmt.Sprintf("%s/%s/%s/%s", m.PrimaryColor, m.SecondaryColor, m.Crest, m.Motto)
	}

	post1(snap("h1", "2026-12-10T05:00:05Z", `[{"uid":1,"name":"The Iron Pact","level":"owner","primary_color":"gules","secondary_color":"or","crest":"swords","motto":"  Steel   before silver "}]`))
	if got := heraldry(); got != "gules/or/swords/Steel before silver" {
		t.Errorf("after setting: %q", got)
	}
	// A late, older snapshot (from before the leader changed anything) must not undo it.
	post1(snap("h2", "2026-12-10T04:59:00Z", `[{"uid":1,"name":"The Iron Pact","level":"owner"}]`))
	if got := heraldry(); got != "gules/or/swords/Steel before silver" {
		t.Errorf("after stale snapshot: %q", got)
	}
	// A newer snapshot without heraldry means the leader reset it.
	post1(snap("h3", "2026-12-10T05:01:05Z", `[{"uid":1,"name":"The Iron Pact","level":"owner"}]`))
	if got := heraldry(); got != "///" {
		t.Errorf("after reset: %q", got)
	}
}

func TestAccoladeMetrics(t *testing.T) {
	st := openTestStore(t)
	ctx := context.Background()
	const world = "world-accolades"
	// Snapshot at a given position; travel only counts x and z.
	at := func(id, when string, x, y, z float64, dim int) string {
		return fmt.Sprintf(`{"id":%q,"type":"player_snapshot","occurred_at":%q,%s,"position":{"x":%g,"y":%g,"z":%g,"dimension":%d},"data":{"health":15,"max_health":15}}`,
			id, when, alice, x, y, z, dim)
	}
	body := batch(world,
		at("t1", "2026-12-10T06:00:05Z", 0, 100, 0, 0),
		at("t2", "2026-12-10T06:01:05Z", 30, 90, 40, 0),    // +50 blocks
		at("t3", "2026-12-10T06:02:05Z", 30, 20, 140, 0),   // +100 (and down to Y 20)
		at("t4", "2026-12-10T06:03:05Z", 5000, 20, 140, 0), // teleport: dropped
		at("t5", "2026-12-10T06:04:05Z", 5000, 20, 150, 0), // +10
		at("t6", "2026-12-10T06:30:05Z", 5100, 20, 150, 0), // after an offline gap: dropped
		at("t7", "2026-12-10T06:31:05Z", 5100, 20, 160, 1), // into another dimension: dropped
		event("k1", "creature_killed", "2026-12-10T06:00:10Z", alice, `{"entity_code":"game:drifter-normal"}`),
		event("k2", "creature_killed", "2026-12-10T06:00:11Z", alice, `{"entity_code":"game:wolf-male"}`),
		event("k3", "creature_killed", "2026-12-10T06:00:12Z", alice, `{"entity_code":"game:chicken-rooster"}`),
		event("k4", "creature_killed", "2026-12-10T06:00:13Z", alice, `{"entity_code":"game:strawdummy"}`), // not a creature
		event("b1", "block_broken", "2026-12-10T06:00:20Z", alice, `{"block_code":"game:crop-carrot-7"}`),
		event("b2", "block_broken", "2026-12-10T06:00:21Z", alice, `{"block_code":"game:ore-poor-nativecopper-granite"}`),
		event("b3", "block_broken", "2026-12-10T06:00:22Z", alice, `{"block_code":"game:rock-granite"}`),
		event("p1", "block_placed", "2026-12-10T06:00:23Z", alice, `{"block_code":"game:planks-oak-ud"}`),
		event("d1", "player_death", "2026-12-10T06:00:30Z", bob, `{"damage_source":"Player","pvp":true,"killer_player":{"uid":"+aliceUID","name":"Alice"}}`),
		event("d2", "player_death", "2026-12-10T06:00:40Z", bob, `{"damage_source":"Player","killer_player":{"uid":"bobUID","name":"Bob"}}`), // self-kill
	)
	if code, resp := post(t, st, body); code != http.StatusOK {
		t.Fatalf("post: %d %s", code, resp)
	}

	ms, err := st.AccoladeMetrics(ctx, world, MetricsQuery{
		MonsterCodes:     []string{"game:drifter-%"},
		NonCreatureCodes: []string{"game:strawdummy%"},
		MaxStepBlocks:    1500,
		MaxStepGap:       2 * time.Minute,
	})
	if err != nil {
		t.Fatal(err)
	}
	var a, b *PlayerMetrics
	for i := range ms {
		switch ms[i].Name {
		case "Alice":
			a = &ms[i]
		case "Bob":
			b = &ms[i]
		}
	}
	if a == nil || b == nil {
		t.Fatalf("metrics = %+v", ms)
	}
	if a.TravelBlocks != 160 {
		t.Errorf("travel = %v, want 160 (50 + 100 + 10; teleport, gap and dimension change dropped)", a.TravelBlocks)
	}
	if a.MonstersSlain != 1 || a.AnimalsSlain != 2 {
		t.Errorf("monsters = %d, animals = %d, want 1 and 2 (the straw dummy is neither)", a.MonstersSlain, a.AnimalsSlain)
	}
	if a.CropsHarvested != 1 || a.OresMined != 1 || a.BlocksBroken != 3 || a.BlocksPlaced != 1 {
		t.Errorf("crops=%d ores=%d broken=%d placed=%d", a.CropsHarvested, a.OresMined, a.BlocksBroken, a.BlocksPlaced)
	}
	if a.PvPKills != 1 || b.PvPKills != 0 {
		t.Errorf("pvp kills: alice %d, bob %d (a self-kill isn't a kill)", a.PvPKills, b.PvPKills)
	}
	if a.MinutesPlayed != 7 || a.DeepestY == nil || *a.DeepestY != 20 {
		t.Errorf("minutes=%d deepest=%v", a.MinutesPlayed, a.DeepestY)
	}
	// North and south only count the overworld: the step at Z 160 is in dimension 1.
	if a.NorthmostZ == nil || *a.NorthmostZ != 0 || a.SouthmostZ == nil || *a.SouthmostZ != 150 {
		t.Errorf("northmost=%v southmost=%v, want 0 and 150", a.NorthmostZ, a.SouthmostZ)
	}
	if b.DeepestY != nil || b.MinutesPlayed != 0 {
		t.Errorf("bob has no snapshots: deepest=%v minutes=%d", b.DeepestY, b.MinutesPlayed)
	}
}

func TestAccoladeMetricsNewer(t *testing.T) {
	st := openTestStore(t)
	ctx := context.Background()
	const world = "world-accolades-2"
	snap := func(id, when string, y float64, groups string) string {
		return fmt.Sprintf(`{"id":%q,"type":"player_snapshot","occurred_at":%q,%s,"position":{"x":0,"y":%g,"z":0,"dimension":0},"data":{"health":15,"groups":%s}}`,
			id, when, alice, y, groups)
	}
	mustPost := func(events ...string) {
		t.Helper()
		if code, resp := post(t, st, batch(world, events...)); code != http.StatusOK {
			t.Fatalf("post: %d %s", code, resp)
		}
	}
	// Alice joins the Pact, then also the Traders, then leaves the Pact: three snapshots, two
	// distinct factions, of which she's now in one.
	mustPost(
		snap("n1", "2026-12-10T07:00:05Z", 90, `[{"uid":1,"name":"The Iron Pact","level":"member"}]`),
		snap("n2", "2026-12-10T07:01:05Z", 205, `[{"uid":1,"name":"The Iron Pact","level":"member"},{"uid":2,"name":"Traders","level":"member"}]`),
		event("c1", "chat_message", "2026-12-10T07:01:10Z", alice, `{"length":5}`),
		event("c2", "chat_message", "2026-12-10T07:01:20Z", alice, `{"length":9}`),
		event("x1", "player_death", "2026-12-10T07:01:30Z", alice, `{"damage_source":"Fall"}`),
	)
	mustPost(snap("n3", "2026-12-10T07:02:05Z", 120, `[{"uid":2,"name":"Traders","level":"member"}]`))

	ms, err := st.AccoladeMetrics(ctx, world, MetricsQuery{MaxStepBlocks: 1500, MaxStepGap: 2 * time.Minute})
	if err != nil || len(ms) != 1 {
		t.Fatalf("metrics = %+v, %v", ms, err)
	}
	m := ms[0]
	if m.FactionsJoined != 2 {
		t.Errorf("factions joined = %d, want 2 (leaving the Pact doesn't erase having joined it)", m.FactionsJoined)
	}
	if m.HighestY == nil || *m.HighestY != 205 || m.MessagesSent != 2 || m.Deaths != 1 {
		t.Errorf("highest=%v messages=%d deaths=%d", m.HighestY, m.MessagesSent, m.Deaths)
	}
	// The current membership carries when it began (first in the 07:01 snapshot), for the
	// map's longest-membership tie-break.
	if ms, err := st.ListGroupMembers(ctx, world); err != nil || len(ms) != 1 || ms[0].JoinedAt == nil ||
		!ms[0].JoinedAt.Equal(time.Date(2026, 12, 10, 7, 1, 5, 0, time.UTC)) {
		t.Errorf("ListGroupMembers = %+v, %v; want Traders joined at 07:01:05", ms, err)
	}
	if got := scalar[int](t, st, "SELECT count(*) FROM player_group_members WHERE world_id = $1", world); got != 1 {
		t.Errorf("current memberships = %d, want 1 (history is separate)", got)
	}
}

func TestRealmSchedule(t *testing.T) {
	st := openTestStore(t)
	ctx := context.Background()
	const world = "world-realm"
	n := 0
	report := func(at, name, sessions string) {
		t.Helper()
		n++
		data := `{"realm":` + name + `,"enforced":true,"time_zone":"America/Chicago",` +
			`"starts_at":"2026-12-01T06:00:00Z","ends_at":"2027-01-01T06:00:00Z",` +
			`"schedules":[{"days_of_week":["MON","TUE"],"days_of_month":[],"at":"19:00","duration_minutes":240,"description":"Mondays and Tuesdays at 7:00 PM"}],` +
			`"sessions":[` + sessions + `]}`
		if code, resp := post(t, st, batch(world, event(fmt.Sprintf("r%d", n), "realm_schedule", at, "", data))); code != http.StatusOK {
			t.Fatalf("post: %d %s", code, resp)
		}
	}
	session := func(start, end string) string { return `{"starts_at":"` + start + `","ends_at":"` + end + `"}` }
	sessions := func() string {
		t.Helper()
		rs, ok, err := st.GetRealmSchedule(ctx, world)
		if err != nil || !ok {
			t.Fatalf("GetRealmSchedule: ok=%v err=%v", ok, err)
		}
		var out []string
		for _, s := range rs.Sessions {
			out = append(out, s.StartsAt.UTC().Format("02T15")+"-"+s.EndsAt.UTC().Format("02T15"))
		}
		return strings.Join(out, " ")
	}

	if _, ok, err := st.GetRealmSchedule(ctx, "no-such-world"); ok || err != nil {
		t.Fatalf("unknown world: ok=%v err=%v", ok, err)
	}

	report("2026-12-07T12:00:00.1234567Z", `"December 2026"`,
		session("2026-12-08T01:00:00Z", "2026-12-08T05:00:00Z")+","+
			session("2026-12-10T01:00:00Z", "2026-12-10T05:00:00Z")+","+
			session("2026-12-12T21:00:00Z", "2026-12-13T05:00:00Z"))
	if got := sessions(); got != "08T01-08T05 10T01-10T05 12T21-13T05" {
		t.Errorf("first report: %s", got)
	}
	w, err := st.GetWorld(ctx, world)
	if err != nil || w.DisplayName() != "December 2026" {
		t.Errorf("label = %q, %v", w.DisplayName(), err)
	}

	// Mid-session the schedule changes: the running session now ends sooner, and Saturday's is
	// gone. The past session stays.
	report("2026-12-10T03:00:00.7654321Z", `null`,
		session("2026-12-10T01:00:00Z", "2026-12-10T04:00:00Z")+","+
			session("2026-12-15T01:00:00Z", "2026-12-15T05:00:00Z"))
	if got := sessions(); got != "08T01-08T05 10T01-10T04 15T01-15T05" {
		t.Errorf("after change: %s", got)
	}
	if w, _ := st.GetWorld(ctx, world); w.DisplayName() != "December 2026" {
		t.Errorf("a report with no name cleared the label: %q", w.DisplayName())
	}

	// A late, older report changes nothing.
	report("2026-12-09T00:00:00Z", `"Stale"`, session("2026-12-20T01:00:00Z", "2026-12-20T05:00:00Z"))
	if got := sessions(); got != "08T01-08T05 10T01-10T04 15T01-15T05" {
		t.Errorf("after stale report: %s", got)
	}
	rs, _, _ := st.GetRealmSchedule(ctx, world)
	if !rs.ReportedAt.Equal(time.Date(2026, 12, 10, 3, 0, 0, 765432000, time.UTC)) || rs.TimeZone != "America/Chicago" ||
		len(rs.Schedules) != 1 || rs.Schedules[0].Duration != 4*time.Hour || rs.StartsAt == nil || rs.EndsAt == nil {
		t.Errorf("schedule = %+v", rs)
	}
	if w, _ := st.GetWorld(ctx, world); w.DisplayName() != "December 2026" {
		t.Errorf("stale report renamed the realm: %q", w.DisplayName())
	}
}

// TestStatsRebuildFromTheLog checks the stats tables are a pure projection of the event log:
// truncated and replayed, they come out the same.
func TestStatsRebuildFromTheLog(t *testing.T) {
	st := openTestStore(t)
	ctx := context.Background()
	const world = "world-rebuild"
	if code, resp := post(t, st, batch(world,
		event("a1", "player_join", "2026-12-10T08:00:00Z", alice, `{"role":"suplayer"}`),
		event("a2", "block_placed", "2026-12-10T08:00:10Z", alice, `{"block_code":"game:planks-oak-ud"}`),
		event("a3", "block_placed", "2026-12-10T08:01:10Z", alice, `{"block_code":"game:planks-oak-ud"}`),
		event("a4", "creature_killed", "2026-12-10T08:01:20Z", alice, `{"entity_code":"game:wolf-male"}`),
		event("a5", "player_death", "2026-12-10T08:02:00Z", bob, `{"damage_source":"Player","killer_player":{"uid":"+aliceUID","name":"Alice"}}`),
		event("a6", "player_snapshot", "2026-12-10T08:02:05Z", alice, `{"health":15,"groups":[{"uid":7,"name":"Pact","level":"owner"}]}`),
		event("a7", "player_leave", "2026-12-10T08:03:00Z", alice, `{"session_seconds":180}`),
	)); code != http.StatusOK {
		t.Fatalf("post: %d %s", code, resp)
	}

	dump := func() string {
		t.Helper()
		var out []string
		for _, table := range StatsTables {
			out = append(out, table+": "+scalar[string](t, st, `SELECT coalesce(string_agg(r::text, ' | ' ORDER BY r::text), '') FROM `+table+` r`))
		}
		return strings.Join(out, "\n")
	}
	before := dump()
	for _, table := range StatsTables {
		if scalar[int](t, st, `SELECT count(*) FROM `+table) == 0 {
			t.Errorf("%s is empty: the test should cover every stats table", table)
		}
	}

	if err := statsRunner(t, st).Rebuild(ctx); err != nil {
		t.Fatal(err)
	}
	if after := dump(); after != before {
		t.Errorf("rebuilt stats differ:\nbefore\n%s\nafter\n%s", before, after)
	}
}
