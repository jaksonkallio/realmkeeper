package chronicle

import (
	"fmt"
	"strings"
	"testing"

	"github.com/jaksonkallio/realmkeeper/web/internal/store"
)

func TestProse(t *testing.T) {
	parts := map[string]Part{"P": {Text: "Alice", Path: "/a"}, "O": {Text: "Bob"}}
	got := expandProse("{P} slew {O}.", parts)
	want := []Part{{Text: "Alice", Path: "/a"}, {Text: " slew "}, {Text: "Bob"}, {Text: "."}}
	if fmt.Sprint(got) != fmt.Sprint(want) {
		t.Errorf("expandProse: got %v", got)
	}
	for code, want := range map[string]string{
		"game:wolf-male":        "a wolf",
		"game:eidolon-immobile": "an eidolon",
		"drifter-deep":          "a drifter",
		"":                      "something",
	} {
		if got := creatureName(code); got != want {
			t.Errorf("creatureName(%q) = %q, want %q", code, got, want)
		}
	}
	v := []string{"a", "b", "c"}
	if pickVariant(v, "death:e1") != pickVariant(v, "death:e1") {
		t.Error("pickVariant isn't stable")
	}
}

func TestTell(t *testing.T) {
	world := store.World{WorldID: "w1", WorldName: "Test", SpawnZ: ptr(512000.0)}
	group := 7
	for _, tc := range []struct {
		r          store.ChronicleRecord
		text, note string
		emoji      string
	}{
		{store.ChronicleRecord{Key: "k", Kind: KindSlain, PlayerName: "Bob", OtherName: "Alice"}, "", "", "⚔️"},
		{store.ChronicleRecord{Key: "k", Kind: KindAccoladeClaimed, PlayerName: "Alice", Subject: "northerner", Value: ptr(511690.0)},
			"", "Farthest north reached: 310 blocks north", "🏆"},
		{store.ChronicleRecord{Key: "k", Kind: KindFactionJoined, PlayerName: "Bob", GroupUID: &group, GroupName: "Wayseekers"}, "", "", "🤝"},
		{store.ChronicleRecord{Key: "k", Kind: KindWorldBegun}, "Here begins the Chronicle of Test.", "", "📜"},
	} {
		st, ok := Tell(tc.r, world)
		if !ok {
			t.Errorf("%s: not told", tc.r.Kind)
			continue
		}
		if tc.text != "" && st.Text() != tc.text {
			t.Errorf("%s: text %q, want %q", tc.r.Kind, st.Text(), tc.text)
		}
		if st.Note != tc.note || st.Emoji != tc.emoji || st.Icon == "" {
			t.Errorf("%s: note %q emoji %q icon %q", tc.r.Kind, st.Note, st.Emoji, st.Icon)
		}
		for _, p := range st.Parts {
			if p.Text == "Wayseekers" && (p.Path != "/worlds/w1/players#faction-7" || !p.Faction) {
				t.Errorf("faction part: %+v", p)
			}
			if p.Text == "Bob" && p.Path != "/worlds/w1/players/Bob" {
				t.Errorf("player part: %+v", p)
			}
		}
	}
	if _, ok := Tell(store.ChronicleRecord{Kind: KindAccoladeClaimed, Subject: "retired"}, world); ok {
		t.Error("an unknown accolade was told")
	}
}

func ptr[T any](v T) *T { return &v }

// Every phrasing uses only the placeholders its kind fills, says something new, and doesn't
// start with a part that's lowercase ("a wolf", "a faction").
func TestPhrasings(t *testing.T) {
	for name, tc := range map[string]struct {
		variants []string
		allowed  string
	}{
		"world begun":     {proseWorldBegun, "W"},
		"arrived":         {proseArrived, "P"},
		"slain":           {proseSlain, "PO"},
		"faction founded": {proseFactionFounded, "PF"},
		"faction joined":  {proseFactionJoined, "PF"},
		"title taken":     {proseTitleTaken, "POT"},
		"title first":     {proseTitleFirst, "PT"},
		"hours":           {proseHours, "PN"},
		"blocks placed":   {proseBlocksPlaced, "PN"},
		"death creature":  {proseDeathCreature, "PC"},
		"death fall":      {proseDeathFall, "P"},
		"death drown":     {proseDeathDrown, "P"},
		"death fire":      {proseDeathFire, "P"},
		"death hunger":    {proseDeathHunger, "P"},
		"death poison":    {proseDeathPoison, "P"},
		"death own hand":  {proseDeathOwnHand, "P"},
		"death named":     {proseDeathNamed, "PS"},
		"death unknown":   {proseDeathUnknown, "P"},
	} {
		seen := map[string]bool{}
		for _, v := range tc.variants {
			if seen[v] {
				t.Errorf("%s: %q appears twice", name, v)
			}
			seen[v] = true
			for rest := v; ; {
				open := strings.IndexByte(rest, '{')
				if open < 0 {
					break
				}
				key := rest[open+1 : open+1+strings.IndexByte(rest[open:], '}')-1]
				if len(key) != 1 || !strings.Contains(tc.allowed, key) {
					t.Errorf("%s: %q uses {%s}", name, v, key)
				}
				rest = rest[open+1:]
			}
			for _, lower := range []string{"{C}", "{F}", "{S}"} {
				if strings.HasPrefix(v, lower) {
					t.Errorf("%s: %q starts with %s, which may be lowercase", name, v, lower)
				}
			}
			if !strings.HasSuffix(v, ".") {
				t.Errorf("%s: %q doesn't end a sentence", name, v)
			}
		}
	}
}
