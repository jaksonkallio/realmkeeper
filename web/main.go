// Command web is the Realmkeeper backend. It ingests the event batches POSTed by the Vintage
// Story mod into a Postgres event log, projects the log into stats and the Chronicle, and serves
// the stats site.
package main

import (
	"context"
	"crypto/subtle"
	"errors"
	"log/slog"
	"net/http"
	"os"
	"os/signal"
	"syscall"
	"time"
	_ "time/tzdata" // realm schedules name their time zone; don't depend on the host having its database

	"github.com/labstack/echo/v5"
	"github.com/labstack/echo/v5/middleware"

	"github.com/jaksonkallio/realmkeeper/web/internal/chronicle"
	"github.com/jaksonkallio/realmkeeper/web/internal/ingest"
	"github.com/jaksonkallio/realmkeeper/web/internal/live"
	"github.com/jaksonkallio/realmkeeper/web/internal/projection"
	"github.com/jaksonkallio/realmkeeper/web/internal/site"
	"github.com/jaksonkallio/realmkeeper/web/internal/store"
	"github.com/jaksonkallio/realmkeeper/web/internal/webhook"
)

// maxBatchBytes caps a request body. The mod's largest batch (10k events) is a few MB.
const maxBatchBytes = 32 << 20

type config struct {
	DatabaseURL string
	ListenAddr  string
	// APIKey, when set, must arrive as "Authorization: Bearer <key>" (the mod's ApiKey setting).
	APIKey string
	Debug  bool
	// PublicURL is where the site is reachable, for links in webhook messages; may be empty.
	PublicURL string
	// Webhooks mirror new Chronicle entries (see internal/webhook); empty without a file.
	Webhooks webhook.Config
}

func loadConfig() (config, error) {
	cfg := config{
		DatabaseURL: os.Getenv("DATABASE_URL"),
		ListenAddr:  os.Getenv("LISTEN_ADDR"),
		APIKey:      os.Getenv("REALMKEEPER_API_KEY"),
		Debug:       os.Getenv("DEBUG") != "",
	}
	if cfg.DatabaseURL == "" {
		return cfg, errors.New("DATABASE_URL is required")
	}
	if cfg.ListenAddr == "" {
		cfg.ListenAddr = ":8080"
	}
	var err error
	if cfg.PublicURL, err = webhook.PublicURL(os.Getenv("REALMKEEPER_PUBLIC_URL")); err != nil {
		return cfg, err
	}
	if path := os.Getenv("REALMKEEPER_WEBHOOKS_FILE"); path != "" {
		if cfg.Webhooks, err = webhook.LoadConfig(path); err != nil {
			return cfg, err
		}
	}
	return cfg, nil
}

func main() {
	if err := run(); err != nil {
		slog.Error("fatal", "err", err)
		os.Exit(1)
	}
}

func run() error {
	cfg, err := loadConfig()
	if err != nil {
		return err
	}

	level := slog.LevelInfo
	if cfg.Debug {
		level = slog.LevelDebug
	}
	log := slog.New(slog.NewTextHandler(os.Stderr, &slog.HandlerOptions{Level: level}))
	slog.SetDefault(log)

	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	defer stop()

	st, err := store.Open(ctx, cfg.DatabaseURL)
	if err != nil {
		return err
	}
	defer st.Close()

	if err := st.Migrate(ctx); err != nil {
		return err
	}
	log.Info("database ready")

	e := echo.New()
	e.Logger = log
	e.Use(middleware.Recover())

	e.GET("/healthz", func(c *echo.Context) error {
		pingCtx, cancel := context.WithTimeout(c.Request().Context(), 2*time.Second)
		defer cancel()
		if err := st.Ping(pingCtx); err != nil {
			return echo.NewHTTPError(http.StatusServiceUnavailable, "database unreachable")
		}
		return c.String(http.StatusOK, "ok")
	})

	api := e.Group("/api/v1")
	if cfg.APIKey != "" {
		api.Use(middleware.KeyAuth(func(c *echo.Context, key string, _ middleware.ExtractorSource) (bool, error) {
			return subtle.ConstantTimeCompare([]byte(key), []byte(cfg.APIKey)) == 1, nil
		}))
	} else {
		log.Warn("REALMKEEPER_API_KEY is not set; the ingest endpoint accepts unauthenticated requests")
	}
	hub := live.NewHub()
	// Five minutes of positions per player, in memory, for the trails on the realm map.
	trails := live.NewTrails(5 * time.Minute)
	// Every read model is projected from the world event log on its own goroutines. New
	// Chronicle entries are mirrored to any configured webhooks (a nil Mirror when there are none).
	var mirror chronicle.Mirror
	if len(cfg.Webhooks.Webhooks) > 0 {
		sender := webhook.NewSender(st, cfg.Webhooks, cfg.PublicURL, log)
		go sender.Run(ctx)
		mirror = sender
		log.Info("mirroring the chronicle to webhooks", "webhooks", len(cfg.Webhooks.Webhooks))
	}
	defs := append([]projection.Def{store.StatsProjector(hub.PlayersChanged)}, chronicle.Projectors(hub, mirror)...)
	projectors, err := projection.NewRunner(st.Events(), st.ProjectionStore(), st, log, defs...)
	if err != nil {
		return err
	}
	if err := projectors.RebuildChanged(ctx); err != nil {
		return err
	}
	go projectors.Run(ctx)
	go chronicle.NewJudges(st, log).Run(ctx)
	h := ingest.NewHandler(st, hub, trails, log)
	api.POST("/events", h.PostEvents, middleware.BodyLimit(maxBatchBytes))

	// Times display in the server's local zone (override with TZ, e.g. TZ=America/Chicago).
	ui, err := site.New(st, hub, trails, log, time.Local, ctx.Done())
	if err != nil {
		return err
	}
	ui.Register(e)

	log.Info("listening", "addr", cfg.ListenAddr)
	sc := echo.StartConfig{Address: cfg.ListenAddr, HideBanner: true, HidePort: true}
	if err := sc.Start(ctx, e); err != nil && !errors.Is(err, http.ErrServerClosed) {
		return err
	}
	log.Info("shut down")
	return nil
}
