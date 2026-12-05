package clv

import (
	"errors"
	"math"
	"testing"
	"time"

	"github.com/austinbyron/betanalysis/pkg/types"
)

func f(v float64) *float64 { return &v }

func near(t *testing.T, name string, got, want float64) {
	t.Helper()
	if math.Abs(got-want) > 1e-9 {
		t.Errorf("%s = %.10f, want %.10f", name, got, want)
	}
}

var commence = time.Date(2026, 9, 6, 17, 0, 0, 0, time.UTC)

func snap(book string, home, away float64, before time.Duration) types.GameOdds {
	return types.GameOdds{
		GameID: "g1", Bookmaker: book, MarketType: types.MarketMoneyline,
		HomeOdds: f(home), AwayOdds: f(away),
		RetrievedAt: commence.Add(-before),
	}
}

func TestDevigTwoWay(t *testing.T) {
	ph, pa, pd, ok := Devig(1.909, 1.909, 0)
	if !ok {
		t.Fatal("expected ok")
	}
	near(t, "home", ph, 0.5)
	near(t, "away", pa, 0.5)
	near(t, "draw", pd, 0)

	// 1.5 / 2.75: implied .6667 + .3636 = 1.0303 overround
	ph, pa, _, _ = Devig(1.5, 2.75, 0)
	near(t, "home", ph, (1/1.5)/(1/1.5+1/2.75))
	near(t, "sum", ph+pa, 1)
}

func TestDevigThreeWay(t *testing.T) {
	ph, pa, pd, ok := Devig(2.5, 3.0, 3.4)
	if !ok {
		t.Fatal("expected ok")
	}
	near(t, "sum", ph+pa+pd, 1)
	if !(ph > pa && pa > pd) {
		t.Errorf("ordering broken: %v %v %v", ph, pa, pd)
	}
}

func TestDevigRejectsBadPrices(t *testing.T) {
	for _, c := range [][3]float64{{0, 2, 0}, {2, 0, 0}, {1, 2, 0}, {2, 2, 0.5}, {-3, 2, 0}} {
		if _, _, _, ok := Devig(c[0], c[1], c[2]); ok {
			t.Errorf("Devig(%v) ok, want rejected", c)
		}
	}
}

func TestMedian(t *testing.T) {
	if _, ok := Median(nil); ok {
		t.Error("empty median should not be ok")
	}
	m, _ := Median([]float64{0.3})
	near(t, "single", m, 0.3)
	in := []float64{0.6, 0.4, 0.5}
	m, _ = Median(in)
	near(t, "odd", m, 0.5)
	if in[0] != 0.6 {
		t.Error("Median must not reorder its input")
	}
	m, _ = Median([]float64{0.4, 0.6, 0.5, 0.9})
	near(t, "even", m, 0.55)
}

func TestFairProbMedianIgnoresOutlierBook(t *testing.T) {
	closing := []types.GameOdds{
		snap("dk", 1.909, 1.909, time.Hour),
		snap("fd", 1.909, 1.909, time.Hour),
		snap("off", 1.20, 4.50, time.Hour), // outlier
	}
	p, ok := FairProb(closing, types.OutcomeHome)
	if !ok {
		t.Fatal("expected ok")
	}
	near(t, "home fair", p, 0.5)
}

func TestFairProbDropsStaleBooks(t *testing.T) {
	closing := []types.GameOdds{
		snap("dk", 1.909, 1.909, time.Hour),
		snap("old1", 1.5, 2.75, 30*time.Hour), // a day-old line is not a close
		snap("old2", 1.5, 2.75, 30*time.Hour),
	}
	p, _ := FairProb(closing, types.OutcomeAway)
	near(t, "away fair", p, 0.5)
}

func TestFairProbSkipsBooksMissingASide(t *testing.T) {
	half := snap("half", 1.5, 2.75, time.Hour)
	half.AwayOdds = nil
	if _, ok := FairProb([]types.GameOdds{half}, types.OutcomeHome); ok {
		t.Error("a one-sided line cannot be de-vigged")
	}
	if _, ok := FairProb(nil, types.OutcomeHome); ok {
		t.Error("no snapshots should not be ok")
	}
}

func TestComputeBeatTheClose(t *testing.T) {
	// Bet the away side at 2.20 on dk; the market closed at 1.909 both ways.
	closing := []types.GameOdds{
		snap("dk", 1.909, 1.909, time.Hour),
		snap("fd", 1.909, 1.909, 2*time.Hour),
	}
	r := Compute(types.CLVTarget{Selection: types.OutcomeAway, Odds: 2.20, Bookmaker: "dk"}, closing)
	if r.CLV == nil || r.ClosingFairProb == nil || r.ClosingOdds == nil || r.PriceCLV == nil {
		t.Fatalf("missing fields: %+v", r)
	}
	near(t, "fair", *r.ClosingFairProb, 0.5)
	near(t, "clv", *r.CLV, 0.10)
	near(t, "closing odds", *r.ClosingOdds, 1.909)
	near(t, "price clv", *r.PriceCLV, 2.20/1.909-1)
}

func TestComputeLostTheClose(t *testing.T) {
	closing := []types.GameOdds{snap("dk", 2.5, 1.6, time.Hour)}
	r := Compute(types.CLVTarget{Selection: types.OutcomeHome, Odds: 2.3, Bookmaker: "dk"}, closing)
	if *r.CLV >= 0 || *r.PriceCLV >= 0 {
		t.Errorf("market moved against the bet, want negative: clv=%v price=%v", *r.CLV, *r.PriceCLV)
	}
}

func TestComputeBookMissingFromClose(t *testing.T) {
	closing := []types.GameOdds{snap("fd", 1.909, 1.909, time.Hour)}
	r := Compute(types.CLVTarget{Selection: types.OutcomeHome, Odds: 2.0, Bookmaker: "betmgm"}, closing)
	if r.CLV == nil {
		t.Error("fair-line CLV should not need the bet's own book")
	}
	if r.ClosingOdds != nil || r.PriceCLV != nil {
		t.Error("price CLV needs the bet's own book")
	}
}

func TestComputeNoSnapshots(t *testing.T) {
	r := Compute(types.CLVTarget{Selection: types.OutcomeHome, Odds: 2.0, Bookmaker: "dk"}, nil)
	if r.CLV != nil || r.ClosingFairProb != nil || r.ClosingOdds != nil || r.PriceCLV != nil {
		t.Errorf("want all nil, got %+v", r)
	}
}

// fakeStore records saves and serves canned closing odds
type fakeStore struct {
	bets, picks  []types.CLVTarget
	closing      map[string][]types.GameOdds
	closingCalls map[string]int
	betCutoff    time.Time
	savedBets    map[string]types.CLVResult
	savedPicks   map[string]types.CLVResult
	savedAt      time.Time
	closingErr   error
}

func newFakeStore() *fakeStore {
	return &fakeStore{
		closing:      map[string][]types.GameOdds{},
		closingCalls: map[string]int{},
		savedBets:    map[string]types.CLVResult{},
		savedPicks:   map[string]types.CLVResult{},
	}
}

// awaiting emulates the SQL filter: unevaluated and commenced before cutoff
func (s *fakeStore) awaiting(all []types.CLVTarget, saved map[string]types.CLVResult, cutoff time.Time) []types.CLVTarget {
	var out []types.CLVTarget
	for _, t := range all {
		if _, done := saved[t.ID]; done || !t.CommenceTime.Before(cutoff) {
			continue
		}
		out = append(out, t)
	}
	return out
}

func (s *fakeStore) GetBetsAwaitingCLV(cutoff time.Time) ([]types.CLVTarget, error) {
	s.betCutoff = cutoff
	return s.awaiting(s.bets, s.savedBets, cutoff), nil
}

func (s *fakeStore) GetConsensusPicksAwaitingCLV(cutoff time.Time) ([]types.CLVTarget, error) {
	return s.awaiting(s.picks, s.savedPicks, cutoff), nil
}

func (s *fakeStore) GetClosingOdds(gameID string, commence time.Time) ([]types.GameOdds, error) {
	s.closingCalls[gameID]++
	if s.closingErr != nil {
		return nil, s.closingErr
	}
	var out []types.GameOdds
	for _, o := range s.closing[gameID] {
		if !o.RetrievedAt.After(commence) {
			out = append(out, o)
		}
	}
	return out, nil
}

func (s *fakeStore) SaveBetCLV(id string, r types.CLVResult, at time.Time) error {
	s.savedBets[id] = r
	s.savedAt = at
	return nil
}

func (s *fakeStore) SaveConsensusPickCLV(id string, r types.CLVResult, at time.Time) error {
	s.savedPicks[id] = r
	return nil
}

func TestCapturerRun(t *testing.T) {
	now := commence.Add(3 * time.Hour)
	store := newFakeStore()
	store.closing["g1"] = []types.GameOdds{snap("dk", 1.909, 1.909, time.Hour)}
	store.bets = []types.CLVTarget{
		{ID: "b1", GameID: "g1", Selection: types.OutcomeHome, Odds: 2.1, Bookmaker: "dk", CommenceTime: commence},
		{ID: "b2", GameID: "g1", Selection: types.OutcomeAway, Odds: 1.8, Bookmaker: "fd", CommenceTime: commence},
		// no snapshots at all: stamped with nils, never retried
		{ID: "b3", GameID: "g2", Selection: types.OutcomeHome, Odds: 2.0, Bookmaker: "dk", CommenceTime: commence},
		// started 5 minutes ago: inside the settle delay, left for later
		{ID: "b4", GameID: "g3", Selection: types.OutcomeHome, Odds: 2.0, Bookmaker: "dk", CommenceTime: now.Add(-5 * time.Minute)},
	}
	store.picks = []types.CLVTarget{
		{ID: "7", GameID: "g1", Selection: types.OutcomeHome, Odds: 2.05, Bookmaker: "dk", CommenceTime: commence},
	}

	c := NewCapturer(store)
	c.now = func() time.Time { return now }
	st, err := c.Run()
	if err != nil {
		t.Fatal(err)
	}

	if st.Bets != 3 || st.BetsWithCLV != 2 || st.Picks != 1 || st.PicksWithCLV != 1 {
		t.Errorf("stats = %+v", st)
	}
	if !store.betCutoff.Equal(now.Add(-SettleDelay)) {
		t.Errorf("cutoff = %v, want now - SettleDelay", store.betCutoff)
	}
	if _, ok := store.savedBets["b4"]; ok {
		t.Error("b4 is inside the settle delay and must wait")
	}
	if r := store.savedBets["b3"]; r.CLV != nil {
		t.Error("b3 has no snapshots; CLV must stay nil")
	}
	near(t, "b1 clv", *store.savedBets["b1"].CLV, 0.05)
	if store.savedBets["b2"].PriceCLV != nil {
		t.Error("b2's book has no close; price CLV must be nil")
	}
	near(t, "pick clv", *store.savedPicks["7"].CLV, 0.025)
	if store.closingCalls["g1"] != 1 {
		t.Errorf("closing odds for g1 fetched %d times, want once per game", store.closingCalls["g1"])
	}
	if store.savedAt.Location() != time.UTC {
		t.Error("clv_at must be UTC wall clock")
	}

	// A second pass finds nothing new until b4 clears the delay
	st, _ = c.Run()
	if st.Bets != 0 || st.Picks != 0 {
		t.Errorf("second pass re-evaluated: %+v", st)
	}
	c.now = func() time.Time { return now.Add(time.Hour) }
	st, _ = c.Run()
	if st.Bets != 1 {
		t.Errorf("b4 not picked up after the delay: %+v", st)
	}
}

func TestCapturerPropagatesStoreErrors(t *testing.T) {
	store := newFakeStore()
	store.closingErr = errors.New("db down")
	store.bets = []types.CLVTarget{{ID: "b1", GameID: "g1", Selection: types.OutcomeHome, Odds: 2, CommenceTime: commence}}
	c := NewCapturer(store)
	c.now = func() time.Time { return commence.Add(time.Hour) }
	if _, err := c.Run(); err == nil {
		t.Fatal("want error")
	}
	if len(store.savedBets) != 0 {
		t.Error("nothing should be stamped when closing odds can't be read")
	}
}
