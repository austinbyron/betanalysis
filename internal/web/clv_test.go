package web

import (
	"math"
	"strings"
	"testing"
	"time"

	"github.com/austinbyron/betanalysis/internal/contenders"
	"github.com/austinbyron/betanalysis/pkg/types"
)

func TestCLVSummary(t *testing.T) {
	var c clvSummary
	c.add(nil)
	if c.Has() {
		t.Fatal("nil CLV must not count")
	}
	c.add(f64(0.04))
	c.add(f64(-0.02))
	c.add(f64(0.01))
	c.add(f64(0))
	if c.N != 4 {
		t.Errorf("N = %d", c.N)
	}
	if math.Abs(c.Avg-0.0075) > 1e-12 {
		t.Errorf("Avg = %v, want 0.0075", c.Avg)
	}
	if c.Beat != 50 { // 0 does not beat the close
		t.Errorf("Beat = %v, want 50", c.Beat)
	}
}

func TestDashboardShowsCLV(t *testing.T) {
	settledAt := time.Date(2026, 9, 6, 22, 0, 0, 0, time.UTC)
	won, lost := 21.0, 0.0
	store := &fakeStore{
		portfolios: map[string]*types.Portfolio{
			"pa": {ID: "pa", Balance: 1011, InitialBankroll: 1000, TotalProfitLoss: 11},
			"pb": {ID: "pb", Balance: 990, InitialBankroll: 1000, TotalProfitLoss: -10},
		},
		games: []types.Game{
			{ID: "g1", HomeTeam: "Padres", AwayTeam: "Dodgers", SportKey: "baseball_mlb", Status: "finished"},
			{ID: "g2", HomeTeam: "Cubs", AwayTeam: "Mets", SportKey: "baseball_mlb", Status: "finished"},
			{ID: "g3", HomeTeam: "Rays", AwayTeam: "Twins", SportKey: "baseball_mlb", Status: "scheduled"},
		},
		settled: []types.Bet{
			{ID: "b1", PortfolioID: "pa", ModelID: "alpha", GameID: "g1", Selection: types.OutcomeHome, Odds: 2.1,
				Stake: 10, ActualWin: &won, SettledAt: &settledAt, Status: types.BetStatusWon, CLV: f64(0.031)},
			{ID: "b2", PortfolioID: "pb", ModelID: "beta", GameID: "g2", Selection: types.OutcomeAway, Odds: 1.9,
				Stake: 10, ActualWin: &lost, SettledAt: &settledAt, Status: types.BetStatusLost, CLV: f64(-0.044)},
			// voids never count toward the leaderboard
			{ID: "b3", PortfolioID: "pb", ModelID: "beta", GameID: "g2", Selection: types.OutcomeAway, Odds: 1.9,
				Stake: 10, ActualWin: &lost, SettledAt: &settledAt, Status: types.BetStatusVoid, CLV: f64(0.5)},
		},
		pending: []types.Bet{
			// pending on a commenced game: CLV already known, counts
			{ID: "b4", PortfolioID: "pa", ModelID: "alpha", GameID: "g1", Selection: types.OutcomeHome, Odds: 2.1,
				Stake: 10, Status: types.BetStatusPending, CLV: f64(-0.011)},
			// not started yet: no CLV
			{ID: "b5", PortfolioID: "pa", ModelID: "alpha", GameID: "g3", Selection: types.OutcomeHome, Odds: 2.1,
				Stake: 10, Status: types.BetStatusPending},
		},
		consensusSettled: []types.ConsensusPick{
			{ID: 1, GameID: "g1", Selection: types.OutcomeHome, BestOdds: 2.1, BestBook: "dk", Stake: 10,
				Status: types.BetStatusWon, Pnl: f64(11), SettledAt: &settledAt, CLV: f64(0.02)},
			{ID: 2, GameID: "g2", Selection: types.OutcomeAway, BestOdds: 1.9, BestBook: "dk", Stake: 10,
				Status: types.BetStatusLost, Pnl: f64(-10), SettledAt: &settledAt, CLV: f64(0.04)},
		},
	}
	lineup := []contenders.Contender{
		{Name: "alpha", Portfolio: "pa", Selector: testSelector("alpha")},
		{Name: "beta", Portfolio: "pb", Selector: testSelector("beta")},
	}
	srv := newTestServerWithLineup(t, store, lineup)

	data := srv.buildDashboard()
	byName := map[string]leaderRow{}
	for _, r := range data.Leaderboard {
		byName[r.Name] = r
	}
	if a := byName["alpha"].CLV; a.N != 2 || math.Abs(a.Avg-0.01) > 1e-12 || a.Beat != 50 {
		t.Errorf("alpha CLV = %+v, want n=2 avg=+1%% beat=50%%", a)
	}
	if b := byName["beta"].CLV; b.N != 1 || math.Abs(b.Avg+0.044) > 1e-12 || b.Beat != 0 {
		t.Errorf("beta CLV = %+v (void must be excluded)", b)
	}
	if all := data.ConsensusRecord.Lines[0]; all.Label != "All picks" || all.CLV.N != 2 || math.Abs(all.CLV.Avg-0.03) > 1e-12 {
		t.Errorf("consensus All picks CLV = %+v", all.CLV)
	}

	_, body := render(t, srv, "/")
	for _, want := range []string{
		`>Avg CLV</th>`, `>Beat close</th>`,
		`data-th="Avg CLV">&#43;1.0%</td>`, // alpha leaderboard
		`data-th="Avg CLV">-4.4%</td>`,     // beta leaderboard
		`50.0% <span class="hint">n=2</span>`,
		`data-th="CLV">&#43;3.1%</td>`,  // settled row
		`data-th="CLV">-1.1%</td>`,      // active row with a known close
		`data-th="CLV">—</td>`,          // active row before first pitch
		`&#43;3.0% <span class="hint">`, // consensus record
	} {
		if !strings.Contains(body, want) {
			t.Errorf("dashboard missing %q", want)
		}
	}
	if !strings.Contains(body, `class="num good" data-th="CLV">&#43;3.1%`) || !strings.Contains(body, `class="num bad" data-th="CLV">-1.1%`) {
		t.Error("CLV cells should be colored by sign")
	}
}

func TestDashboardCLVEmptyBeforeAnyClose(t *testing.T) {
	store := &fakeStore{
		portfolios: map[string]*types.Portfolio{"default": {ID: "default", Balance: 1000, InitialBankroll: 1000}},
	}
	_, body := render(t, newTestServer(t, store), "/")
	if !strings.Contains(body, `data-th="Avg CLV">—</td>`) {
		t.Error("leaderboard should show a dash until a bet has a closing line")
	}
}
