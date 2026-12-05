package analysis

import (
	"fmt"
	"sort"
	"strings"
	"time"

	"github.com/austinbyron/betanalysis/internal/api"
	"github.com/austinbyron/betanalysis/internal/espn"
	"github.com/austinbyron/betanalysis/pkg/types"
	"github.com/rs/zerolog/log"
)

// espnLookback is how far back the ESPN path looks for stored games still
// 'scheduled' — ESPN is free, so it reaches past the Odds API's 3-day cap
// and a missed night (ESPN down, daemon restart) heals itself.
const espnLookback = 7 * 24 * time.Hour

// TeamStore is the storage surface team-record maintenance needs.
// *storage.PostgresDB implements it.
type TeamStore interface {
	GetGameByID(id string) (*types.Game, error)
	GetGamesInWindow(sportKey string, start, end time.Time) ([]types.Game, error)
	SaveGames(games []types.Game) error
	UpdateGameScores(gameID string, homeScore, awayScore int, status string) error
	IncrementTeamStats(teamName, sportKey string, isWin, isHome bool, pointsScored, pointsAllowed float64) error
	GetTeamStats(teamName, sportKey string) (*types.TeamStats, error)
}

// ScoresClient fetches finals from The Odds API. *api.Client implements it.
type ScoresClient interface {
	GetScores(sport string, daysFrom int) ([]api.GameScore, error)
}

// ResultSource resolves a stored game to its real-world result events.
// *espn.Linker implements it.
type ResultSource interface {
	MatchupResults(game types.Game) ([]espn.Result, error)
}

// TeamStatsService maintains persistent team records in the team_stats table
// and serves them to estimators. Because the records live in Postgres,
// everything the strategies "learn" survives process restarts.
type TeamStatsService struct {
	storage TeamStore
	api     ScoresClient

	results  ResultSource // set by UseESPN
	fallback bool         // ESPN unreadable for a sport -> Odds API scores
	now      func() time.Time
}

// NewTeamStatsService creates a team stats service reading finals from The
// Odds API; UseESPN switches it to ESPN's free scoreboard.
func NewTeamStatsService(db TeamStore, client ScoresClient) *TeamStatsService {
	return &TeamStatsService{
		storage: db,
		api:     client,
		now:     func() time.Time { return time.Now().UTC() },
	}
}

// UseESPN makes UpdateTeamStats read finals from ESPN instead of spending
// Odds API credits. With fallback, a sport whose ESPN scoreboard can't be
// read at all (or has no ESPN mapping) falls back to the Odds API scores
// endpoint for that run.
func (s *TeamStatsService) UseESPN(results ResultSource, fallback bool) *TeamStatsService {
	s.results = results
	s.fallback = fallback
	return s
}

// UpdateTeamStats marks finished games and updates each team's persistent
// record, from ESPN when configured, else The Odds API.
func (s *TeamStatsService) UpdateTeamStats(sportKey string) error {
	if s.results == nil {
		return s.updateFromOddsAPI(sportKey)
	}
	err := s.updateFromESPN(sportKey)
	if err == nil {
		return nil
	}
	if !s.fallback || s.api == nil {
		return err
	}
	log.Warn().Err(err).Str("sport", sportKey).Msg("ESPN scores unavailable; falling back to The Odds API")
	return s.updateFromOddsAPI(sportKey)
}

// updateFromOddsAPI fetches recent scores, marks games finished, and
// updates each team's persistent record.
func (s *TeamStatsService) updateFromOddsAPI(sportKey string) error {
	log.Info().Str("sport", sportKey).Msg("Updating team statistics")

	scores, err := s.api.GetScores(sportKey, 3)
	if err != nil {
		return err
	}

	updated := 0
	for _, score := range scores {
		if !score.Completed {
			continue
		}

		// The scores endpoint returns games completed up to 3 days back and
		// this runs hourly — only count each game's result once.
		existing, err := s.storage.GetGameByID(score.GameID)
		if err != nil {
			log.Error().Err(err).Str("game", score.GameID).Msg("Failed to look up game")
			continue
		}
		if existing != nil && existing.IsFinished() {
			continue
		}
		if existing == nil {
			// Never collected (e.g. odds were fetched after kickoff) — store
			// it so the historical record is complete.
			game := types.Game{
				ID:           score.GameID,
				SportKey:     sportKey,
				CommenceTime: score.CommenceTime,
				HomeTeam:     score.HomeTeam,
				AwayTeam:     score.AwayTeam,
				Status:       "scheduled",
			}
			if err := s.storage.SaveGames([]types.Game{game}); err != nil {
				log.Error().Err(err).Str("game", score.GameID).Msg("Failed to save game")
				continue
			}
		}

		game := types.Game{ID: score.GameID, SportKey: sportKey, HomeTeam: score.HomeTeam, AwayTeam: score.AwayTeam}
		if s.recordFinal(game, score.HomeScore, score.AwayScore) {
			updated++
		}
	}

	log.Info().Str("sport", sportKey).Int("games_updated", updated).Msg("Team stats updated")

	return nil
}

// updateFromESPN finishes stored games that ESPN reports final. Unlike the
// Odds API path it cannot discover games we never collected — ESPN event
// ids aren't ours — so only stored 'scheduled' games are resolved.
//
// The Odds API reissues an event id when a game is rescheduled, so two
// stored games can share one real matchup on a day. Each ESPN final is
// claimed at most once: finished games claim the events nearest their
// start first, then scheduled games take what is left, nearest first.
// The orphaned id stays 'scheduled' for the reconciler, as before.
//
// It errors only when no ESPN lookup for the sport succeeded, so the
// caller can fall back; individual misses just wait for the next run.
func (s *TeamStatsService) updateFromESPN(sportKey string) error {
	if !espn.Supports(sportKey) {
		return fmt.Errorf("%w: %s", espn.ErrUnsupportedSport, sportKey)
	}
	now := s.now()
	games, err := s.storage.GetGamesInWindow(sportKey, now.Add(-espnLookback), now)
	if err != nil {
		return err
	}

	// Group by ET date + matchup (feed spelling is stable within a feed)
	type group struct{ finished, scheduled []types.Game }
	groups := make(map[string]*group)
	var order []string
	for _, g := range games {
		key := g.CommenceTime.In(scoreboardZone).Format("20060102") + "|" + strings.ToLower(g.AwayTeam+"|"+g.HomeTeam)
		gr, ok := groups[key]
		if !ok {
			gr = &group{}
			groups[key] = gr
			order = append(order, key)
		}
		switch g.Status {
		case "finished":
			gr.finished = append(gr.finished, g)
		case "scheduled":
			gr.scheduled = append(gr.scheduled, g)
		}
	}

	lookups, failures, updated := 0, 0, 0
	var lastErr error
	for _, key := range order {
		gr := groups[key]
		if len(gr.scheduled) == 0 {
			continue
		}
		lookups++
		results, err := s.results.MatchupResults(gr.scheduled[0])
		if err != nil {
			failures++
			lastErr = err
			continue
		}
		var finals []espn.Result
		for _, r := range results {
			if r.Status == espn.ResultFinal {
				finals = append(finals, r)
			}
		}
		finals = claimNearest(finals, gr.finished, nil) // already counted
		claimNearest(finals, gr.scheduled, func(g types.Game, r espn.Result) {
			if s.recordFinal(g, r.HomeScore, r.AwayScore) {
				updated++
			}
		})
	}

	log.Info().Str("sport", sportKey).Str("source", "espn").Int("matchups", lookups).
		Int("failed", failures).Int("games_updated", updated).Msg("Team stats updated")

	if lookups > 0 && failures == lookups {
		return fmt.Errorf("ESPN scoreboard unreadable for %s: %w", sportKey, lastErr)
	}
	return nil
}

// claimNearest pairs games with results by smallest start-time gap, one
// result per game, calls assign for each pair (when non-nil), and returns
// the unclaimed results.
func claimNearest(results []espn.Result, games []types.Game, assign func(types.Game, espn.Result)) []espn.Result {
	type pair struct {
		g, r int
		gap  time.Duration
	}
	var pairs []pair
	for gi, g := range games {
		for ri, r := range results {
			gap := r.StartTime.Sub(g.CommenceTime)
			if gap < 0 {
				gap = -gap
			}
			pairs = append(pairs, pair{gi, ri, gap})
		}
	}
	sort.SliceStable(pairs, func(i, j int) bool { return pairs[i].gap < pairs[j].gap })
	usedG := make(map[int]bool)
	usedR := make(map[int]bool)
	for _, p := range pairs {
		if usedG[p.g] || usedR[p.r] {
			continue
		}
		usedG[p.g], usedR[p.r] = true, true
		if assign != nil {
			assign(games[p.g], results[p.r])
		}
	}
	var left []espn.Result
	for ri, r := range results {
		if !usedR[ri] {
			left = append(left, r)
		}
	}
	return left
}

// recordFinal marks a game finished with its score and credits both teams'
// records. It reports whether the game was marked.
func (s *TeamStatsService) recordFinal(game types.Game, homeScore, awayScore int) bool {
	if err := s.storage.UpdateGameScores(game.ID, homeScore, awayScore, "finished"); err != nil {
		log.Error().Err(err).Str("game", game.ID).Msg("Failed to update game scores")
		return false
	}

	homeWon := homeScore > awayScore
	awayWon := awayScore > homeScore

	if err := s.storage.IncrementTeamStats(game.HomeTeam, game.SportKey, homeWon, true, float64(homeScore), float64(awayScore)); err != nil {
		log.Error().Err(err).Str("team", game.HomeTeam).Msg("Failed to update home team stats")
	}

	if err := s.storage.IncrementTeamStats(game.AwayTeam, game.SportKey, awayWon, false, float64(awayScore), float64(homeScore)); err != nil {
		log.Error().Err(err).Str("team", game.AwayTeam).Msg("Failed to update away team stats")
	}
	return true
}

// scoreboardZone is the zone ESPN dates its scoreboards in
var scoreboardZone = func() *time.Location {
	loc, err := time.LoadLocation("America/New_York")
	if err != nil {
		return time.UTC
	}
	return loc
}()

// TeamRecord implements StatsProvider from the team_stats table
func (s *TeamStatsService) TeamRecord(teamName, sportKey string) (wins, losses int) {
	stats, err := s.storage.GetTeamStats(teamName, sportKey)
	if err != nil {
		log.Error().Err(err).Str("team", teamName).Msg("Failed to get team stats")
		return 0, 0
	}
	if stats == nil {
		return 0, 0
	}
	return stats.Wins, stats.Losses
}
