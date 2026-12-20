package webhook

import (
	"context"
	"encoding/json"
	"fmt"
	"io"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/jaksonkallio/realmkeeper/web/internal/chronicle"
	"github.com/jaksonkallio/realmkeeper/web/internal/store"
)

var now = time.Date(2026, 12, 10, 15, 30, 0, 0, time.UTC)

type fakeStore struct {
	world   store.World
	records []store.ChronicleRecord
}

func (f *fakeStore) GetWorld(context.Context, string) (store.World, error) { return f.world, nil }

func (f *fakeStore) ChronicleRecordsByKey(_ context.Context, _ string, keys []string) ([]store.ChronicleRecord, error) {
	var out []store.ChronicleRecord
	for _, r := range f.records {
		if slices.Contains(keys, r.Key) {
			out = append(out, r)
		}
	}
	return out, nil
}

// endpoint is a fake webhook receiver. It answers each request with the next of its responses
// (the last repeats) and records what it got.
type endpoint struct {
	t         *testing.T
	srv       *httptest.Server
	mu        sync.Mutex
	responses []response
	got       []request
	arrived   chan struct{}
}

type response struct {
	status int
	body   string
}

type request struct {
	header http.Header
	body   []byte
}

func newEndpoint(t *testing.T, responses ...response) *endpoint {
	ep := &endpoint{t: t, responses: responses, arrived: make(chan struct{}, 100)}
	ep.srv = httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		body, _ := io.ReadAll(r.Body)
		ep.mu.Lock()
		ep.got = append(ep.got, request{r.Header.Clone(), body})
		resp := response{status: http.StatusNoContent}
		if len(ep.responses) > 0 {
			resp = ep.responses[0]
			if len(ep.responses) > 1 {
				ep.responses = ep.responses[1:]
			}
		}
		ep.mu.Unlock()
		w.WriteHeader(resp.status)
		io.WriteString(w, resp.body)
		ep.arrived <- struct{}{}
	}))
	t.Cleanup(ep.srv.Close)
	return ep
}

// wait waits for n requests in all, then a moment more to catch any extra.
func (ep *endpoint) wait(n int) []request {
	ep.t.Helper()
	for i := 0; i < n; i++ {
		select {
		case <-ep.arrived:
		case <-time.After(5 * time.Second):
			ep.t.Fatalf("got %d requests, want %d", i, n)
		}
	}
	time.Sleep(50 * time.Millisecond)
	ep.mu.Lock()
	defer ep.mu.Unlock()
	return slices.Clone(ep.got)
}

func startSender(t *testing.T, st Store, base string, hooks ...Hook) *Sender {
	t.Helper()
	cfg := Config{Webhooks: hooks}
	if err := cfg.validate(); err != nil {
		t.Fatal(err)
	}
	s := NewSender(st, cfg, base, slog.New(slog.DiscardHandler))
	s.now = func() time.Time { return now }
	s.retryBase = time.Millisecond
	ctx, cancel := context.WithCancel(context.Background())
	t.Cleanup(cancel)
	go s.Run(ctx)
	return s
}

func keys(records []store.ChronicleRecord) []string {
	var out []string
	for _, r := range records {
		out = append(out, r.Key)
	}
	return out
}

var testWorld = store.World{WorldID: "w1", ServerID: "main", WorldName: "A new world"}

func TestDiscordMessage(t *testing.T) {
	group := 7
	st := &fakeStore{world: testWorld, records: []store.ChronicleRecord{
		{Key: "death:e1", Kind: chronicle.KindSlain, At: now.Add(-time.Minute), PlayerUID: "u2", PlayerName: "Nyx_Thorn", OtherPlayerUID: "u1", OtherName: "Alice (the bold)"},
		{Key: "joined:7:u2", Kind: chronicle.KindFactionJoined, At: now.Add(-time.Minute), PlayerName: "Nyx_Thorn",
			GroupUID: &group, GroupName: "**Way[seekers](https://evil.example)**", PrimaryColor: "gules", SecondaryColor: "or"},
		{Key: "accolade:builder:1", Kind: chronicle.KindAccoladeClaimed, At: now.Add(-3 * time.Minute), PlayerName: "Alice", Subject: "builder", Value: ptr(1234.0)},
		{Key: "death:old", Kind: chronicle.KindDied, At: now.Add(-10 * time.Minute), PlayerName: "Bob", Detail: chronicle.DeathFall},
	}}
	ep := newEndpoint(t)
	s := startSender(t, st, "https://realmkeeper.example", Hook{Name: "d", URL: ep.srv.URL, Format: FormatDiscord})
	s.ChronicleAdded("w1", keys(st.records))

	got := ep.wait(1)
	if len(got) != 1 {
		t.Fatalf("got %d messages, want 1", len(got))
	}
	var msg discordMessage
	if err := json.Unmarshal(got[0].body, &msg); err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(string(got[0].body), `"allowed_mentions":{"parse":[]}`) {
		t.Errorf("mentions must be disabled explicitly: %s", got[0].body)
	}
	if msg.Username != "The Chronicle" {
		t.Errorf("username %q", msg.Username)
	}
	if len(msg.Embeds) != 3 {
		t.Fatalf("got %d embeds, want 3 (the stale death left out): %s", len(msg.Embeds), got[0].body)
	}
	slain := msg.Embeds[0].Description
	for _, want := range []string{
		"⚔️ ",
		`[Nyx_Thorn](https://realmkeeper.example/worlds/w1/players/Nyx_Thorn)`, // Discord shows escapes in a label literally
		`[Alice (the bold)](https://realmkeeper.example/worlds/w1/players/Alice%20%28the%20bold%29)`,
	} {
		if !strings.Contains(slain, want) {
			t.Errorf("slain embed %q lacks %q", slain, want)
		}
	}
	if msg.Embeds[0].Color != colorDire || msg.Embeds[0].Timestamp != "2026-12-10T15:29:00Z" {
		t.Errorf("slain embed colour %x, timestamp %s", msg.Embeds[0].Color, msg.Embeds[0].Timestamp)
	}
	// A faction name can't close the label early or add a link of its own.
	if d := msg.Embeds[1].Description; !strings.Contains(d, "[**Way(seekers)(https://evil.example)**](https://realmkeeper.example/worlds/w1/players#faction-7)") || strings.Contains(d, "](https://evil") {
		t.Errorf("faction embed: %q", d)
	}
	if msg.Embeds[1].Color == colorPlain || msg.Embeds[1].Color == 0 {
		t.Errorf("faction embed should take the faction's colour, got %x", msg.Embeds[1].Color)
	}
	if f := msg.Embeds[2].Footer.Text; f != "Most blocks placed: 1,234 blocks · A new world" {
		t.Errorf("title footer %q", f)
	}
}

func TestDiscordWithoutPublicURL(t *testing.T) {
	st := &fakeStore{world: testWorld, records: []store.ChronicleRecord{
		{Key: "arrived:u1", Kind: chronicle.KindArrived, At: now, PlayerName: "Nyx_Thorn"},
	}}
	ep := newEndpoint(t)
	s := startSender(t, st, "", Hook{URL: ep.srv.URL, Format: FormatDiscord})
	s.ChronicleAdded("w1", []string{"arrived:u1"})
	got := ep.wait(1)
	// Escapes work in plain (and bold) text, unlike in link labels. (Doubled: the body is JSON.)
	if !strings.Contains(string(got[0].body), `**Nyx\\_Thorn**`) || strings.Contains(string(got[0].body), "](") {
		t.Errorf("without a public URL names are bold, not links: %s", got[0].body)
	}
}

func TestFiltersAndBatching(t *testing.T) {
	var records []store.ChronicleRecord
	for i := 0; i < 23; i++ {
		records = append(records, store.ChronicleRecord{Key: fmt.Sprintf("arrived:%d", i), Kind: chronicle.KindArrived, At: now, PlayerName: "P"})
	}
	records = append(records, store.ChronicleRecord{Key: "death:1", Kind: chronicle.KindSlain, At: now, PlayerName: "A", OtherName: "B"})
	st := &fakeStore{world: testWorld, records: records}

	all := newEndpoint(t)
	pvpOnly := newEndpoint(t)
	otherServer := newEndpoint(t)
	s := startSender(t, st, "",
		Hook{Name: "all", URL: all.srv.URL, Format: FormatDiscord},
		Hook{Name: "pvp", URL: pvpOnly.srv.URL, Format: FormatDiscord, Kinds: []string{chronicle.KindSlain}},
		Hook{Name: "other", URL: otherServer.srv.URL, Format: FormatDiscord, Servers: []string{"another-server"}},
	)
	s.ChronicleAdded("w1", keys(records))

	var sizes []int
	for _, r := range all.wait(3) {
		var m discordMessage
		json.Unmarshal(r.body, &m)
		sizes = append(sizes, len(m.Embeds))
	}
	if !slices.Equal(sizes, []int{10, 10, 4}) {
		t.Errorf("24 entries should go as messages of 10, 10 and 4, got %v", sizes)
	}
	if got := pvpOnly.wait(1); !strings.Contains(string(got[0].body), "⚔️") || strings.Contains(string(got[0].body), "👣") {
		t.Errorf("the PvP-only hook got: %s", got[0].body)
	}
	if got := otherServer.wait(0); len(got) != 0 {
		t.Errorf("a hook for another server got %d messages", len(got))
	}
}

func TestJSONSigned(t *testing.T) {
	st := &fakeStore{world: testWorld, records: []store.ChronicleRecord{
		{Key: "death:e1", Kind: chronicle.KindSlain, At: now, PlayerUID: "u2", PlayerName: "Bob", OtherPlayerUID: "u1", OtherName: "Alice"},
	}}
	ep := newEndpoint(t)
	s := startSender(t, st, "https://realmkeeper.example", Hook{URL: ep.srv.URL, Format: FormatJSON, Secret: "hunter2"})
	s.ChronicleAdded("w1", []string{"death:e1"})
	got := ep.wait(1)[0]

	ts := got.header.Get("X-Realmkeeper-Timestamp")
	if ts != fmt.Sprint(now.Unix()) || got.header.Get("X-Realmkeeper-Signature") != "sha256="+signature("hunter2", ts, got.body) {
		t.Errorf("bad signature headers: %v", got.header)
	}
	var p jsonPayload
	if err := json.Unmarshal(got.body, &p); err != nil {
		t.Fatal(err)
	}
	e := p.Entries[0]
	if p.World.ServerID != "main" || p.World.URL != "https://realmkeeper.example/worlds/w1/chronicle" || e.Kind != chronicle.KindSlain ||
		e.Player.Name != "Bob" || e.OtherPlayer.UID != "u1" || e.Player.URL != "https://realmkeeper.example/worlds/w1/players/Bob" ||
		!strings.Contains(e.Text, "Alice") || !strings.Contains(e.Text, "Bob") {
		t.Errorf("payload: %s", got.body)
	}
}

func TestRetries(t *testing.T) {
	st := &fakeStore{world: testWorld, records: []store.ChronicleRecord{{Key: "arrived:u1", Kind: chronicle.KindArrived, At: now, PlayerName: "A"}}}
	for _, tc := range []struct {
		name      string
		responses []response
		want      int
	}{
		{"recovers", []response{{500, ""}, {502, ""}, {204, ""}}, 3},
		{"rate limited", []response{{429, `{"retry_after": 0.01}`}, {204, ""}}, 2},
		{"gives up", []response{{503, ""}}, MaxAttempts},
		{"bad webhook", []response{{404, `{"message": "Unknown Webhook"}`}}, 1},
	} {
		t.Run(tc.name, func(t *testing.T) {
			ep := newEndpoint(t, tc.responses...)
			s := startSender(t, st, "", Hook{URL: ep.srv.URL, Format: FormatDiscord})
			s.ChronicleAdded("w1", []string{"arrived:u1"})
			if got := ep.wait(tc.want); len(got) != tc.want {
				t.Errorf("got %d requests, want %d", len(got), tc.want)
			}
		})
	}
}

func TestQueueDropsOldest(t *testing.T) {
	s := NewSender(&fakeStore{}, Config{Webhooks: []Hook{{Name: "slow"}}}, "", slog.New(slog.DiscardHandler))
	w := s.workers[0]
	for i := 0; i <= queueSize; i++ { // one more than fits, with no worker running
		s.enqueue(w, []byte(fmt.Sprint(i)))
	}
	if len(w.queue) != queueSize {
		t.Fatalf("queue holds %d", len(w.queue))
	}
	if first := string(<-w.queue); first != "1" {
		t.Errorf("oldest waiting message is %s, want 1 (0 dropped)", first)
	}
}

func TestLoadConfig(t *testing.T) {
	write := func(body string) string {
		p := filepath.Join(t.TempDir(), "webhooks.json")
		os.WriteFile(p, []byte(body), 0o600)
		return p
	}
	cfg, err := LoadConfig(write(`{"webhooks": [{"url": "https://discord.com/api/webhooks/1/x", "format": "discord", "kinds": ["slain"]}]}`))
	if err != nil {
		t.Fatal(err)
	}
	if h := cfg.Webhooks[0]; h.Name != "webhook 1" || h.Username != "The Chronicle" {
		t.Errorf("defaults not applied: %+v", h)
	}
	for _, bad := range []string{
		`{"webhooks": [{"url": "https://x.example", "format": "slack"}]}`,
		`{"webhooks": [{"url": "https://x.example", "format": "json", "kinds": ["dancing"]}]}`,
		`{"webhooks": [{"url": "discord.com/api/webhooks/1/x", "format": "discord"}]}`,
		`{"webhooks": [{"url": "https://x.example", "format": "json", "secrt": "typo"}]}`,
	} {
		if _, err := LoadConfig(write(bad)); err == nil {
			t.Errorf("accepted %s", bad)
		}
	}
	if _, err := PublicURL("realmkeeper.example"); err == nil {
		t.Error("PublicURL accepted a URL without a scheme")
	}
	if u, _ := PublicURL("https://realmkeeper.example/"); u != "https://realmkeeper.example" {
		t.Errorf("PublicURL kept the trailing slash: %q", u)
	}
}

func ptr[T any](v T) *T { return &v }
