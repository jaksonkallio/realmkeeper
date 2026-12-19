package factions

import (
	"strings"
	"testing"
)

func TestHeraldry(t *testing.T) {
	if n := len(Palette()); n < 24 {
		t.Errorf("palette has %d colours; players were promised plenty", n)
	}
	if n := len(Crests()); n < 30 {
		t.Errorf("only %d crests", n)
	}
	if c, ok := LookupColor("gules"); !ok || c.Hex != "#9b2d20" {
		t.Errorf("LookupColor(gules) = %+v, %v", c, ok)
	}
	if _, ok := LookupColor("#ff00ff"); ok {
		t.Error("arbitrary hex must not be accepted as a colour name")
	}
	if c, ok := LookupCrest("swords"); !ok || c.Glyph != "⚔" {
		t.Errorf("LookupCrest(swords) = %+v, %v", c, ok)
	}
}

func TestCleanMotto(t *testing.T) {
	if got := CleanMotto("  Steel\tbefore \n silver  "); got != "Steel before silver" {
		t.Errorf("CleanMotto = %q", got)
	}
	if got := CleanMotto(strings.Repeat("é", 100)); len([]rune(got)) != MaxMottoRunes {
		t.Errorf("motto not capped: %d runes", len([]rune(got)))
	}
}
