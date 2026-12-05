package analysis

import (
	"math"
	"testing"
	"time"

	"github.com/austinbyron/betanalysis/pkg/types"
)

// fixedEstimator always returns the same home probability at full confidence
type fixedEstimator struct{ home, conf float64 }

func (f fixedEstimator) Name() string { return "fixed" }
func (f fixedEstimator) EstimateProbabilities(types.Game) (float64, float64) {
	return f.home, 1 - f.home
}
func (f fixedEstimator) Confidence(types.Game) float64 { return f.conf }

// calibrationSlate: market prices every game 50/50 but home wins 3 of 4,
// so a model that says 0.75 home is right and the market is not
func calibrationSlate() *fakeBacktestStore {
	kickoff := time.Date(2026, 1, 1, 18, 0, 0, 0, time.UTC)
	store := &fakeBacktestStore{odds: make(map[string][]types.GameOdds)}
	for i := 0; i < 40; i++ {
		id := string(rune('A' + i))
		hs, as := 3, 1
		if i%4 == 3 {
			hs, as = 1, 3
		}
		store.games = append(store.games, types.Game{
			ID: id, SportKey: "test", HomeTeam: "H", AwayTeam: "A", Status: "finished",
			HomeScore: intp(hs), AwayScore: intp(as), CommenceTime: kickoff.AddDate(0, 0, i),
		})
		store.odds[id] = []types.GameOdds{
			{GameID: id, Bookmaker: "b1", MarketType: types.MarketMoneyline, HomeOdds: f64(1.9), AwayOdds: f64(1.9)},
			{GameID: id, Bookmaker: "b2", MarketType: types.MarketMoneyline, HomeOdds: f64(1.95), AwayOdds: f64(1.95)},
		}
	}
	// One tie and one game without odds are skipped, not scored
	store.games = append(store.games,
		types.Game{ID: "tie", SportKey: "test", HomeTeam: "H", AwayTeam: "A", Status: "finished",
			HomeScore: intp(2), AwayScore: intp(2), CommenceTime: kickoff.AddDate(0, 2, 0)},
		types.Game{ID: "noodds", SportKey: "test", HomeTeam: "H", AwayTeam: "A", Status: "finished",
			HomeScore: intp(2), AwayScore: intp(1), CommenceTime: kickoff.AddDate(0, 2, 1)},
	)
	return store
}

func TestFitMarketWeightPrefersInformativeModel(t *testing.T) {
	build := func(StatsProvider, GamesProvider) (Estimator, error) { return fixedEstimator{home: 0.75, conf: 1}, nil }
	res, err := FitMarketWeight(calibrationSlate(), build, "test", time.Time{}, time.Now(), MarketWeightGrid())
	if err != nil {
		t.Fatalf("FitMarketWeight: %v", err)
	}
	if res.Games != 40 || res.Skipped != 2 {
		t.Errorf("games/skipped = %d/%d, want 40/2", res.Games, res.Skipped)
	}
	if len(res.Scores) != 11 {
		t.Fatalf("grid scores = %d, want 11", len(res.Scores))
	}
	if res.Best.MarketWeight != 0.5 {
		t.Errorf("best weight = %v, want 0.5 (most model weight on the grid)", res.Best.MarketWeight)
	}
	if res.DeltaVsMarket >= 0 {
		t.Errorf("delta vs market = %v, want negative", res.DeltaVsMarket)
	}
	// Market-only: p=0.5 every game → log loss ln 2, Brier 0.25
	if math.Abs(res.Market.LogLoss-math.Ln2) > 1e-9 || math.Abs(res.Market.Brier-0.25) > 1e-9 {
		t.Errorf("market-only = %+v, want ln2 / 0.25", res.Market)
	}
}

func TestFitMarketWeightPrefersMarketOverNoise(t *testing.T) {
	// Model says home 0.25 while home wins 75%: any model weight hurts
	build := func(StatsProvider, GamesProvider) (Estimator, error) { return fixedEstimator{home: 0.25, conf: 1}, nil }
	res, err := FitMarketWeight(calibrationSlate(), build, "test", time.Time{}, time.Now(), MarketWeightGrid())
	if err != nil {
		t.Fatalf("FitMarketWeight: %v", err)
	}
	if res.Best.MarketWeight != 1 || res.DeltaVsMarket != 0 {
		t.Errorf("best = %v (delta %v), want 1.0 / 0", res.Best.MarketWeight, res.DeltaVsMarket)
	}
}

func TestFitMarketWeightZeroConfidenceIsMarket(t *testing.T) {
	build := func(StatsProvider, GamesProvider) (Estimator, error) { return fixedEstimator{home: 0.75, conf: 0}, nil }
	res, err := FitMarketWeight(calibrationSlate(), build, "test", time.Time{}, time.Now(), MarketWeightGrid())
	if err != nil {
		t.Fatalf("FitMarketWeight: %v", err)
	}
	for _, s := range res.Scores {
		if math.Abs(s.LogLoss-res.Market.LogLoss) > 1e-12 {
			t.Fatalf("weight %v scored %v with zero confidence, want market %v", s.MarketWeight, s.LogLoss, res.Market.LogLoss)
		}
	}
}

func TestFitMarketWeightReplaysEloWithoutLookahead(t *testing.T) {
	// Elo through the replay games provider: ratings must move as results
	// are recorded (versioned cache), not freeze at the first build.
	var seen []float64
	store := calibrationSlate()
	build := func(stats StatsProvider, games GamesProvider) (Estimator, error) {
		elo := NewElo(games, 0)
		return probeEstimator{Estimator: elo, seen: &seen}, nil
	}
	if _, err := FitMarketWeight(store, build, "test", time.Time{}, time.Now(), MarketWeightGrid()); err != nil {
		t.Fatalf("FitMarketWeight: %v", err)
	}
	if len(seen) < 2 {
		t.Fatalf("probe saw %d games", len(seen))
	}
	first := seen[0]
	if math.Abs(first-EloProbability(EloInitial, EloInitial)) > 1e-9 {
		t.Errorf("first game home prob = %v, want the unrated prior (no lookahead)", first)
	}
	if seen[len(seen)-1] <= first {
		t.Errorf("home prob never rose (%v -> %v): replay ratings frozen", first, seen[len(seen)-1])
	}
}

// probeEstimator records each mean probability it serves
type probeEstimator struct {
	Estimator
	seen *[]float64
}

func (p probeEstimator) MeanProbabilities(g types.Game) (float64, float64) {
	h, a := MeanProbabilities(p.Estimator, g)
	*p.seen = append(*p.seen, h)
	return h, a
}

func TestCachedPriorsMemoizes(t *testing.T) {
	inner := &countingPriors{}
	c := CachedPriors(inner)
	for i := 0; i < 3; i++ {
		if w, l := c.TeamPrior("X", "s"); w != 6 || l != 4 {
			t.Fatalf("prior = %v/%v", w, l)
		}
	}
	if inner.calls != 1 {
		t.Errorf("inner calls = %d, want 1", inner.calls)
	}
}

type countingPriors struct{ calls int }

func (c *countingPriors) TeamPrior(string, string) (float64, float64) {
	c.calls++
	return 6, 4
}

func TestRunBacktestSupportsElo(t *testing.T) {
	analysisCfg, tradingCfg := backtestConfigs()
	analysisCfg.ModelType = "elo"
	if _, err := RunBacktest(calibrationSlate(), analysisCfg, tradingCfg, "test", time.Time{}, time.Now(), 1000); err != nil {
		t.Fatalf("elo backtest: %v", err)
	}
}
