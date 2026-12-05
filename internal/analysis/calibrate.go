package analysis

import (
	"fmt"
	"math"
	"sort"
	"time"

	"github.com/austinbyron/betanalysis/pkg/types"
	"github.com/rs/zerolog/log"
)

// EstimatorBuilder constructs the estimator under calibration on top of the
// replay stats and games providers (no lookahead).
type EstimatorBuilder func(stats StatsProvider, games GamesProvider) (Estimator, error)

// WeightScore is one market_weight's out-of-sample accuracy
type WeightScore struct {
	MarketWeight float64
	LogLoss      float64
	Brier        float64
}

// FitResult is a market-weight calibration over replayed games
type FitResult struct {
	Games          int     // games scored (decided, with pre-kickoff odds)
	Skipped        int     // finished games without usable odds or with a tie
	MeanConfidence float64 // average warmup confidence (model share multiplier)
	Scores         []WeightScore
	Best           WeightScore
	Market         WeightScore // market_weight 1.0: the pure de-vigged line
	// DeltaVsMarket is Best.LogLoss - Market.LogLoss (negative = the model
	// adds information) and DeltaSE its standard error over games.
	DeltaVsMarket float64
	DeltaSE       float64

	samples []fitSample
}

// Compare returns the mean per-game log-loss difference of weight a minus
// weight b and its standard error — negative means a predicts better.
func (r *FitResult) Compare(a, b float64) (mean, se float64) {
	diffs := make([]float64, 0, len(r.samples))
	for _, s := range r.samples {
		la, _ := s.losses(a)
		lb, _ := s.losses(b)
		diffs = append(diffs, la-lb)
	}
	return meanSE(diffs)
}

// MarketWeightGrid returns 0.50, 0.55, ..., 1.00
func MarketWeightGrid() []float64 {
	var grid []float64
	for i := 0; i <= 10; i++ {
		grid = append(grid, math.Round((0.5+0.05*float64(i))*100)/100)
	}
	return grid
}

// fitSample is one replayed game: market and model home probabilities,
// the model's confidence, and the outcome
type fitSample struct {
	market, model, confidence float64
	homeWon                   bool
}

// FitMarketWeight replays a sport's finished games in order and scores the
// blended home-win probability the selector would use — market share w,
// model share (1-w) x confidence — for every weight in grid. The market
// probability is the mean de-vigged moneyline across books as of kickoff;
// the model probability is the estimator's deterministic mean, built only
// from results before each game. Read-only: it never writes to store.
func FitMarketWeight(store BacktestStore, build EstimatorBuilder, sportKey string, start, end time.Time, grid []float64) (*FitResult, error) {
	if len(grid) == 0 {
		return nil, fmt.Errorf("empty market weight grid")
	}
	replay := newReplayState()
	estimator, err := build(replay.stats, replay.games)
	if err != nil {
		return nil, err
	}

	games, err := store.GetFinishedGames(sportKey, start, end)
	if err != nil {
		return nil, fmt.Errorf("failed to get finished games: %w", err)
	}
	if len(games) == 0 {
		return nil, fmt.Errorf("no finished games with scores stored for %s in range", sportKey)
	}

	var samples []fitSample
	result := &FitResult{}
	for _, game := range games {
		sample, ok := scoreGame(store, estimator, game)
		if ok {
			samples = append(samples, sample)
		} else {
			result.Skipped++
		}
		replay.record(game) // learn only after scoring
	}
	if len(samples) == 0 {
		return nil, fmt.Errorf("no %s games had pre-kickoff moneyline odds to score", sportKey)
	}
	return summarizeFit(result, samples, grid), nil
}

// scoreGame builds one sample; ok=false for ties or games without odds
func scoreGame(store BacktestStore, estimator Estimator, game types.Game) (fitSample, bool) {
	winner := game.Winner()
	if winner == "" {
		return fitSample{}, false
	}
	odds, err := store.GetOddsForGameAt(game.ID, game.CommenceTime)
	if err != nil {
		log.Warn().Err(err).Str("game", game.ID).Msg("Skipping game: odds lookup failed")
		return fitSample{}, false
	}
	market, ok := consensusHomeProb(odds)
	if !ok {
		return fitSample{}, false
	}
	modelHome, _ := MeanProbabilities(estimator, game)
	return fitSample{
		market:     market,
		model:      modelHome,
		confidence: estimator.Confidence(game),
		homeWon:    winner == game.HomeTeam,
	}, true
}

// consensusHomeProb averages the de-vigged home probability over every
// bookmaker's moneyline in the snapshot
func consensusHomeProb(odds []types.GameOdds) (float64, bool) {
	sum, n := 0.0, 0
	for _, o := range odds {
		if o.MarketType != types.MarketMoneyline || o.HomeOdds == nil || o.AwayOdds == nil {
			continue
		}
		if *o.HomeOdds <= 1 || *o.AwayOdds <= 1 {
			continue
		}
		home, _ := Devig(*o.HomeOdds, *o.AwayOdds)
		sum += home
		n++
	}
	if n == 0 {
		return 0, false
	}
	return sum / float64(n), true
}

// blend is the selector's probability for a market weight
func (s fitSample) blend(marketWeight float64) float64 {
	modelShare := (1 - marketWeight) * s.confidence
	return (1-modelShare)*s.market + modelShare*s.model
}

func (s fitSample) losses(marketWeight float64) (logLoss, brier float64) {
	p := clamp(s.blend(marketWeight), 1e-6, 1-1e-6)
	y := 0.0
	if s.homeWon {
		y = 1
	}
	logLoss = -(y*math.Log(p) + (1-y)*math.Log(1-p))
	brier = (p - y) * (p - y)
	return
}

func summarizeFit(result *FitResult, samples []fitSample, grid []float64) *FitResult {
	weights := append([]float64(nil), grid...)
	sort.Float64s(weights)
	hasMarket := false
	for _, w := range weights {
		if w == 1 {
			hasMarket = true
		}
	}
	if !hasMarket {
		weights = append(weights, 1)
	}

	n := float64(len(samples))
	result.Games = len(samples)
	result.samples = samples
	for _, s := range samples {
		result.MeanConfidence += s.confidence / n
	}

	for _, w := range weights {
		var ll, br float64
		for _, s := range samples {
			l, b := s.losses(w)
			ll += l
			br += b
		}
		score := WeightScore{MarketWeight: w, LogLoss: ll / n, Brier: br / n}
		if w == 1 {
			result.Market = score
		}
		if !hasMarket && w == 1 {
			continue
		}
		result.Scores = append(result.Scores, score)
		if len(result.Scores) == 1 || score.LogLoss < result.Best.LogLoss {
			result.Best = score
		}
	}

	// Paired per-game difference best vs market, for a standard error
	result.DeltaVsMarket, result.DeltaSE = result.Compare(result.Best.MarketWeight, 1)
	return result
}

func meanSE(xs []float64) (mean, se float64) {
	if len(xs) == 0 {
		return 0, 0
	}
	for _, x := range xs {
		mean += x
	}
	mean /= float64(len(xs))
	if len(xs) < 2 {
		return mean, 0
	}
	var v float64
	for _, x := range xs {
		v += (x - mean) * (x - mean)
	}
	v /= float64(len(xs) - 1)
	return mean, math.Sqrt(v / float64(len(xs)))
}

// cachedPriors memoizes a PriorsProvider — a replay asks for the same
// team's prior thousands of times (Elo reseeds on every rebuild)
type cachedPriors struct {
	inner PriorsProvider
	memo  map[[2]string][2]float64
}

// CachedPriors wraps priors with an unbounded in-memory memo, for replays
func CachedPriors(p PriorsProvider) PriorsProvider {
	return &cachedPriors{inner: p, memo: make(map[[2]string][2]float64)}
}

// TeamPrior implements PriorsProvider
func (c *cachedPriors) TeamPrior(teamName, sportKey string) (float64, float64) {
	k := [2]string{teamName, sportKey}
	if v, ok := c.memo[k]; ok {
		return v[0], v[1]
	}
	w, l := c.inner.TeamPrior(teamName, sportKey)
	c.memo[k] = [2]float64{w, l}
	return w, l
}
