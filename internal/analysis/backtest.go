package analysis

import (
	"fmt"
	"time"

	"github.com/austinbyron/betanalysis/internal/config"
	"github.com/austinbyron/betanalysis/pkg/types"
	"github.com/rs/zerolog/log"
)

// BacktestStore is the storage surface a backtest needs
type BacktestStore interface {
	GetFinishedGames(sportKey string, start, end time.Time) ([]types.Game, error)
	GetOddsForGameAt(gameID string, asOf time.Time) ([]types.GameOdds, error)
}

// BacktestResult contains the results of a backtest
type BacktestResult struct {
	ModelType     string
	TotalBets     int
	Wins          int
	Losses        int
	WinRate       float64
	TotalStaked   float64
	TotalProfit   float64
	ROI           float64
	FinalBankroll float64
	MaxDrawdown   float64
	SharpeRatio   float64
}

// replayStats is an in-memory StatsProvider built up as the backtest replays
// games chronologically, so the estimator only ever sees records that were
// known before each game — no lookahead into the team_stats table.
type replayStats struct {
	wins   map[string]int
	losses map[string]int
}

func newReplayStats() *replayStats {
	return &replayStats{wins: make(map[string]int), losses: make(map[string]int)}
}

// TeamRecord implements StatsProvider
func (r *replayStats) TeamRecord(teamName, _ string) (int, int) {
	return r.wins[teamName], r.losses[teamName]
}

func (r *replayStats) record(game types.Game) {
	winner := game.Winner()
	switch winner {
	case game.HomeTeam:
		r.wins[game.HomeTeam]++
		r.losses[game.AwayTeam]++
	case game.AwayTeam:
		r.wins[game.AwayTeam]++
		r.losses[game.HomeTeam]++
	}
}

// replayGames is an in-memory GamesProvider that grows as the backtest
// replays, so score-based models (elo) and schedule-based adjusters (rest)
// only see results from before each game. It reports a version so Elo
// rebuilds its ratings after every recorded result.
type replayGames struct {
	games map[string][]types.Game
}

func newReplayGames() *replayGames {
	return &replayGames{games: make(map[string][]types.Game)}
}

// FinishedGames implements GamesProvider (oldest first, as recorded)
func (r *replayGames) FinishedGames(sportKey string) ([]types.Game, error) {
	return r.games[sportKey], nil
}

// GamesVersion implements versionedGames
func (r *replayGames) GamesVersion(sportKey string) int {
	return len(r.games[sportKey])
}

func (r *replayGames) record(game types.Game) {
	r.games[game.SportKey] = append(r.games[game.SportKey], game)
}

// replayState bundles the replay's growing record and game history
type replayState struct {
	stats *replayStats
	games *replayGames
}

func newReplayState() replayState {
	return replayState{stats: newReplayStats(), games: newReplayGames()}
}

func (r replayState) record(game types.Game) {
	r.stats.record(game)
	r.games.record(game)
}

// RunBacktest replays stored finished games in chronological order: for each
// game it uses only the odds snapshots taken before kickoff and the team
// records accumulated so far, sizes stakes with the same Kelly logic as live
// trading, and settles against the actual result.
func RunBacktest(store BacktestStore, analysisCfg config.AnalysisConfig, tradingCfg config.TradingConfig,
	sportKey string, start, end time.Time, bankroll float64) (*BacktestResult, error) {
	return RunSelectorBacktest(store, func(stats StatsProvider, games GamesProvider) (*Selector, error) {
		estimator, err := NewEstimator(analysisCfg, stats, games)
		if err != nil {
			return nil, err
		}
		return NewSelector(estimator, "", analysisCfg.MarketWeight, tradingCfg.MinOdds, tradingCfg.MinExpectedValue), nil
	}, tradingCfg, sportKey, start, end, bankroll)
}

// SelectorBuilder constructs the selector under test on top of the replay
// stats and games providers, so callers can add adjusters or a selection
// strategy. games feeds elo and the rest adjuster with past results only.
type SelectorBuilder func(stats StatsProvider, games GamesProvider) (*Selector, error)

// marketReplayHorizon mirrors storage.UpcomingHorizonDays: live trading
// only sees games starting within eight days, so a market-strategy replay
// must not act on snapshots taken earlier than that.
const marketReplayHorizon = 8 * 24 * time.Hour

// replayHistory serves one game's already-fetched snapshots to the steam
// strategy during a replay, instead of a store round trip per snapshot.
type replayHistory []types.GameOdds

// GetOddsHistory implements OddsHistory
func (r replayHistory) GetOddsHistory(string) ([]types.GameOdds, error) { return r, nil }

// marketReplayBet walks a game's stored snapshots in order and returns the
// first bet a market strategy would have placed, as the live engine does:
// it looks at the board after every collection and bets once. Each step
// sees only the newest snapshot per book taken so far — no lookahead.
// stakeOK mirrors the engine's minimum-stake skip, after which live keeps
// looking on later cycles.
func marketReplayBet(selector *Selector, history []types.GameOdds, game types.Game, stakeOK func(*types.Bet) bool) *types.Bet {
	saved := selector.history
	selector.history = replayHistory(history)
	defer func() { selector.history = saved }()

	latest := make(map[string]types.GameOdds)
	for i := 0; i < len(history); {
		at := history[i].RetrievedAt
		if !at.Before(game.CommenceTime) {
			break
		}
		for ; i < len(history) && history[i].RetrievedAt.Equal(at); i++ {
			latest[history[i].Bookmaker] = history[i]
		}
		if game.CommenceTime.Sub(at) > marketReplayHorizon {
			continue
		}
		board := make([]types.GameOdds, 0, len(latest))
		for _, o := range latest {
			board = append(board, o)
		}
		if bet := selector.RecommendBet(game, board); bet != nil && stakeOK(bet) {
			return bet
		}
	}
	return nil
}

// RunSelectorBacktest is RunBacktest for an arbitrary selector: stakes are
// sized by the selector's own strategy (Kelly or flat), exactly as live.
// Market strategies (sniper, steam) replay every stored snapshot rather
// than the closing board, which needs a store that implements OddsHistory.
func RunSelectorBacktest(store BacktestStore, build SelectorBuilder, tradingCfg config.TradingConfig,
	sportKey string, start, end time.Time, bankroll float64) (*BacktestResult, error) {

	replay := newReplayState()
	selector, err := build(replay.stats, replay.games)
	if err != nil {
		return nil, err
	}

	var history OddsHistory
	if selector.MarketBased() {
		h, ok := store.(OddsHistory)
		if !ok {
			return nil, fmt.Errorf("strategy %s needs odds history to backtest, which this store does not provide", selector.strategy)
		}
		history = h
	}

	games, err := store.GetFinishedGames(sportKey, start, end)
	if err != nil {
		return nil, fmt.Errorf("failed to get finished games: %w", err)
	}
	if len(games) == 0 {
		return nil, fmt.Errorf("no finished games with scores stored for %s in range — run collection for a while first", sportKey)
	}

	result := BacktestResult{ModelType: selector.modelID}
	var returns []float64
	peak := bankroll
	maxDrawdown := 0.0

	for _, game := range games {
		var bet *types.Bet
		if history != nil {
			snapshots, err := history.GetOddsHistory(game.ID)
			if err != nil {
				log.Warn().Err(err).Str("game", game.ID).Msg("Skipping game: odds history lookup failed")
				replay.record(game)
				continue
			}
			roll := bankroll
			bet = marketReplayBet(selector, snapshots, game, func(b *types.Bet) bool {
				return selector.Stake(b, roll, tradingCfg) >= tradingCfg.MinStake
			})
		} else {
			odds, err := store.GetOddsForGameAt(game.ID, game.CommenceTime)
			if err != nil {
				log.Warn().Err(err).Str("game", game.ID).Msg("Skipping game: odds lookup failed")
				replay.record(game)
				continue
			}
			bet = selector.RecommendBet(game, odds)
		}
		if bet != nil {
			stake := selector.Stake(bet, bankroll, tradingCfg)
			if stake >= tradingCfg.MinStake && stake <= bankroll {
				won := (bet.Selection == types.OutcomeHome && game.Winner() == game.HomeTeam) ||
					(bet.Selection == types.OutcomeAway && game.Winner() == game.AwayTeam)

				result.TotalBets++
				result.TotalStaked += stake
				if won {
					profit := stake * (bet.Odds - 1)
					bankroll += profit
					result.TotalProfit += profit
					result.Wins++
					returns = append(returns, bet.Odds-1)
				} else {
					bankroll -= stake
					result.TotalProfit -= stake
					result.Losses++
					returns = append(returns, -1)
				}

				if bankroll > peak {
					peak = bankroll
				}
				if peak > 0 {
					if dd := (peak - bankroll) / peak; dd > maxDrawdown {
						maxDrawdown = dd
					}
				}
			}
		}

		// Learn from the result only after the betting decision
		replay.record(game)
	}

	if result.Wins+result.Losses > 0 {
		result.WinRate = float64(result.Wins) / float64(result.Wins+result.Losses) * 100
	}
	if result.TotalStaked > 0 {
		result.ROI = result.TotalProfit / result.TotalStaked * 100
	}
	result.FinalBankroll = bankroll
	result.MaxDrawdown = maxDrawdown * 100
	result.SharpeRatio = SharpeRatio(returns, 0)

	log.Info().
		Str("model", result.ModelType).
		Int("games", len(games)).
		Int("bets", result.TotalBets).
		Float64("win_rate", result.WinRate).
		Float64("roi", result.ROI).
		Float64("final_bankroll", result.FinalBankroll).
		Float64("max_drawdown_pct", result.MaxDrawdown).
		Msg("Backtest complete")

	return &result, nil
}
