package accolades

import (
	"testing"
	"time"

	"github.com/jaksonkallio/realmkeeper/web/internal/store"
)

func standing(t *testing.T, ss []Standing, key string) Standing {
	t.Helper()
	for _, s := range ss {
		if s.Key == key {
			return s
		}
	}
	t.Fatalf("no accolade %q", key)
	return Standing{}
}

func f(v float64) *float64 { return &v }

var spawnZ = f(512000)

func TestRank(t *testing.T) {
	t0 := time.Date(2026, 12, 1, 0, 0, 0, 0, time.UTC)
	players := []store.PlayerMetrics{
		{UID: "a", Name: "Ann", FirstSeenAt: t0, BlocksPlaced: 400, BlocksBroken: 900, PvPKills: 2, DeepestY: f(40), MinutesPlayed: 600},
		{UID: "b", Name: "Bo", FirstSeenAt: t0.Add(time.Hour), BlocksPlaced: 400, PvPKills: 2, DeepestY: f(12), MinutesPlayed: 60, TravelBlocks: 9000},
		{UID: "c", Name: "Cy", FirstSeenAt: t0.Add(2 * time.Hour), BlocksPlaced: 160, BlocksBroken: 5000, DeepestY: f(70)},
	}
	ss := Rank(players, spawnZ)

	// Builder: Ann 400 vs Bo 400 placed, a tie; Ann arrived first, so she keeps it. Cy is third:
	// blocks broken don't count, however many.
	if b := standing(t, ss, "builder"); b.Champion.UID != "a" || b.RunnerUp.UID != "b" {
		t.Errorf("builder = %+v / %+v", b.Champion, b.RunnerUp)
	}
	// Delver: the lowest Y wins.
	if d := standing(t, ss, "delver"); d.Champion.UID != "b" || d.Champion.Value != 12 || d.RunnerUp.UID != "a" {
		t.Errorf("delver = %+v / %+v", d.Champion, d.RunnerUp)
	}
	// Wayfarer: only Bo travelled; nobody else competes, so there is no runner-up.
	if w := standing(t, ss, "wayfarer"); w.Champion.UID != "b" || w.RunnerUp != nil {
		t.Errorf("wayfarer = %+v / %+v", w.Champion, w.RunnerUp)
	}
	// Hunter: nobody has slain an animal; unclaimed.
	if h := standing(t, ss, "hunter"); h.Champion != nil {
		t.Errorf("hunter should be unclaimed, got %+v", h.Champion)
	}

	// Ann holds Builder, Ruthless (tie, arrived first) and Devoted; Builder comes first.
	held := Held(ss, "a")
	if len(held) != 3 || held[0].Key != "builder" || held[1].Key != "ruthless" || held[2].Key != "devoted" {
		t.Errorf("Ann holds %v", keys(held))
	}
	if held := Held(ss, "c"); len(held) != 0 {
		t.Errorf("Cy holds %v, want none", keys(held))
	}
}

func keys(ds []Definition) []string {
	var out []string
	for _, d := range ds {
		out = append(out, d.Key)
	}
	return out
}

// A first player wandering about for a few minutes holds nothing: every title has a minimum.
func TestMinimums(t *testing.T) {
	wanderer := store.PlayerMetrics{
		UID: "a", Name: "Ann", TravelBlocks: 900, BlocksPlaced: 12, BlocksBroken: 40, AnimalsSlain: 1, MonstersSlain: 1,
		CropsHarvested: 2, OresMined: 1, MinutesPlayed: 15, DeepestY: f(104), HighestY: f(131),
		NorthmostZ: f(511800), SouthmostZ: f(512300), MessagesSent: 6, Deaths: 1, FactionsJoined: 1,
	}
	ss := Rank([]store.PlayerMetrics{wanderer}, spawnZ)
	for _, s := range ss {
		if s.Key == "ruthless" {
			continue // a player kill is never trivial; it qualifies at one
		}
		if s.Champion != nil {
			t.Errorf("%s claimed by a 15-minute wanderer at %v (minimum %s)", s.Key, s.Champion.Value, s.Requirement())
		}
	}

	// Exactly at each minimum qualifies; one short doesn't.
	for _, tc := range []struct {
		key        string
		at, before store.PlayerMetrics
	}{
		{"wayfarer", store.PlayerMetrics{TravelBlocks: 4000}, store.PlayerMetrics{TravelBlocks: 3999}},
		{"builder", store.PlayerMetrics{BlocksPlaced: 150}, store.PlayerMetrics{BlocksPlaced: 149, BlocksBroken: 500}},
		{"hunter", store.PlayerMetrics{AnimalsSlain: 5}, store.PlayerMetrics{AnimalsSlain: 4}},
		{"delver", store.PlayerMetrics{DeepestY: f(80)}, store.PlayerMetrics{DeepestY: f(81)}},
		{"mountaineer", store.PlayerMetrics{HighestY: f(160)}, store.PlayerMetrics{HighestY: f(159)}},
		{"northerner", store.PlayerMetrics{NorthmostZ: f(511000)}, store.PlayerMetrics{NorthmostZ: f(511001)}},
		{"southerner", store.PlayerMetrics{SouthmostZ: f(513000)}, store.PlayerMetrics{SouthmostZ: f(512999)}},
		{"devoted", store.PlayerMetrics{MinutesPlayed: 60}, store.PlayerMetrics{MinutesPlayed: 59}},
		{"fickle", store.PlayerMetrics{FactionsJoined: 2}, store.PlayerMetrics{FactionsJoined: 1}},
	} {
		tc.at.UID, tc.before.UID = "at", "before"
		if s := standing(t, Rank([]store.PlayerMetrics{tc.at}, spawnZ), tc.key); s.Champion == nil {
			t.Errorf("%s: a value at the minimum (%s) didn't qualify", tc.key, s.Requirement())
		}
		if s := standing(t, Rank([]store.PlayerMetrics{tc.before}, spawnZ), tc.key); s.Champion != nil {
			t.Errorf("%s: a value just short of the minimum (%s) qualified", tc.key, s.Requirement())
		}
	}

	// Without the world's spawn, north and south can't be measured, so nobody qualifies.
	far := store.PlayerMetrics{UID: "a", NorthmostZ: f(400000), SouthmostZ: f(600000)}
	for _, key := range []string{"northerner", "southerner"} {
		if s := standing(t, Rank([]store.PlayerMetrics{far}, nil), key); s.Champion != nil {
			t.Errorf("%s claimed with no spawn known", key)
		}
	}

	for _, d := range Definitions {
		if d.Minimum <= 0 {
			t.Errorf("%s has no minimum", d.Key)
		}
	}
}

func TestRequirement(t *testing.T) {
	for key, want := range map[string]string{
		"wayfarer":    "at least 4,000 blocks",
		"builder":     "at least 150 blocks",
		"ruthless":    "at least 1 adventurer",
		"delver":      "Y 80 or lower",
		"mountaineer": "Y 160 or higher",
		"northerner":  "1,000 blocks north of spawn",
		"southerner":  "1,000 blocks south of spawn",
		"devoted":     "at least 1h",
	} {
		d, _ := ByKey(key)
		if got := d.Requirement(); got != want {
			t.Errorf("%s requirement = %q, want %q", key, got, want)
		}
	}
}

func TestNewerAccolades(t *testing.T) {
	t0 := time.Date(2026, 12, 1, 0, 0, 0, 0, time.UTC)
	ss := Rank([]store.PlayerMetrics{
		{UID: "a", Name: "Ann", FirstSeenAt: t0, HighestY: f(180), MessagesSent: 40, Deaths: 3, FactionsJoined: 1},
		{UID: "b", Name: "Bo", FirstSeenAt: t0.Add(time.Hour), HighestY: f(220), MessagesSent: 30, Deaths: 9, FactionsJoined: 3},
	}, spawnZ)
	for key, want := range map[string]string{"mountaineer": "b", "herald": "a", "ill-fated": "b", "fickle": "b"} {
		if s := standing(t, ss, key); s.Champion == nil || s.Champion.UID != want {
			t.Errorf("%s champion = %+v, want %s", key, s.Champion, want)
		}
	}
	// One faction is loyalty: Ann doesn't even qualify as Fickle's runner-up.
	if f := standing(t, ss, "fickle"); f.RunnerUp != nil {
		t.Errorf("fickle runner-up = %+v, want none", f.RunnerUp)
	}
	// The mocking titles are listed last, so they show beside a name only when nothing else does.
	n := len(Definitions)
	if Definitions[n-2].Key != "ill-fated" || Definitions[n-1].Key != "fickle" {
		t.Errorf("last two accolades are %s, %s", Definitions[n-2].Key, Definitions[n-1].Key)
	}
}

func TestNorthAndSouth(t *testing.T) {
	ss := Rank([]store.PlayerMetrics{
		{UID: "a", Name: "Ann", NorthmostZ: f(509000), SouthmostZ: f(513000)},
		{UID: "b", Name: "Bo", NorthmostZ: f(511000), SouthmostZ: f(520000)},
	}, spawnZ)
	// North is -Z: the lowest Z wins Northerner; the highest wins Southerner.
	if n := standing(t, ss, "northerner"); n.Champion.UID != "a" || n.RunnerUp.UID != "b" {
		t.Errorf("northerner = %+v / %+v", n.Champion, n.RunnerUp)
	}
	if s := standing(t, ss, "southerner"); s.Champion.UID != "b" || s.RunnerUp.UID != "a" {
		t.Errorf("southerner = %+v / %+v", s.Champion, s.RunnerUp)
	}
}
