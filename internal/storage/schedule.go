package storage

import (
	"context"
	"fmt"
	"time"

	"github.com/austinbyron/betanalysis/internal/config"
	"github.com/austinbyron/betanalysis/pkg/types"
	"github.com/jmoiron/sqlx"
)

// ScheduleGames returns every stored game for a sport starting at or after
// since, any status, oldest first — the rest adjuster's view of who played
// last night even before the nightly scores pull lands.
func (p *PostgresDB) ScheduleGames(sportKey string, since time.Time) ([]types.Game, error) {
	ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
	defer cancel()

	var games []types.Game
	query := `
		SELECT id, sport_key, home_team, away_team, commence_time, status,
			home_score, away_score, created_at, updated_at
		FROM games
		WHERE sport_key = $1 AND commence_time >= $2
			AND status NOT IN ('postponed', 'superseded', 'canceled')
		ORDER BY commence_time ASC
	`

	if err := p.db.SelectContext(ctx, &games, query, sportKey, since); err != nil {
		return nil, fmt.Errorf("failed to get schedule games: %w", err)
	}

	return games, nil
}

// NewPostgresReadOnly connects with default_transaction_read_only=on so
// every statement on every pooled connection is refused by the server if
// it would write — for analysis commands run against production.
func NewPostgresReadOnly(cfg config.DatabaseConfig) (*PostgresDB, error) {
	dsn := fmt.Sprintf("host=%s port=%d dbname=%s user=%s password=%s sslmode=%s default_transaction_read_only=on",
		cfg.Host, cfg.Port, cfg.Name, cfg.User, cfg.Password, cfg.SSLMode)
	db, err := sqlx.Connect("postgres", dsn)
	if err != nil {
		return nil, fmt.Errorf("failed to connect to database: %w", err)
	}
	db.SetMaxOpenConns(5)

	// Belt and braces: confirm the server applied the setting
	var ro string
	if err := db.Get(&ro, "SHOW default_transaction_read_only"); err != nil || ro != "on" {
		db.Close()
		return nil, fmt.Errorf("read-only session not confirmed (got %q): %v", ro, err)
	}
	return &PostgresDB{db: db}, nil
}
