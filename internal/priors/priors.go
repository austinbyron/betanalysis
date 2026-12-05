// Package priors seeds per-team Beta priors from last season's final
// standings, so a new season doesn't start every team at 50/50 and the
// warmup gate doesn't hold every model silent for weeks.
package priors

import (
	"fmt"
	"math"
	"time"

	"github.com/austinbyron/betanalysis/internal/espn"
	"github.com/austinbyron/betanalysis/pkg/types"
	"github.com/rs/zerolog/log"
)

// DefaultPseudoGames is the prior strength: a seeded team starts as if it
// had already played this many games at its regressed win rate.
const DefaultPseudoGames = 16.0

// regression pulls last season's win rate 1/3 of the way back to .500 —
// rosters turn over, luck doesn't repeat.
const regression = 1.0 / 3.0

// Store is the storage surface seeding needs
type Store interface {
	SeedTeamPrior(prior types.TeamPrior) error
	CountFinishedGames(sportKey string) (int, error)
	HasTeamPriors(sportKey string) (bool, error)
}

// StandingsProvider supplies a season's final records (ESPN in production)
type StandingsProvider interface {
	Standings(sportKey string, season int) ([]espn.TeamRecord, error)
}

// SeedFromSeason seeds priors for a sport from one season's standings:
// p = 0.5*r + winPct*(1-r) with r = 1/3, then alpha = p*K, beta = (1-p)*K.
// Returns the number of teams seeded. Reseeding upserts.
func SeedFromSeason(store Store, standings StandingsProvider, sportKey string, season int, pseudoGames float64) (int, error) {
	if pseudoGames <= 0 {
		pseudoGames = DefaultPseudoGames
	}

	records, err := standings.Standings(sportKey, season)
	if err != nil {
		return 0, err
	}

	source := fmt.Sprintf("espn-standings-%d", season)
	seeded := 0
	for _, r := range records {
		winPct := float64(r.Wins) / float64(r.Wins+r.Losses)
		p := 0.5*regression + winPct*(1-regression)
		p = math.Max(0.05, math.Min(0.95, p))

		prior := types.TeamPrior{
			TeamName:    r.Name,
			SportKey:    sportKey,
			PriorWins:   p * pseudoGames,
			PriorLosses: (1 - p) * pseudoGames,
			Source:      source,
		}
		if err := store.SeedTeamPrior(prior); err != nil {
			return seeded, fmt.Errorf("failed to seed %s: %w", r.Name, err)
		}
		seeded++
	}

	return seeded, nil
}

// spansYears lists sports whose seasons straddle New Year and are named by
// the year they end in (ESPN season 2027 = the 2026-27 NBA season).
var spansYears = map[string]bool{
	"basketball_nba":   true,
	"basketball_ncaab": true,
	"icehockey_nhl":    true,
}

// Seasons returns the ESPN season to seed priors from (the most recently
// completed one) and, for sports that may already be under way when they
// are added, the current season (0 when there is none to catch up on).
// Football and baseball keep the calendar rule: last season = year - 1.
func Seasons(sportKey string, now time.Time) (last, current int) {
	if !spansYears[sportKey] {
		return now.Year() - 1, 0
	}
	if now.Month() >= time.July {
		return now.Year(), now.Year() + 1
	}
	return now.Year() - 1, now.Year()
}

// SeedWithCurrent seeds priors from last season's regressed records (as
// SeedFromSeason) plus the current season's record so far, counted at full
// weight — a sport joined mid-season (NBA in December) shouldn't rate a
// 20-3 team by last year alone. Games recorded from here on accumulate in
// team_stats on top, so the current-season part is never double counted.
// A failed current-season fetch falls back to last season only; a team
// new to the standings gets an even prior plus its record so far.
func SeedWithCurrent(store Store, standings StandingsProvider, sportKey string, last, current int, pseudoGames float64) (int, error) {
	if pseudoGames <= 0 {
		pseudoGames = DefaultPseudoGames
	}

	records, err := standings.Standings(sportKey, last)
	if err != nil {
		return 0, err
	}
	var now []espn.TeamRecord
	if current > 0 {
		now, err = standings.Standings(sportKey, current)
		if err != nil {
			log.Warn().Err(err).Str("sport", sportKey).Int("season", current).
				Msg("Current-season standings unavailable; seeding from last season only")
			now = nil
		}
	}

	type prior struct{ wins, losses float64 }
	priors := make(map[string]prior, len(records))
	var order []string
	for _, r := range records {
		winPct := float64(r.Wins) / float64(r.Wins+r.Losses)
		p := 0.5*regression + winPct*(1-regression)
		p = math.Max(0.05, math.Min(0.95, p))
		if _, dup := priors[r.Name]; !dup {
			order = append(order, r.Name)
		}
		priors[r.Name] = prior{p * pseudoGames, (1 - p) * pseudoGames}
	}
	source := fmt.Sprintf("espn-standings-%d", last)
	if len(now) > 0 {
		source = fmt.Sprintf("espn-standings-%d+%d", last, current)
	}
	for _, r := range now {
		base, ok := priors[r.Name]
		if !ok {
			base = prior{pseudoGames / 2, pseudoGames / 2}
			order = append(order, r.Name)
		}
		priors[r.Name] = prior{base.wins + float64(r.Wins), base.losses + float64(r.Losses)}
	}

	seeded := 0
	for _, name := range order {
		p := priors[name]
		if err := store.SeedTeamPrior(types.TeamPrior{
			TeamName: name, SportKey: sportKey,
			PriorWins: p.wins, PriorLosses: p.losses, Source: source,
		}); err != nil {
			return seeded, fmt.Errorf("failed to seed %s: %w", name, err)
		}
		seeded++
	}
	return seeded, nil
}

// AutoSeed seeds every configured sport that is cold — no finished games
// recorded and no priors yet. This is the season-expansion hook: add a
// sport to config, deploy, and its teams start at last season's regressed
// strength instead of 50/50 — plus, for seasons that straddle New Year
// (basketball), the current season's record so far, since those sports are
// usually added mid-season. Sports already playing (or already seeded)
// are left alone, and every failure is logged and skipped — a dead ESPN
// endpoint must never stop the daemon.
func AutoSeed(store Store, standings StandingsProvider, sports []string, now time.Time) {
	for _, sport := range sports {
		season, current := Seasons(sport, now)
		games, err := store.CountFinishedGames(sport)
		if err != nil {
			log.Error().Err(err).Str("sport", sport).Msg("Prior auto-seed: game count failed")
			continue
		}
		if games > 0 {
			continue // the sport has real records; priors would be noise
		}
		has, err := store.HasTeamPriors(sport)
		if err != nil {
			log.Error().Err(err).Str("sport", sport).Msg("Prior auto-seed: priors check failed")
			continue
		}
		if has {
			continue
		}

		seeded, err := SeedWithCurrent(store, standings, sport, season, current, DefaultPseudoGames)
		if err != nil {
			log.Warn().Err(err).Str("sport", sport).Msg("Prior auto-seed failed; models start cold")
			continue
		}
		log.Info().Str("sport", sport).Int("teams", seeded).Int("season", season).Int("current_season", current).
			Msg("Auto-seeded team priors from last season's standings")
	}
}
