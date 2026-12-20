package chronicle

import (
	"hash/fnv"
	"strings"

	"github.com/jaksonkallio/realmkeeper/web/internal/accolades"
	"github.com/jaksonkallio/realmkeeper/web/internal/humanize"
	"github.com/jaksonkallio/realmkeeper/web/internal/paths"
	"github.com/jaksonkallio/realmkeeper/web/internal/store"
)

// Story is a Chronicle entry told in words. It doesn't know where it will be shown: the site
// renders it as HTML, a Discord webhook as Markdown, and a JSON webhook as plain text.
type Story struct {
	Icon  string // a game-icons.net icon key
	Emoji string // for places that can't draw the icon
	Tone  string // ToneDire, ToneGlory or ""
	Parts []Part
	Note  string // an aside, e.g. the value a title was won with
}

// Tones, for colouring an entry.
const (
	ToneDire  = "dire"  // deaths
	ToneGlory = "glory" // titles, milestones, the realm's founding
)

// Part is a piece of a Story's sentence.
type Part struct {
	Text    string
	Path    string // a site path the text links to, or ""
	Faction bool   // the entry's faction, whose shield may be drawn beside it
}

// Text is the Story's sentence as plain text.
func (s Story) Text() string {
	var b strings.Builder
	for _, p := range s.Parts {
		b.WriteString(p.Text)
	}
	return b.String()
}

// Tell tells an entry. ok is false for one this version can't tell (an accolade that no longer
// exists, a kind it doesn't know), which should be left out.
func Tell(r store.ChronicleRecord, world store.World) (Story, bool) {
	var st Story
	parts := map[string]Part{
		"P": playerPart(world, r.PlayerName),
		"O": playerPart(world, r.OtherName),
	}
	var variants []string

	switch r.Kind {
	case KindWorldBegun:
		st.Icon, st.Emoji, st.Tone = "quill-ink", "📜", ToneGlory
		parts["W"] = Part{Text: world.DisplayName()}
		variants = proseWorldBegun

	case KindArrived:
		st.Icon, st.Emoji = "footprint", "👣"
		variants = proseArrived

	case KindDied:
		st.Tone = ToneDire
		st.Icon, st.Emoji, variants = deathProse(r)
		parts["C"] = Part{Text: creatureName(r.Subject)}
		parts["S"] = Part{Text: strings.ToLower(r.Subject)}

	case KindSlain:
		st.Icon, st.Emoji, st.Tone = "bloody-sword", "⚔️", ToneDire
		variants = proseSlain

	case KindFactionFounded, KindFactionJoined:
		f := Part{Text: r.GroupName, Faction: true}
		if r.GroupUID != nil {
			f.Path = paths.Faction(world.WorldID, *r.GroupUID)
		}
		if f.Text == "" {
			f = Part{Text: "a faction"}
		}
		parts["F"] = f
		if r.Kind == KindFactionFounded {
			st.Icon, st.Emoji = "flying-flag", "🚩"
			variants = proseFactionFounded
		} else {
			st.Icon, st.Emoji = "shaking-hands", "🤝"
			variants = proseFactionJoined
		}

	case KindAccoladeClaimed:
		def, ok := accolades.ByKey(r.Subject)
		if !ok {
			return st, false
		}
		st.Icon, st.Emoji, st.Tone = def.Icon, "🏆", ToneGlory
		parts["T"] = Part{Text: def.Title, Path: paths.Accolades(world.WorldID)}
		if r.OtherName != "" {
			variants = proseTitleTaken
		} else {
			variants = proseTitleFirst
		}
		if r.Value != nil {
			st.Note = def.Description + ": " + def.FormatValue(*r.Value, world.SpawnZ)
		}

	case KindMilestone:
		if r.Value == nil {
			return st, false
		}
		st.Tone = ToneGlory
		parts["N"] = Part{Text: humanize.Count(int64(*r.Value))}
		switch r.Subject {
		case store.MilestoneHours:
			st.Icon, st.Emoji = "sands-of-time", "⏳"
			variants = proseHours
		case store.MilestoneBlocksPlaced:
			st.Icon, st.Emoji = "stone-block", "🧱"
			variants = proseBlocksPlaced
		default:
			return st, false
		}

	default:
		return st, false
	}

	st.Parts = expandProse(pickVariant(variants, r.Key), parts)
	return st, true
}

// deathProse picks the icon, emoji and phrasings for a death that wasn't at another player's
// hands.
func deathProse(r store.ChronicleRecord) (icon, emoji string, variants []string) {
	switch r.Detail {
	case DeathCreature:
		return "skull-crack", "💀", proseDeathCreature
	case DeathFall:
		return "broken-bone", "🦴", proseDeathFall
	case DeathDrown:
		return "drowning", "🌊", proseDeathDrown
	case DeathFire:
		return "fire-ring", "🔥", proseDeathFire
	case DeathHunger:
		return "ribcage", "🍂", proseDeathHunger
	case DeathPoison:
		return "poison-bottle", "🧪", proseDeathPoison
	case DeathOwnHand:
		return "tombstone", "🪦", proseDeathOwnHand
	}
	if r.Subject != "" {
		return "tombstone", "🪦", proseDeathNamed
	}
	return "tombstone", "🪦", proseDeathUnknown
}

// pickVariant chooses a phrasing by the entry's key, so an entry reads the same every time it's
// told while the Chronicle as a whole doesn't repeat itself.
func pickVariant(variants []string, key string) string {
	h := fnv.New32a()
	h.Write([]byte(key))
	return variants[h.Sum32()%uint32(len(variants))]
}

// expandProse fills a phrasing's {X} placeholders with parts.
func expandProse(tpl string, parts map[string]Part) []Part {
	var out []Part
	for tpl != "" {
		open := strings.IndexByte(tpl, '{')
		if open < 0 {
			out = append(out, Part{Text: tpl})
			break
		}
		end := strings.IndexByte(tpl[open:], '}')
		if end < 0 {
			out = append(out, Part{Text: tpl})
			break
		}
		if open > 0 {
			out = append(out, Part{Text: tpl[:open]})
		}
		out = append(out, parts[tpl[open+1:open+end]])
		tpl = tpl[open+end+1:]
	}
	return out
}

func playerPart(world store.World, name string) Part {
	if name == "" {
		return Part{Text: "someone"}
	}
	return Part{Text: name, Path: paths.Player(world.WorldID, name)}
}

// creatureName turns a creature code into a phrase: "game:drifter-normal" is "a drifter",
// "game:eidolon-immobile" "an eidolon". The variant suffixes (sex, age, colour) are dropped.
func creatureName(code string) string {
	if _, rest, ok := strings.Cut(code, ":"); ok {
		code = rest
	}
	name, _, _ := strings.Cut(code, "-")
	if name == "" {
		return "something"
	}
	if strings.ContainsRune("aeiou", rune(name[0])) {
		return "an " + name
	}
	return "a " + name
}
