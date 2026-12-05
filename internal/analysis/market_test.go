package analysis

import (
	"errors"
	"strings"
	"testing"
	"time"

	"github.com/austinbyron/betanalysis/internal/config"
	"github.com/austinbyron/betanalysis/pkg/types"
)

var marketNow = time.Date(2026, 11, 1, 15, 0, 0, 0, time.UTC)

// lineAt is a moneyline snapshot taken age before marketNow
func lineAt(book string, home, away float64, age time.Duration) types.GameOdds {
	o := moneyline(book, home, away)
	o.RetrievedAt = marketNow.Add(-age)
	return o
}

// evenBoard is n books all pricing a coin flip at 1.91/1.91, just polled
func evenBoard(n int) []types.GameOdds {
	names := []string{"book_a", "book_b", "book_c", "book_d", "book_e", "book_f"}
	var out []types.GameOdds
	for i := 0; i < n; i++ {
		out = append(out, lineAt(names[i], 1.91, 1.91, 0))
	}
	return out
}

func sniper() *Selector {
	return NewSelector(NewMarketEstimator(), "sniper-test", 0.7, 1.5, 0.05).
		WithMaxOdds(DefaultMarketMaxOdds).
		WithSniperStrategy(DefaultMinBooks, DefaultSniperEdge, DefaultFreshWindow)
}

// fakeHistory serves canned line history, or an error
type fakeHistory struct {
	rows []types.GameOdds
	err  error
}

func (f fakeHistory) GetOddsHistory(string) ([]types.GameOdds, error) { return f.rows, f.err }

func steam(history OddsHistory) *Selector {
	return NewSelector(NewMarketEstimator(), "steam-test", 0.7, 1.5, 0.05).
		WithMaxOdds(DefaultMarketMaxOdds).
		WithSteamStrategy(history, DefaultMinBooks, DefaultSteamMove, DefaultSteamEdge, 0.02, DefaultFreshWindow)
}

var marketGame = types.Game{ID: "g1", HomeTeam: "Home", AwayTeam: "Away"}

func TestSniperBetsOffMarketPrice(t *testing.T) {
	// Four books agree on a coin flip; a fifth hangs 2.10 on the home side.
	odds := append(evenBoard(4), lineAt("slow_book", 2.10, 1.80, 0))

	bet := sniper().RecommendBet(marketGame, odds)
	if bet == nil {
		t.Fatal("sniper should bet the off-market price")
	}
	if bet.Bookmaker != "slow_book" || bet.Selection != types.OutcomeHome || bet.Odds != 2.10 {
		t.Errorf("bet = %s %s %.2f, want slow_book home 2.10", bet.Bookmaker, bet.Selection, bet.Odds)
	}
	if !almostEqual(bet.Probability, 0.5) {
		t.Errorf("probability = %v, want the 0.5 consensus", bet.Probability)
	}
	if !almostEqual(bet.ExpectedValue, 0.05) {
		t.Errorf("EV = %v, want 0.05", bet.ExpectedValue)
	}
	if bet.ModelID != "sniper-test" {
		t.Errorf("model id = %q", bet.ModelID)
	}
}

func TestSniperPassesWhenBooksAgree(t *testing.T) {
	if bet := sniper().RecommendBet(marketGame, evenBoard(6)); bet != nil {
		t.Fatalf("no book is off the consensus, got %+v", bet)
	}
}

func TestSniperNeedsMinBooks(t *testing.T) {
	odds := append(evenBoard(2), lineAt("slow_book", 2.10, 1.80, 0))
	if bet := sniper().RecommendBet(marketGame, odds); bet != nil {
		t.Fatalf("3 books is below min_books 4, got %+v", bet)
	}
}

func TestSniperIgnoresStaleStoredRows(t *testing.T) {
	// The "off-market" price is just yesterday's stored snapshot from a
	// book the hourly polls don't cover — not a live stale line.
	odds := append(evenBoard(4), lineAt("slow_book", 2.10, 1.80, 20*time.Hour))
	if bet := sniper().RecommendBet(marketGame, odds); bet != nil {
		t.Fatalf("a 20h-old row must not be sniped, got %+v", bet)
	}

	// And old rows don't count toward min_books either
	odds = []types.GameOdds{
		lineAt("book_a", 1.91, 1.91, 0),
		lineAt("book_b", 2.10, 1.80, 0),
		lineAt("book_c", 1.91, 1.91, 20*time.Hour),
		lineAt("book_d", 1.91, 1.91, 20*time.Hour),
		lineAt("book_e", 1.91, 1.91, 20*time.Hour),
	}
	if bet := sniper().RecommendBet(marketGame, odds); bet != nil {
		t.Fatalf("only 2 fresh books, got %+v", bet)
	}
}

func TestFreshMoneylinesKeepsNewestPerBook(t *testing.T) {
	odds := []types.GameOdds{
		lineAt("book_a", 1.80, 2.05, 2*time.Hour),
		lineAt("book_a", 1.91, 1.91, 0),
		lineAt("book_b", 1.95, 1.87, time.Hour),
		lineAt("book_c", 2.00, 1.80, 5*time.Hour), // outside the window
		{GameID: "g1", Bookmaker: "book_d", MarketType: "spreads", HomeOdds: f64(1.9), AwayOdds: f64(1.9), RetrievedAt: marketNow},
		{GameID: "g1", Bookmaker: "book_e", MarketType: types.MarketMoneyline, HomeOdds: f64(1.9), RetrievedAt: marketNow},
	}
	lines := FreshMoneylines(odds, 3*time.Hour)
	if len(lines) != 2 || lines[0].Bookmaker != "book_a" || lines[1].Bookmaker != "book_b" {
		t.Fatalf("lines = %+v, want newest book_a and book_b", lines)
	}
	if *lines[0].HomeOdds != 1.91 {
		t.Errorf("book_a home = %v, want its newest snapshot 1.91", *lines[0].HomeOdds)
	}
}

func TestSniperHonorsOddsGates(t *testing.T) {
	// Consensus home ~0.2; one book hangs 5.60 on it — an "edge", but past
	// the longshot cap where de-vig bias fakes edges.
	odds := []types.GameOdds{
		lineAt("book_a", 4.75, 1.19, 0),
		lineAt("book_b", 4.75, 1.19, 0),
		lineAt("book_c", 4.75, 1.19, 0),
		lineAt("book_d", 4.75, 1.19, 0),
		lineAt("long_book", 5.60, 1.17, 0),
	}
	if bet := sniper().RecommendBet(marketGame, odds); bet != nil {
		t.Fatalf("5.60 is above max_odds 4, got %+v", bet)
	}
	uncapped := NewSelector(NewMarketEstimator(), "s", 0.7, 1.5, 0.05).
		WithSniperStrategy(DefaultMinBooks, DefaultSniperEdge, DefaultFreshWindow)
	if bet := uncapped.RecommendBet(marketGame, odds); bet == nil || bet.Odds != 5.60 {
		t.Fatalf("without the cap the longshot should be picked, got %+v", bet)
	}
}

func TestSniperRejectsImplausibleEdge(t *testing.T) {
	// A 30% "edge" against four agreeing books is a mismatched game or an
	// in-play line, not a stale price.
	odds := append(evenBoard(4), lineAt("broken_book", 2.60, 1.45, 0))
	if bet := sniper().RecommendBet(marketGame, odds); bet != nil {
		t.Fatalf("an edge above MaxPlausibleEdge must be skipped, got %+v", bet)
	}
}

func TestSniperStakesKelly(t *testing.T) {
	odds := append(evenBoard(4), lineAt("slow_book", 2.10, 1.80, 0))
	s := sniper()
	bet := s.RecommendBet(marketGame, odds)
	cfg := config.TradingConfig{KellyFraction: 0.5, MaxStakeFraction: 0.05}
	want := KellyStake(0.5, 2.10, 1000, 0.5, 0.05)
	if got := s.Stake(bet, 1000, cfg); got != want || got <= 0 {
		t.Errorf("stake = %v, want Kelly %v", got, want)
	}
}

func TestMarketStrategiesHaveNoWarmup(t *testing.T) {
	odds := append(evenBoard(4), lineAt("slow_book", 2.10, 1.80, 0))
	s := sniper()
	if c := s.Confidence(marketGame); c != 1 {
		t.Errorf("confidence = %v, want 1", c)
	}
	bet, preview := s.RecommendBoth(marketGame, odds)
	if bet == nil || preview != nil {
		t.Errorf("bet = %+v, preview = %+v; want a live bet and no preview", bet, preview)
	}
	mean := s.RecommendMeanBet(marketGame, odds)
	if mean == nil || *mean != *bet {
		t.Errorf("display pick %+v must equal the live pick %+v", mean, bet)
	}
	if !s.MarketBased() {
		t.Error("sniper selector should report MarketBased")
	}
}

// steamBoard is a game that opened as a coin flip everywhere and has since
// moved toward the home side; lag_book has moved least and offers the best
// home price.
func steamBoard() (history, latest []types.GameOdds) {
	for _, b := range []string{"book_a", "book_b", "book_c", "lag_book"} {
		history = append(history, lineAt(b, 1.91, 1.91, 48*time.Hour))
	}
	latest = []types.GameOdds{
		lineAt("book_a", 1.74, 2.10, 0),
		lineAt("book_b", 1.74, 2.10, 0),
		lineAt("book_c", 1.74, 2.10, 0),
		lineAt("lag_book", 1.87, 1.95, 0),
	}
	return append(history, latest...), latest
}

func TestSteamBacksTheMove(t *testing.T) {
	history, latest := steamBoard()
	bet := steam(fakeHistory{rows: history}).RecommendBet(marketGame, latest)
	if bet == nil {
		t.Fatal("steam should back the side the line moved toward")
	}
	if bet.Selection != types.OutcomeHome || bet.Bookmaker != "lag_book" || bet.Odds != 1.87 {
		t.Errorf("bet = %s %s %.2f, want home at lag_book 1.87", bet.Selection, bet.Bookmaker, bet.Odds)
	}
	wantProb, _ := Devig(1.74, 2.10)
	if !almostEqual(bet.Probability, wantProb) {
		t.Errorf("probability = %v, want the latest consensus %v", bet.Probability, wantProb)
	}
	if bet.ExpectedValue < 0 {
		t.Errorf("EV %v must be non-negative against the latest consensus", bet.ExpectedValue)
	}
}

func TestSteamBacksAwayMoves(t *testing.T) {
	var history, latest []types.GameOdds
	for _, b := range []string{"book_a", "book_b", "book_c", "lag_book"} {
		history = append(history, lineAt(b, 1.91, 1.91, 48*time.Hour))
	}
	latest = []types.GameOdds{
		lineAt("book_a", 2.10, 1.74, 0),
		lineAt("book_b", 2.10, 1.74, 0),
		lineAt("book_c", 2.10, 1.74, 0),
		lineAt("lag_book", 1.95, 1.87, 0),
	}
	bet := steam(fakeHistory{rows: append(history, latest...)}).RecommendBet(marketGame, latest)
	if bet == nil || bet.Selection != types.OutcomeAway || bet.Odds != 1.87 {
		t.Fatalf("want away at 1.87, got %+v", bet)
	}
}

func TestSteamPassesOnSmallMove(t *testing.T) {
	var history []types.GameOdds
	for _, b := range []string{"book_a", "book_b", "book_c", "lag_book"} {
		history = append(history, lineAt(b, 1.91, 1.91, 48*time.Hour))
	}
	// ~1 point of movement: under min_move 0.02
	latest := []types.GameOdds{
		lineAt("book_a", 1.87, 1.95, 0),
		lineAt("book_b", 1.87, 1.95, 0),
		lineAt("book_c", 1.87, 1.95, 0),
		lineAt("lag_book", 1.91, 1.91, 0),
	}
	if bet := steam(fakeHistory{rows: append(history, latest...)}).RecommendBet(marketGame, latest); bet != nil {
		t.Fatalf("a 1-point move is below min_move, got %+v", bet)
	}
}

func TestSteamPassesWithoutPositiveEV(t *testing.T) {
	// Every book has fully moved: the steamed side is only on offer at a
	// price carrying the vig, so there is nothing left to take.
	var history, latest []types.GameOdds
	for _, b := range []string{"book_a", "book_b", "book_c", "book_d"} {
		history = append(history, lineAt(b, 1.91, 1.91, 48*time.Hour))
		latest = append(latest, lineAt(b, 1.74, 2.10, 0))
	}
	if bet := steam(fakeHistory{rows: append(history, latest...)}).RecommendBet(marketGame, latest); bet != nil {
		t.Fatalf("no price beats the latest consensus, got %+v", bet)
	}
}

func TestSteamNeedsOpenersOlderThanTheBoard(t *testing.T) {
	// First time these books are seen: their opener IS the latest line
	_, latest := steamBoard()
	if bet := steam(fakeHistory{rows: latest}).RecommendBet(marketGame, latest); bet != nil {
		t.Fatalf("no earlier snapshot means no measurable move, got %+v", bet)
	}
}

func TestSteamFailsClosedOnHistoryError(t *testing.T) {
	_, latest := steamBoard()
	if bet := steam(fakeHistory{err: errors.New("db down")}).RecommendBet(marketGame, latest); bet != nil {
		t.Fatalf("history error must mean no bet, got %+v", bet)
	}
}

func TestSteamStakesFlat(t *testing.T) {
	history, latest := steamBoard()
	s := steam(fakeHistory{rows: history})
	bet := s.RecommendBet(marketGame, latest)
	cfg := config.TradingConfig{KellyFraction: 0.5, MaxStakeFraction: 0.05}
	if got := s.Stake(bet, 1000, cfg); got != 20 {
		t.Errorf("stake = %v, want flat 2%% of 1000", got)
	}
}

// historyBacktestStore adds line history to the canned backtest store
type historyBacktestStore struct {
	fakeBacktestStore
	history map[string][]types.GameOdds
}

func (h *historyBacktestStore) GetOddsHistory(gameID string) ([]types.GameOdds, error) {
	return h.history[gameID], nil
}

func marketBacktestGame(kickoff time.Time) types.Game {
	return types.Game{
		ID: "g1", SportKey: "test_sport", CommenceTime: kickoff,
		HomeTeam: "Home", AwayTeam: "Away",
		HomeScore: intp(30), AwayScore: intp(10), Status: "finished",
	}
}

func TestMarketBacktestReplaysSnapshotsInOrder(t *testing.T) {
	kickoff := marketNow.Add(6 * time.Hour)
	// Two days out every book agrees. Yesterday one book hung 2.10 on the
	// home side; by the final snapshot it had corrected. A closing-board
	// replay would see nothing — the live engine bet it yesterday.
	var history []types.GameOdds
	for _, age := range []time.Duration{48 * time.Hour, 24 * time.Hour, 0} {
		for _, o := range evenBoard(4) {
			o.RetrievedAt = marketNow.Add(-age)
			history = append(history, o)
		}
		slow := lineAt("slow_book", 1.91, 1.91, age)
		if age == 24*time.Hour {
			slow = lineAt("slow_book", 2.10, 1.80, age)
		}
		history = append(history, slow)
	}
	store := &historyBacktestStore{
		fakeBacktestStore: fakeBacktestStore{games: []types.Game{marketBacktestGame(kickoff)}},
		history:           map[string][]types.GameOdds{"g1": history},
	}
	_, tradingCfg := backtestConfigs()

	result, err := RunSelectorBacktest(store, func(StatsProvider, GamesProvider) (*Selector, error) { return sniper(), nil },
		tradingCfg, "test_sport", kickoff.AddDate(0, -1, 0), kickoff.AddDate(0, 1, 0), 1000)
	if err != nil {
		t.Fatalf("RunSelectorBacktest: %v", err)
	}
	if result.TotalBets != 1 || result.Wins != 1 {
		t.Fatalf("bets = %d wins = %d, want the one home bet from yesterday's snapshot", result.TotalBets, result.Wins)
	}
	stake := KellyStake(0.5, 2.10, 1000, tradingCfg.KellyFraction, tradingCfg.MaxStakeFraction)
	if want := stake * 1.10; !almostEqual(result.TotalProfit, want) {
		t.Errorf("profit = %v, want %v (stake %v at 2.10)", result.TotalProfit, want, stake)
	}
}

func TestMarketBacktestIgnoresPostKickoffAndFarOutSnapshots(t *testing.T) {
	kickoff := marketNow.Add(-time.Hour) // the off-market line appears after kickoff
	var history []types.GameOdds
	// Same off-market line ten days out: beyond the live trading horizon
	for _, o := range append(evenBoard(4), lineAt("slow_book", 2.10, 1.80, 0)) {
		o.RetrievedAt = kickoff.Add(-10 * 24 * time.Hour)
		history = append(history, o)
	}
	history = append(history, append(evenBoard(4), lineAt("slow_book", 2.10, 1.80, 0))...)
	store := &historyBacktestStore{
		fakeBacktestStore: fakeBacktestStore{games: []types.Game{marketBacktestGame(kickoff)}},
		history:           map[string][]types.GameOdds{"g1": history},
	}
	_, tradingCfg := backtestConfigs()

	result, err := RunSelectorBacktest(store, func(StatsProvider, GamesProvider) (*Selector, error) { return sniper(), nil },
		tradingCfg, "test_sport", kickoff.AddDate(0, -1, 0), kickoff.AddDate(0, 1, 0), 1000)
	if err != nil {
		t.Fatalf("RunSelectorBacktest: %v", err)
	}
	if result.TotalBets != 0 {
		t.Fatalf("bets = %d, want 0 (snapshots outside the tradable window)", result.TotalBets)
	}
}

func TestMarketBacktestReplaysSteam(t *testing.T) {
	kickoff := marketNow.Add(6 * time.Hour)
	history, _ := steamBoard()
	store := &historyBacktestStore{
		fakeBacktestStore: fakeBacktestStore{games: []types.Game{marketBacktestGame(kickoff)}},
		history:           map[string][]types.GameOdds{"g1": history},
	}
	_, tradingCfg := backtestConfigs()

	// The selector's own history is unused in a replay: the backtest
	// serves the snapshots it already fetched.
	result, err := RunSelectorBacktest(store, func(StatsProvider, GamesProvider) (*Selector, error) {
		return steam(fakeHistory{err: errors.New("live history must not be queried")}), nil
	}, tradingCfg, "test_sport", kickoff.AddDate(0, -1, 0), kickoff.AddDate(0, 1, 0), 1000)
	if err != nil {
		t.Fatalf("RunSelectorBacktest: %v", err)
	}
	if result.TotalBets != 1 || result.Wins != 1 || !almostEqual(result.TotalStaked, 20) {
		t.Fatalf("result = %+v, want one winning flat-staked steam bet", result)
	}
}

func TestMarketBacktestRefusesStoreWithoutHistory(t *testing.T) {
	kickoff := marketNow.Add(6 * time.Hour)
	store := &fakeBacktestStore{games: []types.Game{marketBacktestGame(kickoff)}}
	_, tradingCfg := backtestConfigs()
	_, err := RunSelectorBacktest(store, func(StatsProvider, GamesProvider) (*Selector, error) { return sniper(), nil },
		tradingCfg, "test_sport", kickoff.AddDate(0, -1, 0), kickoff.AddDate(0, 1, 0), 1000)
	if err == nil || !strings.Contains(err.Error(), "odds history") {
		t.Fatalf("err = %v, want an odds-history refusal", err)
	}
}
