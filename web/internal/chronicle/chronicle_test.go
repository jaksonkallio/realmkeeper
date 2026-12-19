package chronicle

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"os"
	"reflect"
	"sort"
	"strings"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/labstack/echo/v5"

	"github.com/jaksonkallio/realmkeeper/web/internal/events"
	"github.com/jaksonkallio/realmkeeper/web/internal/ingest"
	"github.com/jaksonkallio/realmkeeper/web/internal/projection"
	"github.com/jaksonkallio/realmkeeper/web/internal/store"
)

func TestDeathEntry(t *testing.T) {
	at := time.Date(2026, 12, 10, 12, 0, 0, 0, time.UTC)
	death := func(killerUID, killerCode, source, typ string) events.PlayerDiedPayload {
		return events.PlayerDiedPayload{
			Occurrence: events.Occurrence{EventID: "e1", At: at}, PlayerUID: "alice",
			KillerPlayerUID: killerUID, KillerEntityCode: killerCode, DamageSource: source, DamageType: typ,
		}
	}
	tests := []struct {
		name                         string
		in                           events.PlayerDiedPayload
		kind, detail, subject, other string
	}{
		{"pvp", death("bob", "game:player", "Player", "PiercingAttack"), KindSlain, "", "", "bob"},
		{"own arrow is not pvp", death("alice", "game:player", "Fall", "Gravity"), KindDied, DeathFall, "", ""},
		{"creature", death("", "game:wolf-male", "Entity", "SlashingAttack"), KindDied, DeathCreature, "game:wolf-male", ""},
		{"drown", death("", "", "Drown", "Suffocation"), KindDied, DeathDrown, "", ""},
		{"kill command", death("", "", "Suicide", "Injury"), KindDied, DeathOwnHand, "", ""},
		{"fire", death("", "", "Block", "Fire"), KindDied, DeathFire, "", ""},
		{"hunger", death("", "", "Internal", "Hunger"), KindDied, DeathHunger, "", ""},
		{"poison", death("", "", "Internal", "Poison"), KindDied, DeathPoison, "", ""},
		{"other", death("", "", "Explosion", "BluntAttack"), KindDied, DeathOther, "Explosion", ""},
	}
	for _, tt := range tests {
		e := deathEntry(tt.in)
		if e.Kind != tt.kind || e.Detail != tt.detail || e.Subject != tt.subject || e.OtherPlayerUID != tt.other {
			t.Errorf("%s: got kind %q detail %q subject %q other %q", tt.name, e.Kind, e.Detail, e.Subject, e.OtherPlayerUID)
		}
		if e.Key != "death:e1" || e.PlayerUID != "alice" || !e.At.Equal(at) {
			t.Errorf("%s: lost the fact's identity: %+v", tt.name, e)
		}
	}
}

// --- Integration: projecting a real database ------------------------------------------------

// Runs against a real Postgres when REALMKEEPER_TEST_DATABASE_URL is set, like the store tests.
func openTestStore(t *testing.T) *store.Store {
	t.Helper()
	st, _ := openTestDB(t)
	return st
}

// openTestDB is openTestStore that also returns the connection string for the test's schema.
func openTestDB(t *testing.T) (*store.Store, string) {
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
	dsn := base + sep + "search_path=" + schema
	st, err := store.Open(ctx, dsn)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(st.Close)
	if err := st.Migrate(ctx); err != nil {
		t.Fatal(err)
	}
	return st, dsn
}

const world = "chronicle-world"

// testEvents builds events in the mod's wire shape.
type testEvents struct {
	list []string
	n    int // event ids must be unique across batches, or ingest drops repeats as retries
}

func (te *testEvents) add(typ string, at time.Time, player, data string) {
	te.n++
	n := te.n
	parts := []string{
		fmt.Sprintf(`"id":"ev%d"`, n), `"type":"` + typ + `"`, `"occurred_at":"` + at.UTC().Format(time.RFC3339) + `"`,
		`"position":{"x":512000,"y":120,"z":512000,"dimension":0}`, `"data":` + data,
	}
	if player != "" {
		parts = append(parts, `"player":{"uid":"`+player+`","name":"`+strings.ToUpper(player[:1])+player[1:]+`"}`)
	}
	te.list = append(te.list, "{"+strings.Join(parts, ",")+"}")
}

func (te *testEvents) post(t *testing.T, st *store.Store) {
	t.Helper()
	body := `{"schema_version":1,"server_id":"test","world_id":"` + world + `","mod_version":"0.1.0",` +
		`"sent_at":"2026-12-10T12:00:00Z","events":[` + strings.Join(te.list, ",") + `]}`
	e := echo.New()
	e.POST("/events", ingest.NewHandler(st, nil, nil, slog.New(slog.DiscardHandler)).PostEvents)
	rec := httptest.NewRecorder()
	req := httptest.NewRequest(http.MethodPost, "/events", strings.NewReader(body))
	req.Header.Set("Content-Type", "application/json")
	e.ServeHTTP(rec, req)
	if rec.Code != http.StatusOK {
		t.Fatalf("posting events: %d %s", rec.Code, rec.Body.String())
	}
	te.list = nil
}

func (te *testEvents) snapshot(at time.Time, player, groups string) {
	te.add("player_snapshot", at, player, `{"game_mode":"Survival","health":15,"max_health":15,"saturation":1200,"groups":`+groups+`}`)
}

func (te *testEvents) place(at time.Time, player string, n int) {
	for i := 0; i < n; i++ {
		te.add("block_placed", at, player, `{"block_code":"game:cobblestone-granite"}`)
	}
}

type entry struct {
	Key, Kind, Player, Other, Subject, Detail string
}

func chronicleOf(t *testing.T, st *store.Store) []entry {
	t.Helper()
	records, err := st.ListChronicle(context.Background(), world, nil, 1000)
	if err != nil {
		t.Fatal(err)
	}
	var out []entry
	for i := len(records) - 1; i >= 0; i-- { // oldest first reads like the story
		r := records[i]
		out = append(out, entry{r.Key, r.Kind, r.PlayerName, r.OtherName, r.Subject, r.Detail})
	}
	return out
}

// testFeed is the Chronicle as main runs it: the stats and chronicle projectors, and the judges.
type testFeed struct {
	runner *projection.Runner
	judges *judges
}

// newTestFeed makes a feed whose judges' clock reads now, with every projector's version checked
// as on startup.
func newTestFeed(t *testing.T, st *store.Store, mirror Mirror, now time.Time) *testFeed {
	t.Helper()
	log := slog.New(slog.DiscardHandler)
	defs := append([]projection.Def{store.StatsProjector(nil)}, Projectors(nil, mirror)...)
	r, err := projection.NewRunner(st.Events(), st.ProjectionStore(), st, log, defs...)
	if err != nil {
		t.Fatal(err)
	}
	if err := r.RebuildChanged(context.Background()); err != nil {
		t.Fatal(err)
	}
	return &testFeed{runner: r, judges: &judges{store: st, log: log, now: func() time.Time { return now }}}
}

// project does what running does over time: projects the log, has the judges judge the stats
// projected, and projects what they appended.
func (f *testFeed) project(t *testing.T) {
	t.Helper()
	ctx := context.Background()
	if err := f.runner.CatchUp(ctx); err != nil {
		t.Fatal(err)
	}
	// The world as the judges' loop would find it (its spawn, for Northerner and Southerner).
	w := store.World{WorldID: world}
	worlds, err := f.judges.store.ListWorlds(ctx)
	if err != nil {
		t.Fatal(err)
	}
	for _, x := range worlds {
		if x.WorldID == world {
			w = x
		}
	}
	if err := f.judges.judgeTitles(ctx, w); err != nil {
		t.Fatal(err)
	}
	if err := f.judges.judgePlaytime(ctx, world); err != nil {
		t.Fatal(err)
	}
	if err := f.runner.CatchUp(ctx); err != nil {
		t.Fatal(err)
	}
}

// rebuild truncates every projector and replays the log.
func (f *testFeed) rebuild(t *testing.T) {
	t.Helper()
	if err := f.runner.Rebuild(context.Background()); err != nil {
		t.Fatal(err)
	}
	f.project(t)
}

func TestProjectionTellsTheStoryAndRebuildsIdentically(t *testing.T) {
	st := openTestStore(t)
	base := time.Date(2026, 12, 10, 10, 0, 0, 0, time.UTC)
	at := func(m int) time.Time { return base.Add(time.Duration(m) * time.Minute) }
	const wayseekers = `[{"uid":7,"name":"Wayseekers","level":"owner","primary_color":"","secondary_color":"","crest":"","motto":""}]`
	const joinedWayseekers = `[{"uid":7,"name":"Wayseekers","level":"member","primary_color":"","secondary_color":"","crest":"","motto":""}]`

	var ev testEvents
	ev.add("server_start", at(0), "", `{"game_version":"1.22.7","world_name":"Test","default_spawn":{"x":512000,"y":120,"z":512000,"dimension":0}}`)
	// Alice arrives, founds the Wayseekers and is the first Builder.
	ev.add("player_first_join", at(1), "alice", `{}`)
	ev.snapshot(at(2), "alice", wayseekers)
	ev.place(at(3), "alice", 300)
	ev.post(t, st)
	// Bob arrives, joins, out-builds Alice, and is killed by a wolf and then by Alice.
	ev.add("player_first_join", at(21), "bob", `{}`)
	ev.snapshot(at(22), "bob", joinedWayseekers)
	ev.place(at(23), "bob", 350)
	ev.add("player_death", at(24), "bob", `{"damage_source":"Entity","damage_type":"SlashingAttack","pvp":false,"killer_entity_code":"game:wolf-male"}`)
	ev.add("player_death", at(25), "bob", `{"damage_source":"Player","damage_type":"SlashingAttack","pvp":true,"killer_entity_code":"game:player","killer_player":{"uid":"alice","name":"Alice"}}`)
	ev.post(t, st)
	// Alice takes Builder back within RivalryQuiet: the rivalry has been told, so it isn't again.
	ev.snapshot(at(41), "alice", wayseekers)
	ev.place(at(42), "alice", 100)
	ev.post(t, st)

	f := newTestFeed(t, st, nil, at(120))
	f.project(t)
	got := chronicleOf(t, st)

	cp := func(m int) string { return fmt.Sprint(at(m).Unix()) }
	// Several entries can share a moment, so check the story by key rather than by position.
	byKey := map[string]entry{}
	for _, e := range got {
		byKey[e.Key] = e
	}
	for _, w := range []entry{
		{Key: "world:begun", Kind: KindWorldBegun},
		{Key: "arrived:alice", Kind: KindArrived, Player: "Alice"},
		{Key: "arrived:bob", Kind: KindArrived, Player: "Bob"},
		{Key: "founded:7", Kind: KindFactionFounded, Player: "Alice"},
		{Key: "joined:7:bob", Kind: KindFactionJoined, Player: "Bob"},
		{Key: "accolade:builder:" + cp(10), Kind: KindAccoladeClaimed, Player: "Alice", Subject: "builder"},
		{Key: "accolade:builder:" + cp(30), Kind: KindAccoladeClaimed, Player: "Bob", Other: "Alice", Subject: "builder"},
		{Key: "accolade:ruthless:" + cp(30), Kind: KindAccoladeClaimed, Player: "Alice", Subject: "ruthless"},
	} {
		if g, ok := byKey[w.Key]; !ok {
			t.Errorf("missing %s; got %v", w.Key, got)
		} else if g != w {
			t.Errorf("%s: got %+v, want %+v", w.Key, g, w)
		}
	}
	if _, ok := byKey["accolade:builder:"+cp(50)]; ok {
		t.Errorf("Alice retaking Builder from Bob within RivalryQuiet was chronicled")
	}
	var deaths []entry
	for _, e := range got {
		if e.Kind == KindDied || e.Kind == KindSlain {
			deaths = append(deaths, entry{Kind: e.Kind, Player: e.Player, Other: e.Other, Subject: e.Subject, Detail: e.Detail})
		}
	}
	wantDeaths := []entry{
		{Kind: KindDied, Player: "Bob", Subject: "game:wolf-male", Detail: DeathCreature},
		{Kind: KindSlain, Player: "Bob", Other: "Alice"},
	}
	if !reflect.DeepEqual(deaths, wantDeaths) {
		t.Errorf("deaths: got %+v, want %+v", deaths, wantDeaths)
	}

	// The judge remembers the exchange the Chronicle left untold.
	holders, _, err := st.TitleJudging(context.Background(), world)
	if err != nil {
		t.Fatal(err)
	}
	if holders["builder"] != "alice" {
		t.Errorf("builder holder: got %q, want alice", holders["builder"])
	}

	// Projecting again finds nothing new.
	before := len(got)
	f.project(t)
	if n := len(chronicleOf(t, st)); n != before {
		t.Errorf("second projection: %d entries, want %d", n, before)
	}

	// Every projector truncated and replayed from the log, by a fresh feed (as after a restart),
	// comes out the same.
	newTestFeed(t, st, nil, at(120)).rebuild(t)
	if rebuilt := chronicleOf(t, st); !reflect.DeepEqual(rebuilt, got) {
		t.Errorf("rebuilt Chronicle differs:\n got %v\nwant %v", rebuilt, got)
	}
}

// The judge keeps no state in memory: after a restart, who held a title comes from what it stored.
func TestJudgeResumesFromTheLogAfterRestart(t *testing.T) {
	st := openTestStore(t)
	base := time.Date(2026, 12, 10, 10, 0, 0, 0, time.UTC)
	at := func(m int) time.Time { return base.Add(time.Duration(m) * time.Minute) }

	var ev testEvents
	ev.add("player_first_join", at(1), "alice", `{}`)
	ev.snapshot(at(2), "alice", `[]`)
	ev.place(at(3), "alice", 300)
	ev.post(t, st)
	newTestFeed(t, st, nil, at(15)).project(t) // the 10:10 checkpoint has settled

	ev.add("player_first_join", at(21), "bob", `{}`)
	ev.snapshot(at(22), "bob", `[]`)
	ev.place(at(23), "bob", 350)
	ev.post(t, st)
	newTestFeed(t, st, nil, at(60)).project(t)

	var found bool
	for _, e := range chronicleOf(t, st) {
		if e.Kind == KindAccoladeClaimed && e.Subject == "builder" && e.Player == "Bob" {
			found = true
			if e.Other != "Alice" {
				t.Errorf("Bob's Builder claim names previous holder %q, want Alice", e.Other)
			}
		}
	}
	if !found {
		t.Error("Bob's Builder claim wasn't chronicled after the restart")
	}
}

// Facts are chronicled in the order they were logged, not the order they happened, so one that
// arrives late is still told. And a fact, once logged, is never revised.
func TestLateFactsAreToldAndNeverRevised(t *testing.T) {
	st := openTestStore(t)
	base := time.Date(2026, 12, 10, 10, 0, 0, 0, time.UTC)
	at := func(m int) time.Time { return base.Add(time.Duration(m) * time.Minute) }

	var ev testEvents
	ev.add("player_death", at(30), "alice", `{"damage_source":"Fall","damage_type":"Gravity","pvp":false}`)
	ev.post(t, st)
	f := newTestFeed(t, st, nil, at(31))
	f.project(t)

	// A retried batch from earlier: an older death, and an older sighting of Alice.
	ev.add("player_death", at(10), "alice", `{"damage_source":"Drown","damage_type":"Suffocation","pvp":false}`)
	ev.snapshot(at(5), "alice", `[]`)
	ev.post(t, st)
	f.project(t)

	records, err := st.ListChronicle(context.Background(), world, nil, 100)
	if err != nil {
		t.Fatal(err)
	}
	var deaths []string
	for _, r := range records {
		switch r.Kind {
		case KindDied:
			deaths = append(deaths, r.Detail)
		case KindArrived:
			if !r.At.Equal(at(30)) {
				t.Errorf("Alice's arrival moved to %v; the first one logged (%v) should stand", r.At, at(30))
			}
		}
	}
	if want := []string{DeathFall, DeathDrown}; !reflect.DeepEqual(deaths, want) { // newest first
		t.Errorf("deaths: got %v, want %v", deaths, want)
	}
}

type recordingMirror struct{ keys []string }

func (m *recordingMirror) ChronicleAdded(_ string, keys []string) { m.keys = append(m.keys, keys...) }

// The mirror (webhooks) hears of each entry once, after it's committed. (What's news is the
// mirror's call: webhook.Sender drops anything older than its Freshness.)
func TestMirrorHearsEachCommittedEntryOnce(t *testing.T) {
	st := openTestStore(t)
	base := time.Date(2026, 12, 10, 10, 0, 0, 0, time.UTC)

	var ev testEvents
	ev.add("player_death", base, "alice", `{"damage_source":"Fall","damage_type":"Gravity","pvp":false}`)
	ev.post(t, st)

	mirror := &recordingMirror{}
	f := newTestFeed(t, st, mirror, base)
	f.project(t)
	f.project(t)
	var want []string
	for _, e := range chronicleOf(t, st) {
		want = append(want, e.Key)
	}
	sort.Strings(want)
	sort.Strings(mirror.keys)
	if !reflect.DeepEqual(mirror.keys, want) {
		t.Errorf("mirror got %v, want each entry once: %v", mirror.keys, want)
	}
}

// Bumping one projector's version rebuilds its entries, and only its entries.
func TestVersionChangeRebuildsOnlyThatProjector(t *testing.T) {
	st, dsn := openTestDB(t)
	ctx := context.Background()
	base := time.Date(2026, 12, 10, 10, 0, 0, 0, time.UTC)

	var ev testEvents
	ev.add("player_death", base, "alice", `{"damage_source":"Fall","damage_type":"Gravity","pvp":false}`)
	ev.post(t, st)
	newTestFeed(t, st, nil, base).project(t)
	want := chronicleOf(t, st)

	// Entries no current logic would derive: a stale death, and a stale arrival.
	stale := []store.ChronicleEntry{
		{Key: "death:stale", Kind: KindDied, At: base, PlayerUID: "alice"},
		{Key: "arrived:stale", Kind: KindArrived, At: base, PlayerUID: "alice"},
	}
	conn, err := pgx.Connect(ctx, dsn)
	if err != nil {
		t.Fatal(err)
	}
	defer conn.Close(ctx)
	err = pgx.BeginFunc(ctx, conn, func(tx pgx.Tx) error {
		_, err := store.NewChronicleTx(tx).Add(ctx, world, stale)
		return err
	})
	if err != nil {
		t.Fatal(err)
	}
	if err := st.SetProjectorVersion(ctx, "chronicle-deaths", 0); err != nil {
		t.Fatal(err)
	}
	newTestFeed(t, st, nil, base).project(t)

	got := map[string]bool{}
	for _, e := range chronicleOf(t, st) {
		got[e.Key] = true
	}
	if got["death:stale"] {
		t.Error("the deaths projector's version changed, but its stale entry survived")
	}
	if !got["arrived:stale"] {
		t.Error("only the deaths projector was rebuilt, but the arrivals projector's entry is gone")
	}
	if len(got) != len(want)+1 {
		t.Errorf("got %v, want %v plus arrived:stale", got, want)
	}
}

// Milestones: blocks placed are totalled by the projector from the log, and told at the minute a
// threshold was crossed; hours played are judged from snapshots and appended to the log.
func TestMilestones(t *testing.T) {
	saved := store.Milestones
	store.Milestones = store.MilestoneThresholds{Hours: []int64{1}, BlocksPlaced: []int64{4, 10}}
	t.Cleanup(func() { store.Milestones = saved })

	st := openTestStore(t)
	base := time.Date(2026, 12, 10, 10, 0, 0, 0, time.UTC)
	at := func(m int) time.Time { return base.Add(time.Duration(m) * time.Minute) }

	var ev testEvents
	ev.place(at(0), "alice", 3)
	ev.place(at(1), "alice", 3) // crosses 4 in the 10:01 minute
	ev.post(t, st)
	ev.place(at(5), "alice", 4) // reaches 10 exactly, in the next batch
	for m := range 60 {         // an hour of snapshots: the hour completes at 10:59
		ev.snapshot(at(m), "alice", `[]`)
	}
	ev.post(t, st)

	f := newTestFeed(t, st, nil, at(120))
	f.project(t)
	records, err := st.ListChronicle(context.Background(), world, nil, 100)
	if err != nil {
		t.Fatal(err)
	}
	got := map[string]time.Time{}
	for _, r := range records {
		if r.Kind == KindMilestone {
			got[r.Key] = r.At.UTC()
		}
	}
	want := map[string]time.Time{"placed:alice:4": at(1), "placed:alice:10": at(5), "hours:alice:1": at(59)}
	if !reflect.DeepEqual(got, want) {
		t.Errorf("milestones: got %v, want %v", got, want)
	}

	// Judging again appends nothing more, and a rebuild tells the same milestones.
	f.project(t)
	f.rebuild(t)
	n := 0
	for _, e := range chronicleOf(t, st) {
		if e.Kind == KindMilestone {
			n++
		}
	}
	if n != len(want) {
		t.Errorf("after rejudging and rebuilding: %d milestones, want %d", n, len(want))
	}
}

// Titles are judged from the stats projection, so not while it's behind the log: a checkpoint
// judged against partial counts would never be judged again.
func TestTitleJudgeWaitsForTheStatsProjection(t *testing.T) {
	st := openTestStore(t)
	ctx := context.Background()
	base := time.Date(2026, 12, 10, 10, 0, 0, 0, time.UTC)
	at := func(m int) time.Time { return base.Add(time.Duration(m) * time.Minute) }

	var ev testEvents
	ev.add("player_first_join", at(1), "alice", `{}`)
	ev.snapshot(at(2), "alice", `[]`)
	ev.place(at(3), "alice", 5)
	ev.post(t, st)
	f := newTestFeed(t, st, nil, at(15))

	caughtUp := func() bool {
		t.Helper()
		ok, err := st.StatsCaughtUp(ctx)
		if err != nil {
			t.Fatal(err)
		}
		return ok
	}
	judged := func() bool {
		t.Helper()
		_, through, err := st.TitleJudging(ctx, world)
		if err != nil {
			t.Fatal(err)
		}
		return through != nil
	}

	if caughtUp() {
		t.Fatal("stats count as caught up before the projector has run")
	}
	f.judges.judgeAll(ctx)
	if judged() {
		t.Fatal("titles were judged before the stats were projected")
	}

	if err := f.runner.CatchUp(ctx); err != nil {
		t.Fatal(err)
	}
	if !caughtUp() {
		t.Fatal("stats don't count as caught up after catching up")
	}
	ev.place(at(4), "alice", 1)
	ev.post(t, st)
	if caughtUp() {
		t.Fatal("stats count as caught up with a batch not projected")
	}
	if err := f.runner.CatchUp(ctx); err != nil {
		t.Fatal(err)
	}
	f.judges.judgeAll(ctx)
	if !judged() {
		t.Fatal("titles weren't judged once the stats caught up")
	}
}

// Two instances judging the same world can't both record a checkpoint, so neither can append a
// decision twice or wind the checkpoint back.
func TestTitleCheckpointIsRecordedOnce(t *testing.T) {
	st := openTestStore(t)
	ctx := context.Background()
	base := time.Date(2026, 12, 10, 10, 0, 0, 0, time.UTC)
	cp1, cp2 := base.Add(10*time.Minute), base.Add(20*time.Minute)

	var ev testEvents
	ev.add("player_first_join", base, "alice", `{}`)
	ev.post(t, st)
	builder := []events.TitleChangedPayload{{Accolade: "builder", PlayerUID: "alice", At: cp1, Value: 5}}
	slayer := []events.TitleChangedPayload{{Accolade: "slayer", PlayerUID: "alice", At: cp2, Value: 1}}

	record := func(prev *time.Time, at time.Time, holders map[string]string, changes []events.TitleChangedPayload) error {
		return st.RecordTitleCheckpoint(ctx, world, prev, at, holders, changes)
	}
	if err := record(nil, cp1, map[string]string{"builder": "alice"}, builder); err != nil {
		t.Fatal(err)
	}
	if err := record(nil, cp1, map[string]string{"builder": "alice"}, builder); !errors.Is(err, store.ErrTitleJudgingMoved) {
		t.Fatalf("recording the first checkpoint again: %v, want ErrTitleJudgingMoved", err)
	}
	if err := record(&cp1, cp2, map[string]string{"builder": "alice", "slayer": "alice"}, slayer); err != nil {
		t.Fatal(err)
	}
	if err := record(&cp1, cp2, map[string]string{"builder": "alice", "slayer": "alice"}, slayer); !errors.Is(err, store.ErrTitleJudgingMoved) {
		t.Fatalf("recording from a stale checkpoint: %v, want ErrTitleJudgingMoved", err)
	}
	if err := record(nil, cp1, map[string]string{}, nil); !errors.Is(err, store.ErrTitleJudgingMoved) {
		t.Fatalf("winding the checkpoint back: %v, want ErrTitleJudgingMoved", err)
	}

	if _, through, err := st.TitleJudging(ctx, world); err != nil || through == nil || !through.Equal(cp2) {
		t.Fatalf("judged through %v (%v), want %v", through, err, cp2)
	}
	if err := newTestFeed(t, st, nil, base).runner.CatchUp(ctx); err != nil {
		t.Fatal(err)
	}
	var claims []string
	for _, e := range chronicleOf(t, st) {
		if e.Kind == KindAccoladeClaimed {
			claims = append(claims, e.Subject)
		}
	}
	if want := []string{"builder", "slayer"}; !reflect.DeepEqual(claims, want) {
		t.Errorf("claims chronicled: %v, want %v", claims, want)
	}
}

// A player who reported nothing but snapshots (online since before the mod was installed) arrives
// with the first event that names them, even when that's a judge's.
func TestArrivalFromAJudgedEvent(t *testing.T) {
	saved := store.Milestones
	store.Milestones = store.MilestoneThresholds{Hours: []int64{1}}
	t.Cleanup(func() { store.Milestones = saved })

	st := openTestStore(t)
	base := time.Date(2026, 12, 10, 10, 0, 0, 0, time.UTC)
	at := func(m int) time.Time { return base.Add(time.Duration(m) * time.Minute) }

	var ev testEvents
	for m := range 60 {
		ev.snapshot(at(m), "carol", `[]`)
	}
	ev.post(t, st)
	newTestFeed(t, st, nil, at(120)).project(t)

	got := map[string]bool{}
	for _, e := range chronicleOf(t, st) {
		got[e.Key] = true
	}
	for _, key := range []string{"world:begun", "arrived:carol", "hours:carol:1"} {
		if !got[key] {
			t.Errorf("no %s entry; chronicle: %v", key, chronicleOf(t, st))
		}
	}
}
