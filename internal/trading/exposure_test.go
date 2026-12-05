package trading

import (
	"testing"
	"time"

	"github.com/austinbyron/betanalysis/pkg/types"
)

// slate builds games whose 0-0 records estimate 50/50, so the EV of each
// is set purely by its price: higher odds, higher EV.
func slate(store *fakeStore, prices map[string]float64, order []string) {
	kickoff := time.Now().Add(time.Hour)
	for i, id := range order {
		store.games = append(store.games, types.Game{
			ID: id, HomeTeam: "Home " + id, AwayTeam: "Away " + id, Status: "scheduled",
			CommenceTime: kickoff.Add(time.Duration(i) * time.Minute),
		})
		p := prices[id]
		store.odds[id] = []types.GameOdds{
			{GameID: id, Bookmaker: "book", MarketType: types.MarketMoneyline, HomeOdds: f64(p), AwayOdds: f64(p)},
		}
	}
}

func TestCycleExposureCapKeepsHighestEV(t *testing.T) {
	store := newFakeStore()
	// Listed worst-first: the cap must still keep the best edges.
	slate(store, map[string]float64{"low": 2.2, "mid": 2.6, "high": 3.0}, []string{"low", "mid", "high"})

	cfg := tradingConfig()
	cfg.MaxCycleExposure = 0.08 // $80 of $1000; each bet wants the $50 max
	engine := newTestEngine(store, fixedStats{0, 0}, cfg)

	if err := engine.RunTradingCycle("test"); err != nil {
		t.Fatalf("RunTradingCycle: %v", err)
	}
	if len(store.bets) != 2 {
		t.Fatalf("bets = %d, want 2 (one full, one trimmed)", len(store.bets))
	}
	if store.bets[0].GameID != "high" || store.bets[1].GameID != "mid" {
		t.Errorf("placement order = %s,%s; want high,mid", store.bets[0].GameID, store.bets[1].GameID)
	}
	if store.bets[0].Stake != 50 {
		t.Errorf("first stake = %v, want 50", store.bets[0].Stake)
	}
	if store.bets[1].Stake != 30 {
		t.Errorf("trimmed stake = %v, want 30 (cap remainder)", store.bets[1].Stake)
	}
	if bal := store.portfolios[cfg.PortfolioID].Balance; bal != 920 {
		t.Errorf("balance = %v, want 920", bal)
	}
}

func TestCycleExposureCapOffPlacesEverything(t *testing.T) {
	store := newFakeStore()
	slate(store, map[string]float64{"a": 2.2, "b": 2.6, "c": 3.0}, []string{"a", "b", "c"})

	engine := newTestEngine(store, fixedStats{0, 0}, tradingConfig()) // MaxCycleExposure 0
	if err := engine.RunTradingCycle("test"); err != nil {
		t.Fatalf("RunTradingCycle: %v", err)
	}
	if len(store.bets) != 3 {
		t.Fatalf("bets = %d, want 3 with the cap off", len(store.bets))
	}
	// Still placed best-EV first
	if store.bets[0].GameID != "c" || store.bets[2].GameID != "a" {
		t.Errorf("order = %s..%s, want c..a", store.bets[0].GameID, store.bets[2].GameID)
	}
}

func TestCycleExposureCapResetsEachCycle(t *testing.T) {
	store := newFakeStore()
	slate(store, map[string]float64{"a": 3.0, "b": 2.8}, []string{"a", "b"})

	cfg := tradingConfig()
	cfg.MaxCycleExposure = 0.05 // room for exactly one $50 bet per cycle
	engine := newTestEngine(store, fixedStats{0, 0}, cfg)

	if err := engine.RunTradingCycle("test"); err != nil {
		t.Fatalf("cycle 1: %v", err)
	}
	if len(store.bets) != 1 || store.bets[0].GameID != "a" {
		t.Fatalf("cycle 1 bets = %+v, want only a", store.bets)
	}
	if err := engine.RunTradingCycle("test"); err != nil {
		t.Fatalf("cycle 2: %v", err)
	}
	if len(store.bets) != 2 || store.bets[1].GameID != "b" {
		t.Fatalf("cycle 2 should place the skipped game b, bets = %d", len(store.bets))
	}
}
