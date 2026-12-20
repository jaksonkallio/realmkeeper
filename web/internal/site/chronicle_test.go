package site

import (
	"context"
	"fmt"
	"html"
	"net/http"
	"net/http/httptest"
	"regexp"
	"strings"
	"testing"
	"time"

	"github.com/jaksonkallio/realmkeeper/web/internal/chronicle"
	"github.com/jaksonkallio/realmkeeper/web/internal/store"
)

// text strips tags and decodes entities, leaving what a reader sees.
func text(s string) string {
	s = regexp.MustCompile(`<svg.*?</svg>`).ReplaceAllString(s, "")
	s = regexp.MustCompile(`<[^>]*>`).ReplaceAllString(s, "")
	return strings.Join(strings.Fields(html.UnescapeString(s)), " ")
}

func TestChroniclePage(t *testing.T) {
	_, e, _, fs := newTestSite(t)
	group := 7
	fs.chronicle = []store.ChronicleRecord{ // newest first
		{Key: "accolade:builder:1", Kind: chronicle.KindAccoladeClaimed, At: now.Add(-time.Hour), PlayerName: "Alice", OtherName: "Bob",
			Subject: "builder", Value: ptr(1234.0)},
		{Key: "death:e2", Kind: chronicle.KindSlain, At: now.Add(-2 * time.Hour), PlayerName: "Bob", OtherName: "Alice"},
		{Key: "death:e1", Kind: chronicle.KindDied, At: now.Add(-3 * time.Hour), PlayerName: "Bob", Detail: chronicle.DeathCreature, Subject: "game:eidolon-immobile"},
		{Key: "founded:7", Kind: chronicle.KindFactionFounded, At: now.Add(-20 * time.Hour), PlayerName: "Alice", GroupUID: &group,
			GroupName: "The <Iron> Pact", PrimaryColor: "gules", SecondaryColor: "or", Crest: "swords"},
		{Key: "accolade:retired-title:1", Kind: chronicle.KindAccoladeClaimed, At: now.Add(-21 * time.Hour), PlayerName: "Alice", Subject: "retired-title"},
		{Key: "milestone:x", Kind: chronicle.KindMilestone, At: now.Add(-22 * time.Hour), PlayerName: "Alice", Subject: store.MilestoneBlocksPlaced, Value: ptr(10000.0)},
		{Key: "world:begun", Kind: chronicle.KindWorldBegun, At: now.Add(-30 * 24 * time.Hour)},
	}
	rec := get(e, "/worlds/w-jan/chronicle")
	if rec.Code != http.StatusOK {
		t.Fatalf("status %d", rec.Code)
	}
	body := rec.Body.String()
	page := text(body)
	for _, want := range []string{
		"Today",
		"Alice", "Builder", "Bob", "Most blocks placed: 1,234 blocks",
		"an eidolon", // creature codes read as a creature, with the right article
		"Yesterday", "The <Iron> Pact",
		"10,000",
		"Here begins the Chronicle of January 2027.",
		"Tuesday, November 10",
	} {
		if !strings.Contains(page, want) {
			t.Errorf("page text lacks %q:\n%s", want, page)
		}
	}
	for _, want := range []string{
		`aria-current="page">Chronicle</a>`,
		`href="/worlds/w-jan/players/Alice"`,
		`href="/worlds/w-jan/players#faction-7"`,
		`href="/worlds/w-jan/accolades"`,
		`The &lt;Iron&gt; Pact`, // faction names are players' words: escaped
		`style="--faction-field: `,
		`@get('/worlds/w-jan/live/chronicle'`,
	} {
		if !strings.Contains(body, want) {
			t.Errorf("page lacks %q", want)
		}
	}
	if strings.Contains(page, "retired-title") || strings.Count(body, `class="chronicle-entry`) != 6 {
		t.Errorf("an entry for an accolade that no longer exists should be left out")
	}
	if strings.Contains(body, "Earlier in the Chronicle") {
		t.Errorf("a single page links to an older one")
	}
}

func TestChroniclePaging(t *testing.T) {
	_, e, _, fs := newTestSite(t)
	for i := 0; i < chroniclePageSize+5; i++ {
		fs.chronicle = append(fs.chronicle, store.ChronicleRecord{
			Key: fmt.Sprintf("arrived:p%03d", i), Kind: chronicle.KindArrived, At: now.Add(-time.Duration(i) * time.Minute), PlayerName: fmt.Sprintf("P%03d", i),
		})
	}
	first := get(e, "/worlds/w-jan/chronicle").Body.String()
	m := regexp.MustCompile(`href="(/worlds/w-jan/chronicle\?before=[^"]+)">Earlier`).FindStringSubmatch(first)
	if m == nil {
		t.Fatal("the first page has no link to older entries")
	}
	if strings.Contains(first, "P060") || !strings.Contains(first, "P059") {
		t.Error("the first page should hold exactly one page of entries")
	}

	older := get(e, html.UnescapeString(m[1])).Body.String()
	if !strings.Contains(older, "P060") || !strings.Contains(older, "P064") || strings.Contains(older, "P059") {
		t.Errorf("the older page should continue where the first stopped:\n%s", text(older))
	}
	if strings.Contains(older, "/live/chronicle") || !strings.Contains(older, "Back to the latest") {
		t.Error("older pages don't stream, and link back to the latest")
	}
	if strings.Contains(older, "Earlier in the Chronicle") {
		t.Error("the last page links to an older one")
	}

	if rec := get(e, "/worlds/w-jan/chronicle?before=garbage"); rec.Code != http.StatusFound {
		t.Errorf("a bad cursor should redirect to the latest page, got %d", rec.Code)
	}
}

func TestChronicleCursorRoundTrip(t *testing.T) {
	at := time.Date(2026, 12, 10, 15, 30, 0, 123456000, time.UTC)
	c, ok := parseChronicleCursor(formatChronicleCursor(at, "hours:uid~with~tildes:10"))
	if !ok || !c.At.Equal(at) || c.Key != "hours:uid~with~tildes:10" {
		t.Errorf("round trip: %+v %v", c, ok)
	}
	if c, ok := parseChronicleCursor(""); !ok || c != nil {
		t.Error("an empty cursor is the latest page")
	}
}

func TestDayLabel(t *testing.T) {
	n := time.Date(2026, 12, 10, 0, 30, 0, 0, time.UTC)
	for _, tc := range []struct {
		t    time.Time
		want string
	}{
		{n.Add(-20 * time.Minute), "Today"},
		{n.Add(-40 * time.Minute), "Yesterday"},
		{n.Add(-48 * time.Hour), "Tuesday, December 8"},
		{time.Date(2025, 12, 31, 12, 0, 0, 0, time.UTC), "Wednesday, December 31, 2025"},
	} {
		if got := dayLabel(tc.t, n); got != tc.want {
			t.Errorf("dayLabel(%v) = %q, want %q", tc.t, got, tc.want)
		}
	}
}

func TestChronicleStreamUpdatesOnNewEntries(t *testing.T) {
	_, e, hub, fs := newTestSite(t)
	srv := httptest.NewServer(e)
	defer srv.Close()
	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()
	req, _ := http.NewRequestWithContext(ctx, http.MethodGet, srv.URL+"/worlds/w-jan/live/chronicle", nil)
	resp, err := http.DefaultClient.Do(req)
	if err != nil {
		t.Fatal(err)
	}
	defer resp.Body.Close()
	events := readEvents(resp)
	if first := <-events; !strings.Contains(first, `id="chronicle-live"`) || !strings.Contains(first, "nothing to record yet") {
		t.Fatalf("first event:\n%s", first)
	}

	fs.chronicle = []store.ChronicleRecord{{Key: "arrived:u2", Kind: chronicle.KindArrived, At: now, PlayerName: "Bob"}}
	hub.ChronicleChanged("w-jan")
	if next := <-events; !strings.Contains(next, "Bob") {
		t.Errorf("after a new entry:\n%s", next)
	}
}
