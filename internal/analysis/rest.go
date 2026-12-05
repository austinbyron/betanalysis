package analysis

import (
	"sync"
	"time"

	"github.com/austinbyron/betanalysis/pkg/types"
)

// ScheduleProvider is an optional GamesProvider extension supplying every
// stored game since a time regardless of status — live, last night's game
// may not have its score yet when the morning cycle runs, but it still
// tired the team out.
type ScheduleProvider interface {
	ScheduleGames(sportKey string, since time.Time) ([]types.Game, error)
}

const (
	restLookback = 8 * 24 * time.Hour
	restCacheTTL = 10 * time.Minute
)

// RestAdjuster penalizes the side playing the second night of a
// back-to-back. Record-based estimators are blind to schedule; the NBA
// literature puts a back-to-back at roughly -1.5 to -2.5 points (~4-6% win
// probability). The shift applies per back-to-back differential, so two
// tired teams cancel out. Sport-agnostic, but only meaningful where teams
// play on consecutive days (NBA/NCAAB). Fails open: no stored history for
// the sport leaves probabilities unchanged.
type RestAdjuster struct {
	games GamesProvider
	shift float64
	loc   *time.Location

	mu    sync.Mutex
	cache map[string]restSchedule
}

type restSchedule struct {
	games   []types.Game
	builtAt time.Time
}

// NewRestAdjuster creates a rest adjuster over a games source. When games
// also implements ScheduleProvider (Postgres does), unscored games count.
func NewRestAdjuster(games GamesProvider, shift float64) *RestAdjuster {
	loc, err := time.LoadLocation("America/New_York")
	if err != nil {
		loc = time.UTC
	}
	return &RestAdjuster{games: games, shift: shift, loc: loc, cache: make(map[string]restSchedule)}
}

// Name implements GameAdjuster
func (r *RestAdjuster) Name() string { return "rest" }

// Adjust implements GameAdjuster
func (r *RestAdjuster) Adjust(game types.Game, homeProb, awayProb float64) (float64, float64) {
	if r.games == nil || r.shift == 0 {
		return homeProb, awayProb
	}
	history := r.history(game.SportKey)
	homeDays, homeOK := r.daysSincePrevious(history, game, game.HomeTeam)
	awayDays, awayOK := r.daysSincePrevious(history, game, game.AwayTeam)
	if !homeOK && !awayOK {
		return homeProb, awayProb // no history either side: fail open
	}
	diff := b2b(awayDays, awayOK) - b2b(homeDays, homeOK)
	if diff == 0 {
		return homeProb, awayProb
	}
	home := clamp(homeProb+r.shift*diff, 0.01, 0.99)
	return normalizePair(home, 1-home)
}

// b2b is 1 when the team played the previous calendar day
func b2b(days int, ok bool) float64 {
	if ok && days == 1 {
		return 1
	}
	return 0
}

// RestDays reports calendar days (Eastern) since each team's previous
// stored game, ok=false when none is within the lookback. For display.
func (r *RestAdjuster) RestDays(game types.Game) (homeDays int, homeOK bool, awayDays int, awayOK bool) {
	history := r.history(game.SportKey)
	homeDays, homeOK = r.daysSincePrevious(history, game, game.HomeTeam)
	awayDays, awayOK = r.daysSincePrevious(history, game, game.AwayTeam)
	return
}

// daysSincePrevious scans history (oldest first) backwards for the team's
// latest game before this one, within the lookback window.
func (r *RestAdjuster) daysSincePrevious(history []types.Game, game types.Game, team string) (int, bool) {
	for i := len(history) - 1; i >= 0; i-- {
		g := history[i]
		if g.ID == game.ID || !g.CommenceTime.Before(game.CommenceTime) {
			continue
		}
		if game.CommenceTime.Sub(g.CommenceTime) > restLookback {
			break
		}
		if g.HomeTeam == team || g.AwayTeam == team {
			return civilDays(g.CommenceTime.In(r.loc), game.CommenceTime.In(r.loc)), true
		}
	}
	return 0, false
}

// civilDays counts calendar-date boundaries between two local times
func civilDays(from, to time.Time) int {
	f := time.Date(from.Year(), from.Month(), from.Day(), 0, 0, 0, 0, time.UTC)
	t := time.Date(to.Year(), to.Month(), to.Day(), 0, 0, 0, 0, time.UTC)
	return int(t.Sub(f).Hours() / 24)
}

// history returns the sport's recent games, oldest first. Replays (a
// versioned source) are read fresh every call; live sources cache briefly.
func (r *RestAdjuster) history(sportKey string) []types.Game {
	if _, replay := r.games.(versionedGames); replay {
		games, err := r.games.FinishedGames(sportKey)
		if err != nil {
			return nil
		}
		return games
	}

	r.mu.Lock()
	defer r.mu.Unlock()
	if c, ok := r.cache[sportKey]; ok && time.Since(c.builtAt) < restCacheTTL {
		return c.games
	}

	var games []types.Game
	var err error
	if sp, ok := r.games.(ScheduleProvider); ok {
		games, err = sp.ScheduleGames(sportKey, time.Now().Add(-restLookback))
	} else {
		games, err = r.games.FinishedGames(sportKey)
	}
	if err != nil {
		games = nil // fail open; retried after the TTL
	}
	r.cache[sportKey] = restSchedule{games: games, builtAt: time.Now()}
	return games
}
