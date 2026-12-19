package site

import (
	"bufio"
	"context"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/labstack/echo/v5"

	"github.com/jaksonkallio/realmkeeper/web/internal/accolades"
	"github.com/jaksonkallio/realmkeeper/web/internal/ingest"
	"github.com/jaksonkallio/realmkeeper/web/internal/live"
	"github.com/jaksonkallio/realmkeeper/web/internal/store"
)

var now = time.Date(2026, 12, 10, 15, 30, 0, 0, time.UTC)

func ptr[T any](v T) *T { return &v }

func TestIsOnline(t *testing.T) {
	for name, tc := range map[string]struct {
		p    store.PlayerSummary
		want bool
	}{
		"recent snapshot":        {store.PlayerSummary{LastSnapshotAt: ptr(now.Add(-8 * time.Second))}, true},
		"stale snapshot":         {store.PlayerSummary{LastSnapshotAt: ptr(now.Add(-2 * time.Minute))}, false},
		"never seen":             {store.PlayerSummary{}, false},
		"left after last sample": {store.PlayerSummary{LastSnapshotAt: ptr(now.Add(-6 * time.Second)), LastLeaveAt: ptr(now.Add(-2 * time.Second))}, false},
		"rejoined after leaving": {store.PlayerSummary{LastLeaveAt: ptr(now.Add(-time.Minute)), LastJoinAt: ptr(now.Add(-3 * time.Second))}, true},
		// A crash sends no leave: the player must still drop offline once snapshots stop.
		"crashed, no leave": {store.PlayerSummary{LastJoinAt: ptr(now.Add(-time.Hour)), LastSnapshotAt: ptr(now.Add(-time.Minute))}, false},
	} {
		if got := isOnline(tc.p, now); got != tc.want {
			t.Errorf("%s: online = %v, want %v", name, got, tc.want)
		}
	}
}

func TestFormatting(t *testing.T) {
	for in, want := range map[int]string{0: "0m", 45: "45m", 192: "3h 12m", 3120: "2d 4h"} {
		if got := formatMinutes(in); got != want {
			t.Errorf("formatMinutes(%d) = %q, want %q", in, got, want)
		}
	}
	for in, want := range map[int]string{0: "0h", 59: "0h", 60: "1h", 1439: "23h", 3120: "52h", 61_000: "1,016h"} {
		if got := formatHours(in); got != want {
			t.Errorf("formatHours(%d) = %q, want %q", in, got, want)
		}
	}
	for in, want := range map[int64]string{0: "0", 999: "999", 1000: "1,000", 1234567: "1,234,567", -4500: "-4,500"} {
		if got := formatCount(in); got != want {
			t.Errorf("formatCount(%d) = %q, want %q", in, got, want)
		}
	}
	if got := prettyCode("game:fox-red-adult-female"); got != "Fox red adult female" {
		t.Errorf("prettyCode = %q", got)
	}
	if got := deathCause(store.DeathRecord{KillerEntityCode: "game:wolf-male"}); got != "Slain by wolf male" {
		t.Errorf("deathCause = %q", got)
	}
	if got := deathCause(store.DeathRecord{DamageSource: "Fall", DamageType: "Gravity"}); got != "Fell to their death" {
		t.Errorf("deathCause = %q", got)
	}
	// The stream URL sits in a single-quoted Datastar expression; a quote must not get through.
	if got := streamURL("worlds", "w1", "live", "players", "o'neil"); strings.Contains(got, "'") {
		t.Errorf("streamURL leaked a quote: %q", got)
	}
}

func TestLineChartBreaksAtGaps(t *testing.T) {
	r := findRange("6h")
	pt := func(minsAgo int, v float64) store.SeriesPoint {
		return store.SeriesPoint{At: now.Add(-time.Duration(minsAgo) * time.Minute), Health: ptr(v)}
	}
	series := []store.SeriesPoint{pt(120, 15), pt(119, 14), pt(118, 13), pt(30, 10), pt(29, 9)} // offline in between
	c := buildLineChart(series, func(p store.SeriesPoint) *float64 { return p.Health }, now, r, 15, time.UTC)
	if c.Empty {
		t.Fatal("chart unexpectedly empty")
	}
	if n := strings.Count(c.Line, "M"); n != 2 {
		t.Errorf("line has %d segments, want 2 (broken across the offline gap): %s", n, c.Line)
	}
	if len(c.XTicks) != 6 {
		t.Errorf("6h range has %d hourly ticks, want 6", len(c.XTicks))
	}
	if hour := buildLineChart(series, func(p store.SeriesPoint) *float64 { return p.Health }, now, findRange("1h"), 15, time.UTC); len(hour.XTicks) != 7 {
		t.Errorf("1h range has %d ten-minute ticks, want 7 (14:30 through 15:30, both ends on the mark)", len(hour.XTicks))
	}
	if empty := buildLineChart(nil, func(p store.SeriesPoint) *float64 { return p.Health }, now, r, 15, time.UTC); !empty.Empty {
		t.Error("chart with no samples should be empty")
	}
}

func TestHeatmap(t *testing.T) {
	worldStart := now.Add(-3 * 24 * time.Hour)
	first, weeks := heatmapStart(now, worldStart, time.UTC)
	if weeks != heatMinWeek {
		t.Errorf("a 3-day-old world shows %d weeks, want the minimum %d", weeks, heatMinWeek)
	}
	if first.Weekday() != time.Sunday {
		t.Errorf("heatmap starts on %s, want Sunday", first.Weekday())
	}
	today := time.Date(2026, 12, 10, 0, 0, 0, 0, time.UTC)
	hm := buildHeatmap([]store.HourMinutes{
		{Hour: today.Add(9 * time.Hour), Minutes: 60},
		{Hour: today.Add(10 * time.Hour), Minutes: 60}, // same day: 120 minutes in total
		{Hour: today.Add(-24 * time.Hour), Minutes: 10},
	}, first, weeks, now, time.UTC)
	if hm.TotalMinutes != 130 {
		t.Errorf("total = %d, want 130", hm.TotalMinutes)
	}
	levels := map[string]int{}
	for _, c := range hm.Cells {
		levels[c.Title] = c.Level
	}
	if lv := levels["Thu, Dec 10: 2h 0m in the realm"]; lv != 3 {
		t.Errorf("today's level = %d, want 3 (120 minutes)", lv)
	}
	if lv := levels["Wed, Dec 9: 10m in the realm"]; lv != 1 {
		t.Errorf("yesterday's level = %d, want 1", lv)
	}
	// No cells for days after today (Friday, Saturday of this week).
	if want := (weeks-1)*7 + int(now.Weekday()) + 1; len(hm.Cells) != want {
		t.Errorf("%d cells, want %d", len(hm.Cells), want)
	}
}

// fakeStore serves canned data.
type fakeStore struct {
	worlds    []store.World
	players   []store.PlayerSummary
	members   []store.GroupMember
	metrics   []store.PlayerMetrics
	chronicle []store.ChronicleRecord
	realm     *store.RealmSchedule
}

func (f *fakeStore) GetRealmSchedule(context.Context, string) (store.RealmSchedule, bool, error) {
	if f.realm == nil {
		return store.RealmSchedule{}, false, nil
	}
	return *f.realm, true, nil
}

// ListChronicle pages through f.chronicle, which is newest first like the real thing.
func (f *fakeStore) ListChronicle(_ context.Context, _ string, before *store.ChronicleCursor, limit int) ([]store.ChronicleRecord, error) {
	out := f.chronicle
	if before != nil {
		for i, r := range out {
			if r.Key == before.Key && r.At.Equal(before.At) {
				out = out[i+1:]
				break
			}
		}
	}
	return out[:min(limit, len(out))], nil
}

func (f *fakeStore) AccoladeMetrics(context.Context, string, store.MetricsQuery) ([]store.PlayerMetrics, error) {
	return f.metrics, nil
}

func (f *fakeStore) ListGroupMembers(context.Context, string) ([]store.GroupMember, error) {
	return f.members, nil
}

func (f *fakeStore) ListWorlds(context.Context) ([]store.World, error) { return f.worlds, nil }
func (f *fakeStore) GetWorld(_ context.Context, id string) (store.World, error) {
	for _, w := range f.worlds {
		if w.WorldID == id {
			return w, nil
		}
	}
	return store.World{}, store.ErrNotFound
}
func (f *fakeStore) ListPlayerSummaries(context.Context, string) ([]store.PlayerSummary, error) {
	return f.players, nil
}
func (f *fakeStore) PlayerSummaryByName(_ context.Context, _, name string) (store.PlayerSummary, error) {
	for _, p := range f.players {
		if strings.EqualFold(p.Name, name) {
			return p, nil
		}
	}
	return store.PlayerSummary{}, store.ErrNotFound
}
func (f *fakeStore) PlayerSeries(context.Context, string, string, time.Time) ([]store.SeriesPoint, error) {
	return []store.SeriesPoint{{At: now.Add(-time.Minute), Health: ptr(12.0), MaxHealth: ptr(15.0), Saturation: ptr(900.0)}}, nil
}
func (f *fakeStore) PlayerHourlyMinutes(context.Context, string, string, time.Time) ([]store.HourMinutes, error) {
	return []store.HourMinutes{{Hour: now.Truncate(time.Hour), Minutes: 30}}, nil
}
func (f *fakeStore) PlayerTopSubjects(_ context.Context, _, _, action string, _ int) ([]store.SubjectCount, error) {
	if action == "creature_killed" {
		return []store.SubjectCount{{Subject: "game:fox-red-adult-female", Count: 3}}, nil
	}
	return nil, nil
}
func (f *fakeStore) PlayerRecentDeaths(context.Context, string, string, int) ([]store.DeathRecord, error) {
	return []store.DeathRecord{{At: now.Add(-time.Hour), DamageSource: "Entity", KillerEntityCode: "game:fox-red-adult-female"}}, nil
}

func newTestSite(t *testing.T) (*Site, *echo.Echo, *live.Hub, *fakeStore) {
	t.Helper()
	fs := &fakeStore{
		worlds: []store.World{
			{WorldID: "w-jan", ServerID: "srv", Label: "January 2027", GameVersion: "1.22.7", FirstSeenAt: now.Add(-24 * time.Hour), LastSeenAt: now, PlayerCount: 1},
			{WorldID: "w-dec", ServerID: "srv", WorldName: "A new world", FirstSeenAt: now.Add(-40 * 24 * time.Hour), LastSeenAt: now.Add(-30 * 24 * time.Hour)},
		},
		players: []store.PlayerSummary{
			{UID: "u1", Name: "Alice", FirstSeenAt: now.Add(-time.Hour), LastSeenAt: now, OnlineMinutes: 75,
				LastSnapshotAt: ptr(now.Add(-5 * time.Second)), Health: ptr(12.0), MaxHealth: ptr(15.0), Saturation: ptr(900.0),
				LastX: ptr(512100.0), LastZ: ptr(511900.0), LastDimension: ptr(0),
				BlocksBroken: 1234, CreaturesKilled: 3},
			{UID: "u2", Name: "Bob", FirstSeenAt: now.Add(-2 * time.Hour), LastSeenAt: now.Add(-90 * time.Minute), OnlineMinutes: 20,
				LastSnapshotAt: ptr(now.Add(-90 * time.Minute)), Health: ptr(5.0), MaxHealth: ptr(15.0), Saturation: ptr(300.0)}, // offline, with last-known vitals
		},
	}
	fs.members = []store.GroupMember{{GroupUID: 7, GroupName: "The Iron Pact", PlayerUID: "u1", Level: "owner",
		PrimaryColor: "gules", SecondaryColor: "or", Crest: "swords", Motto: "Steel before silver"}} // Bob is a wanderer
	// Alice holds Builder and Devoted (Builder shows, being defined first); Bob holds Ruthless and
	// is runner-up for Builder.
	fs.metrics = []store.PlayerMetrics{
		{UID: "u1", Name: "Alice", FirstSeenAt: now.Add(-time.Hour), BlocksPlaced: 1234, MinutesPlayed: 75},
		{UID: "u2", Name: "Bob", FirstSeenAt: now.Add(-2 * time.Hour), BlocksBroken: 310, PvPKills: 1, MinutesPlayed: 20},
	}
	hub := live.NewHub()
	s, err := New(fs, hub, nil, slog.New(slog.DiscardHandler), time.UTC, make(chan struct{}))
	if err != nil {
		t.Fatal(err)
	}
	s.now = func() time.Time { return now }
	e := echo.New()
	s.Register(e)
	return s, e, hub, fs
}

func get(e *echo.Echo, path string) *httptest.ResponseRecorder {
	rec := httptest.NewRecorder()
	e.ServeHTTP(rec, httptest.NewRequest(http.MethodGet, path, nil))
	return rec
}

func TestPages(t *testing.T) {
	_, e, _, _ := newTestSite(t)
	for _, tc := range []struct {
		path string
		code int
		want []string
	}{
		{"/", 200, []string{"Current realm", "January 2027", "Realms of old", "A new world", `/worlds/w-jan/players`, "1 adventurer · Vintage Story 1.22.7 · last stirred"}},
		{"/worlds/w-jan/players", 200, []string{
			"2 adventurers for this realm, 1 online now", `href="/worlds/w-jan/players/Alice"`, `title="Time played: 1h 15m">1h</span>`, "Seen 1h ago",
			`style="--faction-field: #9b2d20; --faction-charge: #b8902f"`, `class="faction styled"`, "“Steel before silver”", `class="shield"`, "The Iron Pact</h2>", `class="wanderers"`, `class="wanderer"`, "Sworn to no faction", `title="Faction leader"`, "1</span> of 1 online",
			`data-init="@get('/worlds/w-jan/live/players', {retry: 'always'`, `id="players-live"`, `class="gauge health"`, "height: 80.0%", `title="Satiety 900 / 1500"`,
		}},
		{"/worlds/w-jan/players/alice", 200, []string{
			"<h1>Alice</h1>", "Online", "Leader of <strong class=\"faction-name\">", `class="shield"`, "Fox red adult female", "Slain by fox red adult female",
			`class="chart"`, `class="heatmap"`, `id="player-live"`, `id="player-vitals-now"`, "12 / 15", `aria-current="page">1h</a>`, "<h2>Vitals</h2>",
		}},
		{"/worlds/w-jan/players/alice?range=24h", 200, []string{`aria-current="page">24h</a>`}},
		{"/worlds/w-jan/players/alice?range=30d", 200, []string{`aria-current="page">1h</a>`}}, // retired range falls back to the default
		{"/worlds/nope/players", 404, []string{"No such realm"}},
		{"/worlds/w-jan/players/nobody", 404, []string{"No such adventurer"}},
		{"/worlds/w-jan", 302, nil},
	} {
		rec := get(e, tc.path)
		if rec.Code != tc.code {
			t.Errorf("%s: status %d, want %d", tc.path, rec.Code, tc.code)
			continue
		}
		// Players don't care which server hosted a realm.
		if strings.Contains(rec.Body.String(), "Server srv") {
			t.Errorf("%s: shows the server id", tc.path)
		}
		// html/template writes ZgotmplZ where it refused an unsafe value (e.g. CSS it didn't trust).
		if strings.Contains(rec.Body.String(), "ZgotmplZ") {
			t.Errorf("%s: template rejected a value (ZgotmplZ)", tc.path)
		}
		for _, w := range tc.want {
			if !strings.Contains(rec.Body.String(), w) {
				t.Errorf("%s: missing %q", tc.path, w)
			}
		}
	}
}

func TestStaticAssetsAreVersioned(t *testing.T) {
	s, e, _, _ := newTestSite(t)
	url := s.assets["datastar.js"]
	if !strings.Contains(url, "?v=") {
		t.Fatalf("datastar.js URL not versioned: %q", url)
	}
	rec := get(e, url)
	if rec.Code != 200 || !strings.Contains(rec.Body.String(), "Datastar v1.0.5") {
		t.Fatalf("serving %s: %d", url, rec.Code)
	}
	if cc := rec.Header().Get("Cache-Control"); !strings.Contains(cc, "immutable") {
		t.Errorf("versioned asset Cache-Control = %q", cc)
	}
}

// TestPlayersStream opens the live endpoint and checks it sends the fragment at once, then again
// after an ingest notification.
func TestPlayersStream(t *testing.T) {
	_, e, hub, fs := newTestSite(t)
	srv := httptest.NewServer(e)
	defer srv.Close()

	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()
	req, _ := http.NewRequestWithContext(ctx, http.MethodGet, srv.URL+"/worlds/w-jan/live/players", nil)
	resp, err := http.DefaultClient.Do(req)
	if err != nil {
		t.Fatal(err)
	}
	defer resp.Body.Close()
	if ct := resp.Header.Get("Content-Type"); ct != "text/event-stream" {
		t.Fatalf("content type %q", ct)
	}
	events := readEvents(resp)

	first := <-events
	if !strings.Contains(first, "event: datastar-patch-elements") || !strings.Contains(first, `id="players-live"`) || !strings.Contains(first, "Alice") {
		t.Fatalf("first event missing the fragment:\n%s", first)
	}

	// A new player appears; the stream should push an updated roster.
	fs.players = append(fs.players, store.PlayerSummary{UID: "u3", Name: "Carol", FirstSeenAt: now, LastSeenAt: now, LastSnapshotAt: ptr(now)})
	hub.PlayersChanged("w-jan", []string{"u3"})
	select {
	case ev := <-events:
		if !strings.Contains(ev, "Carol") || !strings.Contains(ev, "2 online") {
			t.Errorf("update missing Carol:\n%s", ev)
		}
	case <-ctx.Done():
		t.Fatal("no update after PlayersChanged")
	}
}

// TestPlayerStream checks the player stream patches both live regions: the header and tiles, and
// the current vitals inside the (otherwise static) Vitals panel.
func TestPlayerStream(t *testing.T) {
	_, e, _, _ := newTestSite(t)
	srv := httptest.NewServer(e)
	defer srv.Close()

	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()
	req, _ := http.NewRequestWithContext(ctx, http.MethodGet, srv.URL+"/worlds/w-jan/live/players/alice", nil)
	resp, err := http.DefaultClient.Do(req)
	if err != nil {
		t.Fatal(err)
	}
	defer resp.Body.Close()
	first := <-readEvents(resp)
	for _, want := range []string{`id="player-live"`, `id="player-vitals-now"`, "12 / 15"} {
		if !strings.Contains(first, want) {
			t.Errorf("player stream missing %q:\n%s", want, first)
		}
	}
}

// readEvents splits an SSE body into events (separated by blank lines).
func readEvents(resp *http.Response) <-chan string {
	out := make(chan string)
	go func() {
		defer close(out)
		sc := bufio.NewScanner(resp.Body)
		sc.Buffer(make([]byte, 1<<20), 1<<20)
		var b strings.Builder
		for sc.Scan() {
			if sc.Text() == "" {
				if b.Len() > 0 {
					out <- b.String()
					b.Reset()
				}
				continue
			}
			b.WriteString(sc.Text() + "\n")
		}
	}()
	return out
}

func TestBuildFactions(t *testing.T) {
	pv := func(uid string, online bool, minutes int) playerView {
		return playerView{PlayerSummary: store.PlayerSummary{UID: uid, Name: uid, OnlineMinutes: minutes}, Online: online}
	}
	players := []playerView{
		pv("ann", false, 500), // Pact member, offline but most played
		pv("bo", true, 10),    // Pact member, online
		pv("cy", false, 5),    // Pact leader, offline: still listed first
		pv("di", true, 50),    // Traders member, also in the Pact
		pv("ed", false, 1),    // no faction
	}
	members := []store.GroupMember{
		{GroupUID: 1, GroupName: "The Iron Pact", PlayerUID: "ann", Level: "member"},
		{GroupUID: 1, GroupName: "The Iron Pact", PlayerUID: "bo", Level: "member"},
		{GroupUID: 1, GroupName: "The Iron Pact", PlayerUID: "cy", Level: "owner"},
		{GroupUID: 1, GroupName: "The Iron Pact", PlayerUID: "di", Level: "op"},
		{GroupUID: 2, GroupName: "Saltmarsh Traders", PlayerUID: "di", Level: "member"},
		{GroupUID: 3, GroupName: "Ghost Guild", PlayerUID: "departed", Level: "owner"}, // not a known player
	}
	fs, wanderers := buildFactions(players, members)

	var names []string
	for _, f := range fs {
		names = append(names, f.Name)
	}
	// Pact has 2 online, Traders 1; wanderers are not a faction; a group with no known players is dropped.
	if got := strings.Join(names, ","); got != "The Iron Pact,Saltmarsh Traders" {
		t.Fatalf("factions = %s", got)
	}
	var order []string
	for _, m := range fs[0].Members {
		order = append(order, m.UID)
	}
	// Leader, then officer, then members with online first, then by play time.
	if got := strings.Join(order, ","); got != "cy,di,bo,ann" {
		t.Errorf("Pact order = %s, want cy,di,bo,ann", got)
	}
	if fs[0].Online != 2 || fs[1].Online != 1 {
		t.Errorf("online counts = %d, %d", fs[0].Online, fs[1].Online)
	}
	if len(wanderers.Players) != 1 || wanderers.Players[0].UID != "ed" || wanderers.Online != 0 {
		t.Errorf("wanderers = %+v", wanderers)
	}
}

func TestResolveHeraldry(t *testing.T) {
	h := resolveHeraldry(store.GroupMember{PrimaryColor: "gules", SecondaryColor: "or", Crest: "swords", Motto: "Steel before silver"})
	if h.Field != "#9b2d20" || h.Charge != "#b8902f" || h.Glyph != "⚔\uFE0E" || !h.HasShield() {
		t.Errorf("full heraldry = %+v", h)
	}
	if got := string(h.Style()); got != "--faction-field: #9b2d20; --faction-charge: #b8902f" {
		t.Errorf("Style = %q", got)
	}
	// Colours only count as a pair, and unknown names are dropped rather than trusted.
	if h := resolveHeraldry(store.GroupMember{PrimaryColor: "gules", SecondaryColor: "#ff00ff", Crest: "dragon"}); h.HasShield() || h.Style() != "" {
		t.Errorf("unknown names leaked through: %+v", h)
	}
	if h := resolveHeraldry(store.GroupMember{Crest: "anchor"}); !h.HasShield() || h.Field != "" {
		t.Errorf("crest-only = %+v", h)
	}
}

// Offline players' last-known vitals are hidden in the lists; only online players show gauges.
func TestListVitalsOnlyForOnlinePlayers(t *testing.T) {
	_, e, _, _ := newTestSite(t)
	body := get(e, "/worlds/w-jan/players").Body.String()
	if n := strings.Count(body, `class="gauge health"`); n != 1 {
		t.Errorf("%d health gauges, want 1 (Alice online; Bob offline)", n)
	}
	if strings.Contains(body, "Health 5 / 15") {
		t.Error("offline Bob's vitals are shown")
	}
}

func TestAccolades(t *testing.T) {
	_, e, _, _ := newTestSite(t)

	page := get(e, "/worlds/w-jan/accolades")
	if page.Code != http.StatusOK {
		t.Fatalf("accolades page: %d", page.Code)
	}
	body := page.Body.String()
	for _, want := range []string{
		`id="accolades-live"`, `data-init="@get('/worlds/w-jan/live/accolades'`,
		"<h2>Builder</h2>", "1,234 blocks", `<span class="sr-only">Runner-up: </span><a href="/worlds/w-jan/players/Bob">Bob</a> · <span class="num">310 blocks</span>`,
		"<h2>Ruthless</h2>", "1 adventurer</span>", // singular unit
		"<h2>Hunter</h2>", "Unclaimed", "Needs at least 5 animals", // and what it takes
		"<h2>Devoted</h2>", "1h</span>",
		`aria-current="page">Accolades</a>`, // world nav
	} {
		if !strings.Contains(body, want) {
			t.Errorf("accolades page missing %q", want)
		}
	}

	// In the faction list, Alice shows her most prominent title only; Bob his.
	list := get(e, "/worlds/w-jan/players").Body.String()
	if !strings.Contains(list, `</svg>Builder</span>`) || strings.Contains(list, "</svg>Devoted</span>") {
		t.Error("list should show Alice's Builder badge and not her lesser Devoted")
	}
	if !strings.Contains(list, `>Ruthless</span>`) {
		t.Error("list should show Bob's Ruthless badge")
	}
	// Alice is online, so the tab counts her.
	if !strings.Contains(list, `aria-current="page">Adventurers <span class="tab-note" title="1 online now">1</span></a>`) {
		t.Error("players page should mark Adventurers in the world nav, with 1 online")
	}

	// A player's own page lists every title they hold.
	own := get(e, "/worlds/w-jan/players/alice").Body.String()
	if !strings.Contains(own, `class="accolades-held"`) || !strings.Contains(own, ">Builder</a>") || !strings.Contains(own, ">Devoted</a>") {
		t.Error("player page should list Builder and Devoted")
	}
}

func TestAccoladesStream(t *testing.T) {
	_, e, _, _ := newTestSite(t)
	srv := httptest.NewServer(e)
	defer srv.Close()
	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()
	req, _ := http.NewRequestWithContext(ctx, http.MethodGet, srv.URL+"/worlds/w-jan/live/accolades", nil)
	resp, err := http.DefaultClient.Do(req)
	if err != nil {
		t.Fatal(err)
	}
	defer resp.Body.Close()
	first := <-readEvents(resp)
	if !strings.Contains(first, `id="accolades-live"`) || !strings.Contains(first, "Builder") {
		t.Errorf("accolades stream's first event:\n%s", first)
	}
	// The tabs ride along, so their counts stay current: Alice is online.
	if !strings.Contains(first, `id="world-nav"`) || !strings.Contains(first, `aria-current="page">Accolades</a>`) ||
		!strings.Contains(first, `>Adventurers <span class="tab-note" title="1 online now">1</span>`) {
		t.Errorf("accolades stream's first event lacks the realm's tabs:\n%s", first)
	}
}

// Every world page sits under the realm in the breadcrumbs, as a sibling of the others.
func TestBreadcrumbs(t *testing.T) {
	_, e, _, _ := newTestSite(t)
	crumbs := func(path string) string {
		body := get(e, path).Body.String()
		start := strings.Index(body, `<nav class="crumbs"`)
		end := strings.Index(body[start:], "</nav>")
		// Keep just the labels.
		text := body[start : start+end]
		var labels []string
		for _, part := range strings.Split(text, ">") {
			if l := strings.TrimSpace(strings.SplitN(part, "<", 2)[0]); l != "" && l != "›" {
				labels = append(labels, l)
			}
		}
		return strings.Join(labels, " / ")
	}
	for path, want := range map[string]string{
		"/worlds/w-jan/players":       "Realms / January 2027 / Adventurers",
		"/worlds/w-jan/accolades":     "Realms / January 2027 / Accolades",
		"/worlds/w-jan/map":           "Realms / January 2027 / Map",
		"/worlds/w-jan/players/alice": "Realms / January 2027 / Adventurers / Alice",
	} {
		if got := crumbs(path); got != want {
			t.Errorf("%s breadcrumbs = %q, want %q", path, got, want)
		}
	}
}

func TestAccoladeIcons(t *testing.T) {
	for _, def := range accolades.Definitions {
		if lookupIcon(def.Icon) == nil {
			t.Errorf("accolade %q uses icon %q, which isn't in icons_gen.go", def.Key, def.Icon)
		}
	}
	if got := iconAuthors(); got != "Delapouite and Lorc" {
		t.Errorf("iconAuthors = %q", got)
	}

	_, e, _, _ := newTestSite(t)
	page := get(e, "/worlds/w-jan/accolades").Body.String()
	if n := strings.Count(page, `<svg class="icon" viewBox="0 0 512 512"`); n < len(accolades.Definitions) {
		t.Errorf("accolades page has %d icons, want at least one per accolade (%d)", n, len(accolades.Definitions))
	}
	// The list badge carries its icon too.
	if list := get(e, "/worlds/w-jan/players").Body.String(); !strings.Contains(list, `title="Builder: Most blocks placed and broken"><svg class="icon"`) {
		t.Error("Builder badge in the list has no icon")
	}
}

// Every page, error pages included, credits the icons and links the source.
func TestFooterCredits(t *testing.T) {
	_, e, _, _ := newTestSite(t)
	for _, path := range []string{"/", "/worlds/w-jan/players", "/worlds/w-jan/players/alice", "/worlds/w-jan/accolades", "/worlds/nope/players"} {
		body := get(e, path).Body.String()
		for _, want := range []string{
			"Realmkeeper adds a new interface for Vintage Story multiplayer worlds",
			"Open source passion project maintained by Jakson Kallio",
			`href="https://github.com/jaksonkallio/realmkeeper"`,
			"Icons by Delapouite and Lorc from",
			`href="https://creativecommons.org/licenses/by/3.0/"`,
		} {
			if !strings.Contains(body, want) {
				t.Errorf("%s: footer missing %q", path, want)
			}
		}
	}
}

func TestFormatNorthSouth(t *testing.T) {
	spawn := 512000.0
	for _, tc := range []struct {
		z     float64
		spawn *float64
		want  string
	}{
		{498213, &spawn, "13,787 blocks north"},
		{512450, &spawn, "450 blocks south"},
		{512000, &spawn, "at spawn"},
		{498213, nil, "Z 498,213"}, // spawn not known yet
	} {
		if got := formatNorthSouth(tc.z, tc.spawn); got != tc.want {
			t.Errorf("formatNorthSouth(%v) = %q, want %q", tc.z, got, tc.want)
		}
	}
}

func TestMapPage(t *testing.T) {
	_, e, _, fs := newTestSite(t)
	// Bob is offline but has a last position: he must not be plotted. Carol is online in another
	// dimension: counted, not plotted.
	fs.players[1].LastX, fs.players[1].LastZ, fs.players[1].LastDimension = ptr(0.0), ptr(0.0), ptr(0)
	fs.players = append(fs.players, store.PlayerSummary{UID: "u3", Name: "Carol", FirstSeenAt: now, LastSeenAt: now,
		LastSnapshotAt: ptr(now), LastX: ptr(1.0), LastZ: ptr(1.0), LastDimension: ptr(2)})

	page := get(e, "/worlds/w-jan/map")
	if page.Code != http.StatusOK {
		t.Fatalf("map page: %d", page.Code)
	}
	body := page.Body.String()
	for _, want := range []string{
		`id="map-live"`, `data-init="@get('/worlds/w-jan/live/map'`, `class="realm-map"`,
		`href="/worlds/w-jan/players/Alice"`, ">Alice</text>",
		`fill="#9b2d20"`, // Alice's faction colour (the Iron Pact's gules)
		`aria-current="page">Map</a>`,
	} {
		if !strings.Contains(body, want) {
			t.Errorf("map page missing %q", want)
		}
	}
	for _, unwanted := range []string{">Bob</text>", ">Carol</text>", "ZgotmplZ"} {
		if strings.Contains(body, unwanted) {
			t.Errorf("map page shouldn't contain %q", unwanted)
		}
	}

	srv := httptest.NewServer(e)
	defer srv.Close()
	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()
	req, _ := http.NewRequestWithContext(ctx, http.MethodGet, srv.URL+"/worlds/w-jan/live/map", nil)
	resp, err := http.DefaultClient.Do(req)
	if err != nil {
		t.Fatal(err)
	}
	defer resp.Body.Close()
	if first := <-readEvents(resp); !strings.Contains(first, `id="map-live"`) || !strings.Contains(first, "Alice") {
		t.Errorf("map stream's first event:\n%s", first)
	}
}

// With trails recorded, the map draws Alice's recent movement under her dot.
func TestMapTrails(t *testing.T) {
	_, _, hub, fs := newTestSite(t)
	trails := live.NewTrails(5 * time.Minute)
	s, err := New(fs, hub, trails, slog.New(slog.DiscardHandler), time.UTC, make(chan struct{}))
	if err != nil {
		t.Fatal(err)
	}
	e := echo.New()
	s.Register(e)

	// Trails prunes by the real clock, so this test runs on it too rather than the fixed `now`.
	real := time.Now()
	s.now = func() time.Time { return real }
	trails.RecordTrail("w-jan", []ingest.TrailPoint{
		{PlayerUID: "u1", X: 512060, Z: 511900, At: real.Add(-20 * time.Second)},
		{PlayerUID: "u1", X: 512080, Z: 511900, At: real.Add(-15 * time.Second)},
		{PlayerUID: "u1", X: 512100, Z: 511900, At: real.Add(-10 * time.Second)},
	})
	// Keep Alice online by the render clock.
	fs.players[0].LastSnapshotAt = ptr(real.Add(-5 * time.Second))

	body := get(e, "/worlds/w-jan/map").Body.String()
	if n := strings.Count(body, `<line x1=`); n < 2 {
		t.Errorf("want 2 trail segments drawn, found %d line elements", n)
	}
	if !strings.Contains(body, `stroke="#9b2d20"`) {
		t.Error("trail should be drawn in Alice's faction colour")
	}
}
