// Package contenders builds the model-race lineup: one selector per
// configured model, sharing expensive adjusters (one pitcher cache).
package contenders

import (
	"fmt"
	"time"

	"github.com/austinbyron/betanalysis/internal/analysis"
	"github.com/austinbyron/betanalysis/internal/config"
	"github.com/austinbyron/betanalysis/internal/espn"
	"github.com/austinbyron/betanalysis/internal/mlb"
)

// Contender is one racing model: a named selector bound to its own
// portfolio and, optionally, a subset of the configured sports.
type Contender struct {
	Name      string
	Portfolio string
	Sports    []string
	Selector  *analysis.Selector
	Paused    bool // on the leaderboard, but places no bets and casts no consensus votes
	// MaxCycleExposure is the resolved per-cycle stake cap (fraction of
	// balance; 0 = off): the model override, else trading.max_cycle_exposure.
	MaxCycleExposure float64
}

// CoversSport reports whether this contender bets the given sport key.
func (c Contender) CoversSport(sport string) bool {
	if len(c.Sports) == 0 {
		return true
	}
	for _, s := range c.Sports {
		if s == sport {
			return true
		}
	}
	return false
}

// Option supplies optional dependencies to Build and ApplyStrategy
type Option func(*options)

type options struct {
	history analysis.OddsHistory
}

// WithOddsHistory provides the stored line history the steam strategy
// reads openers from. Steam contenders fail to build without it.
func WithOddsHistory(h analysis.OddsHistory) Option {
	return func(o *options) { o.history = h }
}

// EstimatorType resolves the estimator a model config runs on: market
// strategies always use the no-op "market" estimator and reject team-model
// settings, and "market" is refused everywhere else — a 50/50 estimator
// under the EV or winner rule would just be noise.
func EstimatorType(m config.ModelConfig) (string, error) {
	if !analysis.IsMarketStrategy(m.Strategy) {
		if m.ModelType == "market" {
			return "", fmt.Errorf("model_type market needs strategy sniper or steam")
		}
		return m.ModelType, nil
	}
	if m.ModelType != "" && m.ModelType != "market" {
		return "", fmt.Errorf("strategy %s has no team model: drop model_type %q (or set it to market)", m.Strategy, m.ModelType)
	}
	if len(m.Adjusters) > 0 {
		return "", fmt.Errorf("strategy %s has no team model: adjusters %v do not apply", m.Strategy, m.Adjusters)
	}
	if m.MarketWeight != nil || m.WarmupGames != nil {
		return "", fmt.Errorf("strategy %s has no team model: market_weight and warmup_games do not apply", m.Strategy)
	}
	return "market", nil
}

// Build constructs the race lineup from cfg.Contenders(). Adjuster
// instances are shared across contenders so per-day caches are hit once.
// games feeds score-based models (elo); nil disables them.
func Build(cfg *config.Config, stats analysis.StatsProvider, games analysis.GamesProvider, opts ...Option) ([]Contender, error) {
	var pitcher, injuries analysis.GameAdjuster // lazily built, shared

	seen := make(map[string]bool)
	var out []Contender
	for _, m := range cfg.Contenders() {
		if m.Name == "" {
			return nil, fmt.Errorf("model with empty name in analysis.models")
		}
		if seen[m.Name] {
			return nil, fmt.Errorf("duplicate model name %q", m.Name)
		}
		seen[m.Name] = true

		modelType, err := EstimatorType(m)
		if err != nil {
			return nil, fmt.Errorf("model %q: %w", m.Name, err)
		}
		analysisCfg := cfg.Analysis
		analysisCfg.ModelType = modelType
		if m.WarmupGames != nil {
			analysisCfg.WarmupGames = *m.WarmupGames
		}
		estimator, err := analysis.NewEstimator(analysisCfg, stats, games)
		if err != nil {
			return nil, fmt.Errorf("model %q: %w", m.Name, err)
		}

		for _, name := range m.Adjusters {
			switch name {
			case "mlb_pitcher":
				if pitcher == nil {
					pitcher = mlb.NewPitcherAdjuster(mlb.NewClient())
				}
				estimator = analysis.WithAdjusters(estimator, pitcher)
			case "home_field":
				estimator = analysis.WithAdjusters(estimator, analysis.NewHomeFieldAdjuster(HomeFieldShift(cfg)))
			case "rest":
				if games == nil {
					return nil, fmt.Errorf("model %q: adjuster rest requires a games provider", m.Name)
				}
				estimator = analysis.WithAdjusters(estimator, analysis.NewRestAdjuster(games, RestShift(cfg)))
			case "injuries":
				if injuries == nil {
					injuries = espn.NewInjuryAdjuster(InjuryShift(cfg))
				}
				estimator = analysis.WithAdjusters(estimator, injuries)
			default:
				return nil, fmt.Errorf("model %q: unknown adjuster %q", m.Name, name)
			}
		}

		mw := MarketWeight(cfg, m)
		portfolio := m.Portfolio
		if portfolio == "" {
			portfolio = m.Name
		}

		selector := analysis.NewSelector(estimator, m.Name, mw, cfg.Trading.MinOdds, cfg.Trading.MinExpectedValue)
		if err := ApplyStrategy(selector, m, opts...); err != nil {
			return nil, fmt.Errorf("model %q: %w", m.Name, err)
		}

		out = append(out, Contender{
			Name:      m.Name,
			Portfolio: portfolio,
			Sports:    m.Sports,
			Selector:  selector,
			Paused:    m.Paused,

			MaxCycleExposure: CycleExposure(cfg, m),
		})
	}
	return out, nil
}

// HomeFieldShift returns the configured home_field adjuster shift or its default
func HomeFieldShift(cfg *config.Config) float64 {
	if cfg.Analysis.HomeFieldShift > 0 {
		return cfg.Analysis.HomeFieldShift
	}
	return config.DefaultHomeFieldShift
}

// RestShift returns the configured rest adjuster shift or its default
func RestShift(cfg *config.Config) float64 {
	if cfg.Analysis.RestShift > 0 {
		return cfg.Analysis.RestShift
	}
	return config.DefaultRestShift
}

// InjuryShift returns the configured injuries adjuster shift or its default
func InjuryShift(cfg *config.Config) float64 {
	if cfg.Analysis.InjuryShift > 0 {
		return cfg.Analysis.InjuryShift
	}
	return config.DefaultInjuryShift
}

// CycleExposure resolves a model's per-cycle stake cap: its own override,
// else trading.max_cycle_exposure. 0 means uncapped.
func CycleExposure(cfg *config.Config, m config.ModelConfig) float64 {
	if m.MaxCycleExposure != nil {
		return *m.MaxCycleExposure
	}
	return cfg.Trading.MaxCycleExposure
}

// Find returns the configured contender with the given name
func Find(cfg *config.Config, name string) (config.ModelConfig, error) {
	for _, m := range cfg.Contenders() {
		if m.Name == name {
			return m, nil
		}
	}
	return config.ModelConfig{}, fmt.Errorf("no contender %q in analysis.models", name)
}

// ReplayEstimator builds a contender's estimator for a historical replay
// (backtest, market-weight fit) on replay-only stats and games: same model
// type, warmup and adjusters as live, except adjusters that need live
// lookups (mlb_pitcher, injuries), which are skipped and returned by name.
func ReplayEstimator(cfg *config.Config, m config.ModelConfig, stats analysis.StatsProvider, games analysis.GamesProvider) (analysis.Estimator, []string, error) {
	modelType, err := EstimatorType(m)
	if err != nil {
		return nil, nil, err
	}
	analysisCfg := cfg.Analysis
	analysisCfg.ModelType = modelType
	if m.WarmupGames != nil {
		analysisCfg.WarmupGames = *m.WarmupGames
	}
	estimator, err := analysis.NewEstimator(analysisCfg, stats, games)
	if err != nil {
		return nil, nil, err
	}
	var skipped []string
	for _, adj := range m.Adjusters {
		switch adj {
		case "home_field":
			estimator = analysis.WithAdjusters(estimator, analysis.NewHomeFieldAdjuster(HomeFieldShift(cfg)))
		case "rest":
			estimator = analysis.WithAdjusters(estimator, analysis.NewRestAdjuster(games, RestShift(cfg)))
		default:
			skipped = append(skipped, adj)
		}
	}
	return estimator, skipped, nil
}

// MarketWeight resolves a model's market share of the blend
func MarketWeight(cfg *config.Config, m config.ModelConfig) float64 {
	if m.MarketWeight != nil {
		return *m.MarketWeight
	}
	return cfg.Analysis.MarketWeight
}

// ApplyStrategy configures the selector's selection rule from the model
// config, filling strategy defaults and rejecting knobs that belong to a
// different strategy. Shared with the backtest so a contender replays with
// the rule it trades live.
func ApplyStrategy(selector *analysis.Selector, m config.ModelConfig, opts ...Option) error {
	var o options
	for _, opt := range opts {
		opt(&o)
	}
	if m.MaxOdds != nil {
		if *m.MaxOdds <= 1 {
			return fmt.Errorf("max_odds %v must be above 1", *m.MaxOdds)
		}
		selector.WithMaxOdds(*m.MaxOdds)
	}
	market := analysis.IsMarketStrategy(m.Strategy)
	if !market && (m.MinBooks != nil || m.MinMove != nil || m.FreshHours != nil) {
		return fmt.Errorf("min_books, min_move and fresh_hours apply to the sniper and steam strategies only")
	}
	if market && m.MinWinProb != nil {
		return fmt.Errorf("min_win_prob applies to the winner strategy only")
	}
	switch m.Strategy {
	case "", analysis.StrategyEV:
		if m.MinEdge != nil {
			return fmt.Errorf("min_edge applies to the winner, sniper and steam strategies (EV uses trading.min_expected_value)")
		}
		return nil
	case analysis.StrategyWinner:
		minWin := config.DefaultMinWinProb
		if m.MinWinProb != nil {
			minWin = *m.MinWinProb
		}
		if minWin < 0.5 || minWin >= 1 {
			return fmt.Errorf("min_win_prob %v must be in [0.5, 1)", minWin)
		}
		frac, err := stakeFraction(m)
		if err != nil {
			return err
		}
		selector.WithWinnerStrategy(minWin, frac)
		if m.MinEdge != nil {
			selector.WithMinEdge(*m.MinEdge)
		}
		return nil
	case analysis.StrategySniper, analysis.StrategySteam:
		return applyMarketStrategy(selector, m, o)
	default:
		return fmt.Errorf("unknown strategy %q (want ev, winner, sniper or steam)", m.Strategy)
	}
}

func stakeFraction(m config.ModelConfig) (float64, error) {
	frac := config.DefaultStakeFraction
	if m.StakeFraction != nil {
		frac = *m.StakeFraction
	}
	if frac <= 0 || frac > 1 {
		return 0, fmt.Errorf("stake_fraction %v must be in (0, 1]", frac)
	}
	return frac, nil
}

// applyMarketStrategy validates and applies the sniper/steam knobs
func applyMarketStrategy(selector *analysis.Selector, m config.ModelConfig, o options) error {
	minBooks := analysis.DefaultMinBooks
	if m.MinBooks != nil {
		minBooks = *m.MinBooks
	}
	if minBooks < 2 {
		return fmt.Errorf("min_books %d must be at least 2 (one book is not a consensus)", minBooks)
	}
	fresh := analysis.DefaultFreshWindow
	if m.FreshHours != nil {
		if *m.FreshHours <= 0 {
			return fmt.Errorf("fresh_hours %v must be positive", *m.FreshHours)
		}
		fresh = time.Duration(*m.FreshHours * float64(time.Hour))
	}
	if m.MinEdge != nil && *m.MinEdge >= analysis.MaxPlausibleEdge {
		return fmt.Errorf("min_edge %v must be below %v (larger edges are treated as data errors)", *m.MinEdge, analysis.MaxPlausibleEdge)
	}
	if m.MaxOdds == nil {
		selector.WithMaxOdds(analysis.DefaultMarketMaxOdds)
	}

	if m.Strategy == analysis.StrategySniper {
		if m.MinMove != nil {
			return fmt.Errorf("min_move applies to the steam strategy only")
		}
		if m.StakeFraction != nil {
			return fmt.Errorf("stake_fraction does not apply to the sniper strategy (it stakes Kelly on the edge)")
		}
		minEdge := analysis.DefaultSniperEdge
		if m.MinEdge != nil {
			minEdge = *m.MinEdge
		}
		if minEdge <= 0 {
			return fmt.Errorf("min_edge %v must be positive for the sniper strategy (Kelly stakes nothing without an edge)", minEdge)
		}
		selector.WithSniperStrategy(minBooks, minEdge, fresh)
		return nil
	}

	if o.history == nil {
		return fmt.Errorf("steam strategy needs odds history (contenders.WithOddsHistory)")
	}
	minMove := analysis.DefaultSteamMove
	if m.MinMove != nil {
		minMove = *m.MinMove
	}
	if minMove <= 0 || minMove >= 0.5 {
		return fmt.Errorf("min_move %v must be in (0, 0.5)", minMove)
	}
	minEdge := analysis.DefaultSteamEdge
	if m.MinEdge != nil {
		minEdge = *m.MinEdge
	}
	frac, err := stakeFraction(m)
	if err != nil {
		return err
	}
	selector.WithSteamStrategy(o.history, minBooks, minMove, minEdge, frac, fresh)
	return nil
}
