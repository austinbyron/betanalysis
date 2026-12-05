package analysis

import (
	"errors"
	"testing"
	"time"

	"github.com/austinbyron/betanalysis/internal/api"
	"github.com/austinbyron/betanalysis/internal/espn"
	"github.com/austinbyron/betanalysis/pkg/types"
)

// fakeTeamStore is an in-memory TeamStore
type fakeTeamStore struct {
	games map[string]*types.Game
	stats map[string]*types.TeamStats // team|sport
}

func newFakeTeamStore(games ...types.Game) *fakeTeamStore {
	s := &fakeTeamStore{games: map[string]*types.Game{}, stats: map[string]*types.TeamStats{}}
	for i := range games {
		g := games[i]
		s.games[g.ID] = &g
	}
	return s
}

func (s *fakeTeamStore) GetGameByID(id string) (*types.Game, error) {
	if g, ok := s.games[id]; ok {
		c := *g
		return &c, nil
	}
	return nil, nil
}

func (s *fakeTeamStore) GetGamesInWindow(sport string, start, end time.Time) ([]types.Game, error) {
	var out []types.Game
	for _, g := range s.games {
		if g.SportKey == sport && !g.CommenceTime.Before(start) && !g.CommenceTime.After(end) {
			out = append(out, *g)
		}
	}
	// oldest first, ids as tiebreak (map order is random)
	for i := 1; i < len(out); i++ {
		for j := i; j > 0 && (out[j].CommenceTime.Before(out[j-1].CommenceTime) ||
			(out[j].CommenceTime.Equal(out[j-1].CommenceTime) && out[j].ID < out[j-1].ID)); j-- {
			out[j], out[j-1] = out[j-1], out[j]
		}
	}
	return out, nil
}

func (s *fakeTeamStore) SaveGames(games []types.Game) error {
	for i := range games {
		g := games[i]
		s.games[g.ID] = &g
	}
	return nil
}

func (s *fakeTeamStore) UpdateGameScores(id string, home, away int, status string) error {
	g, ok := s.games[id]
	if !ok {
		return errors.New("no game " + id)
	}
	g.HomeScore, g.AwayScore, g.Status = &home, &away, status
	return nil
}

func (s *fakeTeamStore) IncrementTeamStats(team, sport string, win, home bool, scored, allowed float64) error {
	k := team + "|" + sport
	st, ok := s.stats[k]
	if !ok {
		st = &types.TeamStats{TeamName: team, SportKey: sport}
		s.stats[k] = st
	}
	if win {
		st.Wins++
	} else {
		st.Losses++
	}
	return nil
}

func (s *fakeTeamStore) GetTeamStats(team, sport string) (*types.TeamStats, error) {
	return s.stats[team+"|"+sport], nil
}

// fakeResults serves ESPN results by game id, or an error for every call
type fakeResults struct {
	byGame map[string][]espn.Result
	err    error
	calls  []string
}

func (f *fakeResults) MatchupResults(g types.Game) ([]espn.Result, error) {
	f.calls = append(f.calls, g.ID)
	if f.err != nil {
		return nil, f.err
	}
	return f.byGame[g.ID], nil
}

// fakeScores is an Odds API scores client that counts calls
type fakeScores struct {
	scores []api.GameScore
	calls  int
}

func (f *fakeScores) GetScores(string, int) ([]api.GameScore, error) {
	f.calls++
	return f.scores, nil
}

var teamNow = time.Date(2026, 12, 5, 6, 0, 0, 0, time.UTC)

func nbaFixture(id, home, away string, at time.Time, status string) types.Game {
	return types.Game{ID: id, SportKey: "basketball_nba", HomeTeam: home, AwayTeam: away, CommenceTime: at, Status: status}
}

func espnService(store TeamStore, scores ScoresClient, results ResultSource, fallback bool) *TeamStatsService {
	s := NewTeamStatsService(store, scores).UseESPN(results, fallback)
	s.now = func() time.Time { return teamNow }
	return s
}

func TestUpdateTeamStatsFromESPNFinishesGamesAndCreditsRecords(t *testing.T) {
	tip := teamNow.Add(-5 * time.Hour)
	store := newFakeTeamStore(
		nbaFixture("final", "Detroit Pistons", "Boston Celtics", tip, "scheduled"),
		nbaFixture("live", "Utah Jazz", "Milwaukee Bucks", teamNow.Add(-time.Hour), "scheduled"),
		nbaFixture("done", "Houston Rockets", "Phoenix Suns", tip, "finished"),
		nbaFixture("future", "New York Knicks", "Washington Wizards", teamNow.Add(3*time.Hour), "scheduled"),
	)
	results := &fakeResults{byGame: map[string][]espn.Result{
		"final": {{EventID: "1", Status: espn.ResultFinal, HomeScore: 110, AwayScore: 104, StartTime: tip}},
		"live":  {{EventID: "2", Status: espn.ResultPending, HomeScore: 50, AwayScore: 48}},
	}}
	scores := &fakeScores{}

	if err := espnService(store, scores, results, true).UpdateTeamStats("basketball_nba"); err != nil {
		t.Fatalf("UpdateTeamStats: %v", err)
	}

	g := store.games["final"]
	if g.Status != "finished" || *g.HomeScore != 110 || *g.AwayScore != 104 {
		t.Errorf("final game = %+v, want finished 110-104", g)
	}
	if store.games["live"].Status != "scheduled" {
		t.Error("in-progress game must stay scheduled")
	}
	if st := store.stats["Detroit Pistons|basketball_nba"]; st == nil || st.Wins != 1 {
		t.Errorf("home record = %+v, want 1 win", st)
	}
	if st := store.stats["Boston Celtics|basketball_nba"]; st == nil || st.Losses != 1 {
		t.Errorf("away record = %+v, want 1 loss", st)
	}
	if _, ok := store.stats["Houston Rockets|basketball_nba"]; ok {
		t.Error("an already-finished game must not be counted again")
	}
	for _, id := range results.calls {
		if id == "done" || id == "future" {
			t.Errorf("looked up %q; only past scheduled games need ESPN", id)
		}
	}
	if scores.calls != 0 {
		t.Errorf("Odds API scores called %d times; ESPN path must spend no credits", scores.calls)
	}
}

func TestUpdateTeamStatsFromESPNClaimsEachFinalOnce(t *testing.T) {
	// The Odds API reissued the event id when the game moved up 5 hours:
	// both ids sit 'scheduled' on the same day. One real game, one credit.
	orig := teamNow.Add(-6 * time.Hour)
	moved := teamNow.Add(-11 * time.Hour)
	store := newFakeTeamStore(
		nbaFixture("old-id", "Detroit Pistons", "Boston Celtics", orig, "scheduled"),
		nbaFixture("new-id", "Detroit Pistons", "Boston Celtics", moved, "scheduled"),
	)
	final := espn.Result{EventID: "9", Status: espn.ResultFinal, HomeScore: 99, AwayScore: 101, StartTime: moved}
	results := &fakeResults{byGame: map[string][]espn.Result{"old-id": {final}, "new-id": {final}}}

	if err := espnService(store, nil, results, false).UpdateTeamStats("basketball_nba"); err != nil {
		t.Fatalf("UpdateTeamStats: %v", err)
	}
	if store.games["new-id"].Status != "finished" {
		t.Error("the id nearest ESPN's start should take the final")
	}
	if store.games["old-id"].Status != "scheduled" {
		t.Error("the orphaned id must stay scheduled for the reconciler")
	}
	if st := store.stats["Boston Celtics|basketball_nba"]; st == nil || st.Wins != 1 {
		t.Errorf("away record = %+v, want exactly 1 win", st)
	}

	// A later run with the new id finished must not hand the final to the orphan
	if err := espnService(store, nil, results, false).UpdateTeamStats("basketball_nba"); err != nil {
		t.Fatalf("second run: %v", err)
	}
	if store.games["old-id"].Status != "scheduled" || store.stats["Boston Celtics|basketball_nba"].Wins != 1 {
		t.Error("second run re-claimed a final already credited")
	}
}

func TestUpdateTeamStatsFromESPNDoubleheader(t *testing.T) {
	first := teamNow.Add(-10 * time.Hour)
	second := teamNow.Add(-6 * time.Hour)
	store := newFakeTeamStore(
		types.Game{ID: "g1", SportKey: "baseball_mlb", HomeTeam: "Chicago Cubs", AwayTeam: "St. Louis Cardinals", CommenceTime: first, Status: "scheduled"},
		types.Game{ID: "g2", SportKey: "baseball_mlb", HomeTeam: "Chicago Cubs", AwayTeam: "St. Louis Cardinals", CommenceTime: second, Status: "scheduled"},
	)
	rs := []espn.Result{
		{EventID: "a", Status: espn.ResultFinal, HomeScore: 3, AwayScore: 2, StartTime: first},
		{EventID: "b", Status: espn.ResultFinal, HomeScore: 1, AwayScore: 6, StartTime: second},
	}
	results := &fakeResults{byGame: map[string][]espn.Result{"g1": rs, "g2": rs}}
	if err := espnService(store, nil, results, false).UpdateTeamStats("baseball_mlb"); err != nil {
		t.Fatal(err)
	}
	if *store.games["g1"].HomeScore != 3 || *store.games["g2"].HomeScore != 1 {
		t.Errorf("doubleheader scores crossed: g1 %d g2 %d", *store.games["g1"].HomeScore, *store.games["g2"].HomeScore)
	}
	if st := store.stats["Chicago Cubs|baseball_mlb"]; st.Wins != 1 || st.Losses != 1 {
		t.Errorf("cubs = %+v, want 1-1", st)
	}
}

func TestUpdateTeamStatsESPNOutageFallsBackOnlyWhenEnabled(t *testing.T) {
	tip := teamNow.Add(-5 * time.Hour)
	mk := func() *fakeTeamStore {
		return newFakeTeamStore(nbaFixture("g", "Detroit Pistons", "Boston Celtics", tip, "scheduled"))
	}
	down := &fakeResults{err: errors.New("connection refused")}
	oddsScores := []api.GameScore{{GameID: "g", HomeTeam: "Detroit Pistons", AwayTeam: "Boston Celtics", HomeScore: 100, AwayScore: 90, Completed: true}}

	// Fallback on: the Odds API fills in
	store := mk()
	scores := &fakeScores{scores: oddsScores}
	if err := espnService(store, scores, down, true).UpdateTeamStats("basketball_nba"); err != nil {
		t.Fatalf("with fallback: %v", err)
	}
	if scores.calls != 1 || store.games["g"].Status != "finished" {
		t.Errorf("fallback: odds calls %d, game %+v", scores.calls, store.games["g"])
	}

	// Fallback off: error surfaces, no credits spent, game waits
	store = mk()
	scores = &fakeScores{scores: oddsScores}
	if err := espnService(store, scores, down, false).UpdateTeamStats("basketball_nba"); err == nil {
		t.Error("ESPN outage without fallback should report an error")
	}
	if scores.calls != 0 || store.games["g"].Status != "scheduled" {
		t.Errorf("no fallback: odds calls %d, status %s", scores.calls, store.games["g"].Status)
	}
}

func TestUpdateTeamStatsDefaultsToOddsAPI(t *testing.T) {
	store := newFakeTeamStore(nbaFixture("g", "Detroit Pistons", "Boston Celtics", teamNow.Add(-5*time.Hour), "scheduled"))
	scores := &fakeScores{scores: []api.GameScore{
		{GameID: "g", HomeTeam: "Detroit Pistons", AwayTeam: "Boston Celtics", HomeScore: 100, AwayScore: 90, Completed: true},
		{GameID: "new", HomeTeam: "Utah Jazz", AwayTeam: "Milwaukee Bucks", HomeScore: 1, AwayScore: 2, Completed: true},
	}}
	if err := NewTeamStatsService(store, scores).UpdateTeamStats("basketball_nba"); err != nil {
		t.Fatal(err)
	}
	if scores.calls != 1 || store.games["g"].Status != "finished" {
		t.Errorf("odds_api path: calls %d game %+v", scores.calls, store.games["g"])
	}
	if g := store.games["new"]; g == nil || g.Status != "finished" || g.SportKey != "basketball_nba" {
		t.Errorf("uncollected game should be stored and finished: %+v", g)
	}
}

// FinishedGames lets the fake store feed score-based consumers (rest, Elo)
func (s *fakeTeamStore) FinishedGames(sport string) ([]types.Game, error) {
	all, _ := s.GetGamesInWindow(sport, time.Time{}, time.Date(3000, 1, 1, 0, 0, 0, 0, time.UTC))
	var out []types.Game
	for _, g := range all {
		if g.HomeScore != nil && g.AwayScore != nil {
			out = append(out, g)
		}
	}
	return out, nil
}

// A game the ESPN path finishes is an ordinary scored game to the rest
// adjuster: tonight's away team, which played (and finished) last night,
// is on a back-to-back.
func TestESPNFinishedGameFeedsRestAdjuster(t *testing.T) {
	last := time.Date(2026, 12, 4, 0, 30, 0, 0, time.UTC) // 7:30 PM ET Dec 3
	store := newFakeTeamStore(nbaFixture("last", "Boston Celtics", "Detroit Pistons", last, "scheduled"))
	results := &fakeResults{byGame: map[string][]espn.Result{
		"last": {{EventID: "1", Status: espn.ResultFinal, HomeScore: 100, AwayScore: 95, StartTime: last}},
	}}
	if err := espnService(store, nil, results, false).UpdateTeamStats("basketball_nba"); err != nil {
		t.Fatal(err)
	}

	tonight := nbaFixture("tonight", "New York Knicks", "Detroit Pistons", last.Add(24*time.Hour), "scheduled")
	home, away := NewRestAdjuster(store, 0.04).Adjust(tonight, 0.5, 0.5)
	if home <= 0.5 || away >= 0.5 {
		t.Errorf("rest = %.3f/%.3f, want Pistons (back-to-back) marked down", home, away)
	}
}
