package store

import (
	"context"
	"embed"
	"errors"
	"fmt"

	"github.com/golang-migrate/migrate/v4"
	pgxmigrate "github.com/golang-migrate/migrate/v4/database/pgx/v5"
	"github.com/golang-migrate/migrate/v4/source/iofs"
	"github.com/jackc/pgx/v5/stdlib"
)

//go:embed migrations/*.sql
var migrationsFS embed.FS

// Migrate applies any pending migrations from migrations/ (golang-migrate format:
// NNNNNN_name.up.sql / .down.sql). golang-migrate takes an advisory lock, so instances starting
// at the same time don't race.
func (s *Store) Migrate(ctx context.Context) error {
	src, err := iofs.New(migrationsFS, "migrations")
	if err != nil {
		return fmt.Errorf("loading migrations: %w", err)
	}

	// A dedicated database/sql handle on the same connection settings (golang-migrate speaks
	// database/sql, not pgxpool). Closing the migrator closes it, leaving the pool untouched.
	db := stdlib.OpenDB(*s.pool.Config().ConnConfig.Copy())
	driver, err := pgxmigrate.WithInstance(db, &pgxmigrate.Config{})
	if err != nil {
		db.Close()
		return fmt.Errorf("preparing migrations: %w", err)
	}
	m, err := migrate.NewWithInstance("iofs", src, "pgx5", driver)
	if err != nil {
		db.Close()
		return fmt.Errorf("preparing migrations: %w", err)
	}
	defer m.Close()

	// golang-migrate has no context support; stop it between migrations if ctx is cancelled.
	stop := context.AfterFunc(ctx, func() { m.GracefulStop <- true })
	defer stop()

	if err := m.Up(); err != nil && !errors.Is(err, migrate.ErrNoChange) {
		return fmt.Errorf("applying migrations: %w", err)
	}
	// Monotonic owns the event log, and the projector_state table its projectors keep their
	// cursors in.
	if err := s.events.Migrate(ctx); err != nil {
		return fmt.Errorf("applying monotonic migrations: %w", err)
	}
	if err := s.ProjectorBackend().Migrate(ctx); err != nil {
		return fmt.Errorf("applying monotonic migrations: %w", err)
	}
	return nil
}
