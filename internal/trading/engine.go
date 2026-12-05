package trading

import (
	"fmt"
	"math"
	"sort"
	"time"

	"github.com/austinbyron/betanalysis/internal/analysis"
	"github.com/austinbyron/betanalysis/internal/config"
	"github.com/austinbyron/betanalysis/pkg/types"
	"github.com/rs/zerolog/log"
)

// Store is the storage surface the trading engine and settler need. It is an
// interface so tests can run against a fake instead of a live Postgres.
type Store interface {
	GetUpcomingGames(sportKey string) ([]types.Game, error)
	GetGameByID(id string) (*types.Game, error)
	GetOddsForGame(gameID string) ([]types.GameOdds, error)
	GetPortfolio(id string) (*types.Portfolio, error)
	CreatePortfolio(portfolio types.Portfolio) error
	ApplyPortfolioDelta(id string, delta types.PortfolioDelta) error
	PlaceBet(bet types.Bet) error
	BetExists(portfolioID, gameID string) (bool, error)
	GetPendingBets() ([]types.Bet, error)
	SettleBet(bet types.Bet, delta types.PortfolioDelta) error
	RecordPreviewBet(pb types.PreviewBet) error
	GetPendingPreviewBets() ([]types.PreviewBet, error)
	SettlePreviewBet(pb types.PreviewBet) error
	GetPendingConsensusPicks() ([]types.ConsensusPick, error)
	SettleConsensusPick(cp types.ConsensusPick) error
	GetStaleScheduledGames(before time.Time) ([]types.Game, error)
	UpdateGameScores(gameID string, homeScore, awayScore int, status string) error
}

// Engine handles paper trading operations
type Engine struct {
	store    Store
	selector *analysis.Selector
	config   config.TradingConfig
}

// NewEngine creates a new trading engine
func NewEngine(store Store, selector *analysis.Selector, cfg config.TradingConfig) *Engine {
	return &Engine{
		store:    store,
		selector: selector,
		config:   cfg,
	}
}

// RunTradingCycle executes one trading cycle
func (e *Engine) RunTradingCycle(sport string) error {
	log.Info().Str("sport", sport).Str("model", e.config.ModelName).Msg("Running trading cycle")

	games, err := e.store.GetUpcomingGames(sport)
	if err != nil {
		return fmt.Errorf("failed to get games: %w", err)
	}

	portfolio, err := e.store.GetPortfolio(e.config.PortfolioID)
	if err != nil {
		return fmt.Errorf("failed to get portfolio: %w", err)
	}
	if portfolio == nil {
		name := e.config.ModelName
		if name == "" {
			name = "Default Portfolio"
		}
		portfolio = &types.Portfolio{
			ID:              e.config.PortfolioID,
			Name:            name,
			Balance:         e.config.InitialBankroll,
			InitialBankroll: e.config.InitialBankroll,
		}
		if err := e.store.CreatePortfolio(*portfolio); err != nil {
			return fmt.Errorf("failed to create portfolio: %w", err)
		}
	}

	// The portfolio snapshot is only for stake sizing; all persisted changes
	// go through an atomic delta so a concurrently-running settler can't be
	// overwritten (the daemon fires both on the same tick every hour).
	// Pass 1: collect every recommendation. Pass 2 places them best-EV
	// first, so the per-cycle exposure cap (when set) keeps the strongest
	// edges of a whole-week slate instead of whichever games list first.
	type candidate struct {
		game types.Game
		bet  *types.Bet
	}
	var candidates []candidate
	for _, game := range games {
		// One bet per game per portfolio — cycles run every 30 minutes and
		// must not re-bet games they already acted on.
		exists, err := e.store.BetExists(portfolio.ID, game.ID)
		if err != nil {
			log.Error().Err(err).Str("game", game.ID).Msg("Failed to check existing bets")
			continue
		}
		if exists {
			continue
		}

		odds, err := e.store.GetOddsForGame(game.ID)
		if err != nil {
			log.Error().Err(err).Str("game", game.ID).Msg("Failed to get odds")
			continue
		}

		bet, preview := e.selector.RecommendBoth(game, odds)
		if bet == nil {
			if preview != nil {
				e.recordPreview(game, preview, portfolio.Balance)
			}
			continue
		}
		candidates = append(candidates, candidate{game: game, bet: bet})
	}
	sort.SliceStable(candidates, func(i, j int) bool {
		if candidates[i].bet.ExpectedValue != candidates[j].bet.ExpectedValue {
			return candidates[i].bet.ExpectedValue > candidates[j].bet.ExpectedValue
		}
		return candidates[i].game.CommenceTime.Before(candidates[j].game.CommenceTime)
	})

	// The cap is a fraction of the balance at cycle start; stakes size off
	// the running balance exactly as before.
	budget := math.Inf(1)
	if e.config.MaxCycleExposure > 0 {
		budget = portfolio.Balance * e.config.MaxCycleExposure
	}

	var delta types.PortfolioDelta
	betsPlaced := 0
	capped := 0
	for _, cand := range candidates {
		game, bet := cand.game, cand.bet
		if budget < e.config.MinStake {
			capped++
			continue
		}

		// Size the stake with the same probability the EV was computed from.
		// A stake below the minimum means the edge is marginal — skip the
		// bet rather than rounding the stake up.
		stake := e.selector.Stake(bet, portfolio.Balance, e.config)
		if stake < e.config.MinStake {
			log.Debug().Str("game", game.ID).Float64("stake", stake).Msg("Stake below minimum, skipping")
			continue
		}
		if stake > portfolio.Balance {
			log.Warn().Float64("balance", portfolio.Balance).Float64("stake", stake).Msg("Insufficient balance")
			continue
		}
		// The bet that crosses the cap is trimmed to what is left; every
		// lower-EV bet after it is skipped.
		if stake > budget {
			stake = math.Floor(budget*100) / 100
		}

		bet.PortfolioID = portfolio.ID
		bet.Stake = stake
		bet.PotentialWin = stake * (bet.Odds - 1)

		if err := e.store.PlaceBet(*bet); err != nil {
			log.Error().Err(err).Str("game", game.ID).Msg("Failed to place bet")
			continue
		}

		budget -= stake
		portfolio.Balance -= stake
		delta.Balance -= stake
		delta.TotalWagered += stake
		delta.ActiveBetsCount++
		delta.ActiveBetsValue += stake
		delta.BetsPlaced++

		log.Info().
			Str("game", game.ID).
			Str("selection", bet.Selection).
			Float64("odds", bet.Odds).
			Float64("stake", stake).
			Float64("ev", bet.ExpectedValue).
			Float64("probability", bet.Probability).
			Msg("Bet placed")

		betsPlaced++
	}
	if capped > 0 {
		log.Info().Int("skipped", capped).Float64("max_cycle_exposure", e.config.MaxCycleExposure).
			Str("model", e.config.ModelName).Msg("Cycle exposure cap reached; lower-EV bets skipped")
	}

	if betsPlaced > 0 {
		if err := e.store.ApplyPortfolioDelta(portfolio.ID, delta); err != nil {
			return fmt.Errorf("failed to update portfolio: %w", err)
		}
	}

	log.Info().Int("bets_placed", betsPlaced).Float64("balance", portfolio.Balance).Str("model", e.config.ModelName).Msg("Trading cycle complete")

	return nil
}

// recordPreview stores the pick the warmup gate suppressed, sized as if it
// were real so the stake gate still applies. First write per (model, game)
// wins; the store ignores repeats, so re-sampling cycles can't rewrite it.
func (e *Engine) recordPreview(game types.Game, preview *types.Bet, bankroll float64) {
	stake := e.selector.Stake(preview, bankroll, e.config)
	if stake < e.config.MinStake {
		return
	}

	pb := types.PreviewBet{
		GameID:        game.ID,
		ModelID:       preview.ModelID,
		Selection:     preview.Selection,
		MarketType:    preview.MarketType,
		Bookmaker:     preview.Bookmaker,
		Odds:          preview.Odds,
		Stake:         stake,
		Probability:   preview.Probability,
		ExpectedValue: preview.ExpectedValue,
		Confidence:    e.selector.Confidence(game),
		Status:        types.BetStatusPending,
	}
	if err := e.store.RecordPreviewBet(pb); err != nil {
		log.Error().Err(err).Str("game", game.ID).Str("model", pb.ModelID).Msg("Failed to record preview bet")
	}
}

// Report returns the current portfolio state
func (e *Engine) Report(portfolioID string) (*types.Portfolio, error) {
	portfolio, err := e.store.GetPortfolio(portfolioID)
	if err != nil {
		return nil, fmt.Errorf("failed to get portfolio: %w", err)
	}
	if portfolio == nil {
		return nil, fmt.Errorf("portfolio %s not found", portfolioID)
	}
	return portfolio, nil
}

// Settler handles bet settlement
type Settler struct {
	store Store
}

// NewSettler creates a new settler
func NewSettler(store Store) *Settler {
	return &Settler{store: store}
}

// SettleBets settles all completed bets. Each bet and its portfolio update
// are persisted in a single transaction.
func (s *Settler) SettleBets() error {
	log.Info().Msg("Settling bets")

	bets, err := s.store.GetPendingBets()
	if err != nil {
		return fmt.Errorf("failed to get pending bets: %w", err)
	}

	settled := 0
	for _, bet := range bets {
		game, err := s.store.GetGameByID(bet.GameID)
		if err != nil {
			log.Error().Err(err).Str("bet", bet.ID).Msg("Failed to get game")
			continue
		}
		if game == nil || !game.IsFinished() {
			continue
		}

		settledBet, err := settleAgainst(s.store, bet, game)
		if err != nil {
			log.Error().Err(err).Str("bet", bet.ID).Msg("Failed to settle bet")
			continue
		}

		log.Info().
			Str("bet", settledBet.ID).
			Str("status", settledBet.Status).
			Float64("payout", *settledBet.ActualWin).
			Msg("Bet settled")

		settled++
	}

	log.Info().Int("settled", settled).Msg("Settlement complete")

	if err := s.settlePreviews(); err != nil {
		return err
	}
	return s.settleConsensusPicks()
}

// settlePreviews resolves finished preview bets. Previews move no money —
// no portfolio delta, just a would-be payout for the shadow record.
func (s *Settler) settlePreviews() error {
	previews, err := s.store.GetPendingPreviewBets()
	if err != nil {
		return fmt.Errorf("failed to get pending preview bets: %w", err)
	}

	settled := 0
	for _, pb := range previews {
		game, err := s.store.GetGameByID(pb.GameID)
		if err != nil {
			log.Error().Err(err).Str("preview", pb.ID).Msg("Failed to get game")
			continue
		}
		if game == nil || !game.IsFinished() {
			continue
		}

		if err := settlePreviewAgainst(s.store, pb, game); err != nil {
			log.Error().Err(err).Str("preview", pb.ID).Msg("Failed to settle preview bet")
			continue
		}
		settled++
	}

	if settled > 0 {
		log.Info().Int("settled", settled).Msg("Preview settlement complete")
	}
	return nil
}

// settleConsensusPicks grades finished consensus-record rows. Like
// previews they move no money — the record is a lens on the shortlist.
func (s *Settler) settleConsensusPicks() error {
	picks, err := s.store.GetPendingConsensusPicks()
	if err != nil {
		return fmt.Errorf("failed to get pending consensus picks: %w", err)
	}

	settled := 0
	for _, cp := range picks {
		game, err := s.store.GetGameByID(cp.GameID)
		if err != nil {
			log.Error().Err(err).Str("consensus_pick", cp.GameID).Msg("Failed to get game")
			continue
		}
		if game == nil || !game.IsFinished() {
			continue
		}

		if err := settleConsensusAgainst(s.store, cp, game); err != nil {
			log.Error().Err(err).Str("consensus_pick", cp.GameID).Msg("Failed to settle consensus pick")
			continue
		}
		settled++
	}

	if settled > 0 {
		log.Info().Int("settled", settled).Msg("Consensus pick settlement complete")
	}
	return nil
}

// settleAgainst persists the outcome of one pending bet against a decided
// game and applies the portfolio delta. Returns the settled bet.
func settleAgainst(store Store, bet types.Bet, game *types.Game) (types.Bet, error) {
	won := selectionWon(bet.Selection, game)

	var payout float64
	if won {
		payout = bet.Stake + bet.PotentialWin
		bet.Status = types.BetStatusWon
	} else {
		payout = 0
		bet.Status = types.BetStatusLost
	}

	now := time.Now()
	bet.ActualWin = &payout
	bet.SettledAt = &now

	delta := types.PortfolioDelta{
		Balance:         payout,
		TotalProfitLoss: payout - bet.Stake,
		ActiveBetsCount: -1,
		ActiveBetsValue: -bet.Stake,
	}
	if won {
		delta.BetsWon = 1
	} else {
		delta.BetsLost = 1
	}

	return bet, store.SettleBet(bet, delta)
}

// settlePreviewAgainst resolves one pending preview against a decided
// game. Previews move no money — just the shadow record's would-be payout.
func settlePreviewAgainst(store Store, pb types.PreviewBet, game *types.Game) error {
	var payout float64
	if selectionWon(pb.Selection, game) {
		payout = pb.Stake * pb.Odds
		pb.Status = types.BetStatusWon
	} else {
		payout = 0
		pb.Status = types.BetStatusLost
	}

	now := time.Now()
	pb.Payout = &payout
	pb.SettledAt = &now

	return store.SettlePreviewBet(pb)
}

// settleConsensusAgainst grades one consensus pick against a decided game
// at its recorded best odds and flat notional stake.
func settleConsensusAgainst(store Store, cp types.ConsensusPick, game *types.Game) error {
	var pnl float64
	if selectionWon(cp.Selection, game) {
		pnl = cp.Stake * (cp.BestOdds - 1)
		cp.Status = types.BetStatusWon
	} else {
		pnl = -cp.Stake
		cp.Status = types.BetStatusLost
	}

	now := time.Now()
	cp.Pnl = &pnl
	cp.SettledAt = &now

	return store.SettleConsensusPick(cp)
}

// selectionWon reports whether a moneyline selection won a finished game
func selectionWon(selection string, game *types.Game) bool {
	switch selection {
	case types.OutcomeHome:
		return game.Winner() == game.HomeTeam
	case types.OutcomeAway:
		return game.Winner() == game.AwayTeam
	case types.OutcomeDraw:
		return game.Winner() == ""
	}
	return false
}
