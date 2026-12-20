package site

import (
	"context"
	"net/http"
	"sync"
	"time"

	"github.com/labstack/echo/v5"

	"github.com/jaksonkallio/realmkeeper/web/internal/accolades"
	"github.com/jaksonkallio/realmkeeper/web/internal/live"
	"github.com/jaksonkallio/realmkeeper/web/internal/store"
)

// accoladeTTL bounds how stale standings can be. Every player list and the accolades page use
// them, and each live stream re-renders up to once a second; the cache keeps that to one set of
// aggregate queries per world per TTL rather than one per render.
const accoladeTTL = 5 * time.Second

type accoladeCache struct {
	mu      sync.Mutex
	byWorld map[string]cachedStandings
}

type cachedStandings struct {
	at        time.Time
	standings []accolades.Standing
}

func (c *accoladeCache) get(ctx context.Context, st Store, worldID string, now time.Time) ([]accolades.Standing, error) {
	c.mu.Lock()
	defer c.mu.Unlock() // held across the query: concurrent renders share one refresh
	if cached, ok := c.byWorld[worldID]; ok && now.Sub(cached.at) < accoladeTTL {
		return cached.standings, nil
	}
	world, err := st.GetWorld(ctx, worldID)
	if err != nil {
		return nil, err
	}
	metrics, err := st.AccoladeMetrics(ctx, worldID, accolades.Query)
	if err != nil {
		return nil, err
	}
	standings := accolades.Rank(metrics, world.SpawnZ)
	if c.byWorld == nil {
		c.byWorld = map[string]cachedStandings{}
	}
	c.byWorld[worldID] = cachedStandings{at: now, standings: standings}
	return standings, nil
}

type holderView struct {
	Name  string
	URL   string
	Value string
}

type accoladeView struct {
	Title       string
	Icon        string // game-icons.net key
	Description string
	Champion    *holderView
	RunnerUp    *holderView
	// Requirement is what it takes to claim the title, e.g. "at least 300 blocks"; shown while unclaimed.
	Requirement string
}

// formatAccoladeValue renders a value in the accolade's terms.
func formatAccoladeValue(def accolades.Definition, v float64, world store.World) string {
	return def.FormatValue(v, world.SpawnZ)
}

type accoladesLive struct {
	World     store.World
	Accolades []accoladeView
}

func (s *Site) loadAccoladesLive(ctx context.Context, world store.World) (accoladesLive, error) {
	standings, err := s.accolades.get(ctx, s.store, world.WorldID, s.now())
	if err != nil {
		return accoladesLive{}, err
	}
	l := accoladesLive{World: world}
	holder := func(def accolades.Definition, h *accolades.Holder) *holderView {
		if h == nil {
			return nil
		}
		return &holderView{Name: h.Name, URL: playerURL(world.WorldID, h.Name), Value: formatAccoladeValue(def, h.Value, world)}
	}
	for _, st := range standings {
		l.Accolades = append(l.Accolades, accoladeView{
			Title: st.Title, Icon: st.Icon, Description: st.Description, Requirement: st.Requirement(),
			Champion: holder(st.Definition, st.Champion), RunnerUp: holder(st.Definition, st.RunnerUp),
		})
	}
	return l, nil
}

type accoladesData struct {
	layout
	LiveURL string
	Live    accoladesLive
}

func (s *Site) accoladesPage(c *echo.Context) error {
	ctx := c.Request().Context()
	world, err := s.loadWorld(ctx, c.Param("worldID"))
	if err != nil {
		return s.worldError(c, err)
	}
	l, err := s.loadAccoladesLive(ctx, world)
	if err != nil {
		return s.serverError(c, err)
	}
	return s.render(c, http.StatusOK, "accolades.html", "layout", accoladesData{
		layout: layout{
			Title: "Accolades of " + world.DisplayName(), World: &world, Realm: s.realmStatus(ctx, world.WorldID), Online: s.onlineCount(ctx, world.WorldID), Section: "accolades",
			Crumbs: []crumb{{"Realms", "/"}, {world.DisplayName(), worldURL(world.WorldID)}, {"Accolades", ""}},
		},
		LiveURL: streamURL("worlds", world.WorldID, "live", "accolades"),
		Live:    l,
	})
}

// accoladesStream re-renders on any change in the world: anyone's stats can move a title.
func (s *Site) accoladesStream(c *echo.Context) error {
	world, err := s.store.GetWorld(c.Request().Context(), c.Param("worldID"))
	if err != nil {
		return s.worldError(c, err)
	}
	return s.stream(c, world, "accolades", func(ch live.Change) bool { return !ch.Chronicle }, func(ctx context.Context) (string, error) {
		l, err := s.loadAccoladesLive(ctx, world)
		if err != nil {
			return "", err
		}
		return s.renderString("accolades.html", "accolades-live", l)
	})
}

func formatNorthSouth(z float64, spawnZ *float64) string {
	return accolades.FormatNorthSouth(z, spawnZ)
}
