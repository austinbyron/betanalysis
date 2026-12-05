package analysis

import (
	"math"
	"sort"
	"time"

	"github.com/austinbyron/betanalysis/pkg/types"
	"github.com/rs/zerolog/log"
)

// Market strategies bet the odds board itself — no team model. The fair
// probability is the cross-book consensus (median of each book's de-vigged
// moneyline), and the edge is a book priced away from it (sniper) or a
// consensus that has moved since the game opened (steam).
const (
	StrategySniper = "sniper"
	StrategySteam  = "steam"
)

// Market-strategy defaults, applied when a model leaves the knob unset
const (
	DefaultMinBooks    = 4
	DefaultFreshWindow = 3 * time.Hour
	DefaultSniperEdge  = 0.02
	DefaultSteamMove   = 0.02
	DefaultSteamEdge   = 0.0
	// DefaultMarketMaxOdds caps market-strategy prices. Proportional de-vig
	// overstates longshots (books load their margin onto the underdog), so
	// "edges" above ~4.0 are mostly that bias: on three months of stored
	// lines, sniper picks priced 4.0+ won 11% against an implied 15%.
	DefaultMarketMaxOdds = 4.0
	// MaxPlausibleEdge rejects prices too good to be a stale line. An edge
	// this large against a 4+ book consensus is a data error (wrong game
	// matched, in-play line, swapped sides): historical picks above it
	// went 1 for 22.
	MaxPlausibleEdge = 0.15
)

// OddsHistory supplies every stored moneyline snapshot for a game, oldest
// first. game_odds is append-only, so this is the line's full movement.
type OddsHistory interface {
	GetOddsHistory(gameID string) ([]types.GameOdds, error)
}

// marketEstimator is the no-op estimator behind market strategies: they
// read the odds board, not team records, so there is nothing to warm up.
type marketEstimator struct{}

// NewMarketEstimator returns the placeholder estimator for market strategies
func NewMarketEstimator() Estimator { return marketEstimator{} }

func (marketEstimator) Name() string { return "market" }

func (marketEstimator) EstimateProbabilities(types.Game) (float64, float64) { return 0.5, 0.5 }

func (marketEstimator) MeanProbabilities(types.Game) (float64, float64) { return 0.5, 0.5 }

// Confidence is always full: a market strategy has no record to mature
func (marketEstimator) Confidence(types.Game) float64 { return 1 }

// WithSniperStrategy switches the selector to the stale-line rule: bet the
// single best price whose EV against the consensus of at least minBooks
// fresh books reaches minEdge. Stakes are fractional Kelly on that edge —
// the edge is an explicit probability gap, which is what Kelly sizes.
func (s *Selector) WithSniperStrategy(minBooks int, minEdge float64, fresh time.Duration) *Selector {
	s.strategy = StrategySniper
	s.minBooks = minBooks
	s.minEdge = minEdge
	s.freshWindow = fresh
	return s
}

// WithSteamStrategy switches the selector to the line-movement rule: when
// at least minBooks books have each moved their fair probability by a
// median of minMove since their first snapshot, back the side the money
// moved toward at the best fresh price, provided its EV against the latest
// consensus reaches minEdge. Stakes are a flat stakeFraction: the bet is
// that the move continues, which the near-zero EV against the current
// consensus cannot size.
func (s *Selector) WithSteamStrategy(history OddsHistory, minBooks int, minMove, minEdge, stakeFraction float64, fresh time.Duration) *Selector {
	s.strategy = StrategySteam
	s.history = history
	s.minBooks = minBooks
	s.minMove = minMove
	s.minEdge = minEdge
	s.stakeFraction = clamp(stakeFraction, 0, 1)
	s.freshWindow = fresh
	return s
}

// IsMarketStrategy reports whether a strategy name bets the odds board
// rather than an estimator
func IsMarketStrategy(strategy string) bool {
	return strategy == StrategySniper || strategy == StrategySteam
}

// MarketBased reports whether the selector ignores its estimator. Display
// code skips model-probability views for these contenders.
func (s *Selector) MarketBased() bool { return IsMarketStrategy(s.strategy) }

// FreshMoneylines reduces a game's odds to one usable moneyline per book —
// its newest snapshot — and drops books whose newest snapshot is more than
// window older than the newest of all. Feeds refresh at different cadences
// (hourly polls vs a once-a-day aggregator pull), so without the cut an
// old stored row would look like a stale live line. window <= 0 keeps all.
func FreshMoneylines(odds []types.GameOdds, window time.Duration) []types.GameOdds {
	latest := make(map[string]types.GameOdds)
	var newest time.Time
	for _, o := range odds {
		if o.MarketType != types.MarketMoneyline || o.HomeOdds == nil || o.AwayOdds == nil {
			continue
		}
		if *o.HomeOdds <= 1 || *o.AwayOdds <= 1 {
			continue
		}
		if prev, ok := latest[o.Bookmaker]; !ok || o.RetrievedAt.After(prev.RetrievedAt) {
			latest[o.Bookmaker] = o
		}
		if o.RetrievedAt.After(newest) {
			newest = o.RetrievedAt
		}
	}
	out := make([]types.GameOdds, 0, len(latest))
	for _, o := range latest {
		if window > 0 && newest.Sub(o.RetrievedAt) > window {
			continue
		}
		out = append(out, o)
	}
	// Map order is random; a stable order keeps tie-breaks deterministic
	sort.Slice(out, func(i, j int) bool { return out[i].Bookmaker < out[j].Bookmaker })
	return out
}

// ConsensusHomeProb is the median de-vigged home probability across lines.
// The median shrugs off the one off-market book the sniper is hunting.
func ConsensusHomeProb(lines []types.GameOdds) float64 {
	probs := make([]float64, 0, len(lines))
	for _, o := range lines {
		h, _ := Devig(*o.HomeOdds, *o.AwayOdds)
		probs = append(probs, h)
	}
	return median(probs)
}

func median(v []float64) float64 {
	if len(v) == 0 {
		return 0
	}
	s := append([]float64(nil), v...)
	sort.Float64s(s)
	mid := len(s) / 2
	if len(s)%2 == 1 {
		return s[mid]
	}
	return (s[mid-1] + s[mid]) / 2
}

// priceAllowed applies the odds gates shared by both market strategies
func (s *Selector) priceAllowed(price float64) bool {
	return price >= s.minOdds && (s.maxOdds <= 0 || price <= s.maxOdds)
}

func (s *Selector) marketBet(game types.Game, o types.GameOdds, selection string, price, prob float64) *types.Bet {
	return &types.Bet{
		GameID:        game.ID,
		Selection:     selection,
		MarketType:    types.MarketMoneyline,
		Odds:          price,
		ExpectedValue: ExpectedValue(prob, price),
		Probability:   prob,
		ModelID:       s.modelID,
		Bookmaker:     o.Bookmaker,
		Status:        types.BetStatusPending,
	}
}

// sniperBet returns the best-EV price against the fresh consensus, or nil
func (s *Selector) sniperBet(game types.Game, odds []types.GameOdds) *types.Bet {
	lines := FreshMoneylines(odds, s.freshWindow)
	if len(lines) < s.minBooks {
		return nil
	}
	home := ConsensusHomeProb(lines)

	var best *types.Bet
	for _, o := range lines {
		for _, c := range []struct {
			selection   string
			price, prob float64
		}{
			{types.OutcomeHome, *o.HomeOdds, home},
			{types.OutcomeAway, *o.AwayOdds, 1 - home},
		} {
			if !s.priceAllowed(c.price) {
				continue
			}
			ev := ExpectedValue(c.prob, c.price)
			if ev < s.minEdge || ev > MaxPlausibleEdge {
				continue
			}
			if best == nil || ev > best.ExpectedValue {
				best = s.marketBet(game, o, c.selection, c.price, c.prob)
			}
		}
	}
	return best
}

// steamBet backs the side the line has moved toward since each book opened
func (s *Selector) steamBet(game types.Game, odds []types.GameOdds) *types.Bet {
	if s.history == nil {
		return nil
	}
	lines := FreshMoneylines(odds, s.freshWindow)
	if len(lines) < s.minBooks {
		return nil
	}
	history, err := s.history.GetOddsHistory(game.ID)
	if err != nil {
		log.Warn().Err(err).Str("game", game.ID).Str("model", s.modelID).Msg("steam: odds history lookup failed")
		return nil
	}

	// Each book's first snapshot is its opener. Moves are measured per
	// book against its own opener, so a changing mix of books between
	// snapshots can't masquerade as movement.
	openers := make(map[string]types.GameOdds)
	for _, o := range history {
		if o.MarketType != types.MarketMoneyline || o.HomeOdds == nil || o.AwayOdds == nil {
			continue
		}
		if *o.HomeOdds <= 1 || *o.AwayOdds <= 1 {
			continue
		}
		if prev, ok := openers[o.Bookmaker]; !ok || o.RetrievedAt.Before(prev.RetrievedAt) {
			openers[o.Bookmaker] = o
		}
	}
	var moves []float64
	for _, o := range lines {
		open, ok := openers[o.Bookmaker]
		if !ok || !open.RetrievedAt.Before(o.RetrievedAt) {
			continue
		}
		now, _ := Devig(*o.HomeOdds, *o.AwayOdds)
		then, _ := Devig(*open.HomeOdds, *open.AwayOdds)
		moves = append(moves, now-then)
	}
	if len(moves) < s.minBooks {
		return nil
	}
	move := median(moves)
	if math.Abs(move) < s.minMove {
		return nil
	}

	home := ConsensusHomeProb(lines)
	selection, prob := types.OutcomeHome, home
	if move < 0 {
		selection, prob = types.OutcomeAway, 1-home
	}

	var best *types.Bet
	for _, o := range lines {
		price := *o.HomeOdds
		if selection == types.OutcomeAway {
			price = *o.AwayOdds
		}
		if !s.priceAllowed(price) {
			continue
		}
		ev := ExpectedValue(prob, price)
		if ev < s.minEdge || ev > MaxPlausibleEdge {
			continue
		}
		if best == nil || price > best.Odds {
			best = s.marketBet(game, o, selection, price, prob)
		}
	}
	return best
}
