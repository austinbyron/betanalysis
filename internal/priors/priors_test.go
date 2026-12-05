package priors

import (
	"fmt"
	"math"
	"testing"
	"time"

	"github.com/austinbyron/betanalysis/internal/espn"
	"github.com/austinbyron/betanalysis/pkg/types"
)

type fakeStore struct {
	seeded        map[string][]types.TeamPrior // by sport
	finishedGames map[string]int
	hasPriors     map[string]bool
}

func newFakeStore() *fakeStore {
	return &fakeStore{
		seeded:        make(map[string][]types.TeamPrior),
		finishedGames: make(map[string]int),
		hasPriors:     make(map[string]bool),
	}
}

func (f *fakeStore) SeedTeamPrior(p types.TeamPrior) error {
	f.seeded[p.SportKey] = append(f.seeded[p.SportKey], p)
	return nil
}
func (f *fakeStore) CountFinishedGames(sport string) (int, error) { return f.finishedGames[sport], nil }
func (f *fakeStore) HasTeamPriors(sport string) (bool, error)     { return f.hasPriors[sport], nil }

type fakeStandings struct {
	records map[string][]espn.TeamRecord
	seasons []int
}

func (f *fakeStandings) Standings(sport string, season int) ([]espn.TeamRecord, error) {
	f.seasons = append(f.seasons, season)
	if r, ok := f.records[sport]; ok {
		return r, nil
	}
	return nil, fmt.Errorf("no standings for %s", sport)
}

func TestSeedFromSeasonRegressesRecords(t *testing.T) {
	store := newFakeStore()
	standings := &fakeStandings{records: map[string][]espn.TeamRecord{
		"americanfootball_nfl": {
			{Name: "Patriots", Wins: 14, Losses: 3},
			{Name: "Jets", Wins: 4, Losses: 13},
		},
	}}

	seeded, err := SeedFromSeason(store, standings, "americanfootball_nfl", 2025, 16)
	if err != nil {
		t.Fatalf("SeedFromSeason: %v", err)
	}
	if seeded != 2 {
		t.Fatalf("seeded = %d, want 2", seeded)
	}

	pats := store.seeded["americanfootball_nfl"][0]
	// 14/17 = .8235 regressed 1/3 to .500 → .7157 → 11.45 of 16 pseudo-wins
	wantP := 0.5/3 + (14.0/17)*(2.0/3)
	if math.Abs(pats.PriorWins-wantP*16) > 1e-9 {
		t.Errorf("Patriots prior wins = %v, want %v", pats.PriorWins, wantP*16)
	}
	if math.Abs(pats.PriorWins+pats.PriorLosses-16) > 1e-9 {
		t.Errorf("pseudo-games must total 16, got %v", pats.PriorWins+pats.PriorLosses)
	}
	if pats.Source != "espn-standings-2025" {
		t.Errorf("source = %q", pats.Source)
	}
}

func TestAutoSeedOnlySeedsColdSports(t *testing.T) {
	store := newFakeStore()
	store.finishedGames["baseball_mlb"] = 120 // mid-season, leave alone
	store.hasPriors["basketball_nba"] = true  // already seeded, leave alone
	standings := &fakeStandings{records: map[string][]espn.TeamRecord{
		"americanfootball_nfl": {{Name: "Patriots", Wins: 14, Losses: 3}},
	}}

	now := time.Date(2026, 8, 15, 0, 0, 0, 0, time.UTC)
	sports := []string{"baseball_mlb", "basketball_nba", "americanfootball_nfl", "americanfootball_ncaaf"}
	AutoSeed(store, standings, sports, now)

	if len(store.seeded["baseball_mlb"]) != 0 {
		t.Error("a sport with recorded games must not be seeded")
	}
	if len(store.seeded["basketball_nba"]) != 0 {
		t.Error("a sport with existing priors must not be reseeded")
	}
	if len(store.seeded["americanfootball_nfl"]) != 1 {
		t.Errorf("cold NFL must be seeded, got %d", len(store.seeded["americanfootball_nfl"]))
	}
	// NCAAF standings errored (no fixture) — logged and skipped, no panic
	if len(store.seeded["americanfootball_ncaaf"]) != 0 {
		t.Error("failed standings fetch must seed nothing")
	}
	for _, season := range standings.seasons {
		if season != 2025 {
			t.Errorf("season = %d, want 2025 (last completed before Aug 2026)", season)
		}
	}
}

// seasonStandings serves records per (sport, season)
type seasonStandings struct {
	records map[string]map[int][]espn.TeamRecord
	seasons []int
}

func (f *seasonStandings) Standings(sport string, season int) ([]espn.TeamRecord, error) {
	f.seasons = append(f.seasons, season)
	if r, ok := f.records[sport][season]; ok {
		return r, nil
	}
	return nil, fmt.Errorf("no standings for %s %d", sport, season)
}

func TestSeasons(t *testing.T) {
	cases := []struct {
		sport         string
		now           time.Time
		last, current int
	}{
		{"americanfootball_nfl", time.Date(2026, 8, 15, 0, 0, 0, 0, time.UTC), 2025, 0},
		{"baseball_mlb", time.Date(2027, 3, 1, 0, 0, 0, 0, time.UTC), 2026, 0},
		// ESPN names basketball seasons by the year they end in
		{"basketball_nba", time.Date(2026, 12, 5, 0, 0, 0, 0, time.UTC), 2026, 2027},
		{"basketball_ncaab", time.Date(2027, 2, 1, 0, 0, 0, 0, time.UTC), 2026, 2027},
		{"basketball_nba", time.Date(2026, 7, 1, 0, 0, 0, 0, time.UTC), 2026, 2027},
	}
	for _, c := range cases {
		last, current := Seasons(c.sport, c.now)
		if last != c.last || current != c.current {
			t.Errorf("Seasons(%s, %s) = %d, %d; want %d, %d", c.sport, c.now.Format("2006-01"), last, current, c.last, c.current)
		}
	}
}

func TestAutoSeedBasketballMidSeasonAddsCurrentRecord(t *testing.T) {
	store := newFakeStore()
	standings := &seasonStandings{records: map[string]map[int][]espn.TeamRecord{
		"basketball_nba": {
			2026: {{Name: "Detroit Pistons", Wins: 60, Losses: 22}, {Name: "Charlotte Hornets", Wins: 20, Losses: 62}},
			2027: {{Name: "Detroit Pistons", Wins: 18, Losses: 4}, {Name: "Charlotte Hornets", Wins: 5, Losses: 15}},
		},
		"basketball_ncaab": {
			2026: {{Name: "Duke Blue Devils", Wins: 30, Losses: 5}},
			// 2027 unavailable: last season only
		},
	}}
	AutoSeed(store, standings, []string{"basketball_nba", "basketball_ncaab"}, time.Date(2026, 12, 5, 0, 0, 0, 0, time.UTC))

	nba := store.seeded["basketball_nba"]
	if len(nba) != 2 {
		t.Fatalf("nba seeded = %d, want 2", len(nba))
	}
	det := nba[0]
	wantP := 0.5/3 + (60.0/82)*(2.0/3)
	if math.Abs(det.PriorWins-(wantP*16+18)) > 1e-9 || math.Abs(det.PriorLosses-((1-wantP)*16+4)) > 1e-9 {
		t.Errorf("Pistons prior = %.2f-%.2f, want regressed 16 pseudo-games + 18-4", det.PriorWins, det.PriorLosses)
	}
	if det.Source != "espn-standings-2026+2027" {
		t.Errorf("source = %q", det.Source)
	}

	duke := store.seeded["basketball_ncaab"]
	if len(duke) != 1 || math.Abs(duke[0].PriorWins+duke[0].PriorLosses-16) > 1e-9 || duke[0].Source != "espn-standings-2026" {
		t.Errorf("ncaab without current standings = %+v, want last season only", duke)
	}
}

func TestSeedWithCurrentNewTeamStartsEven(t *testing.T) {
	store := newFakeStore()
	standings := &seasonStandings{records: map[string]map[int][]espn.TeamRecord{
		"basketball_ncaab": {
			2026: {{Name: "Duke Blue Devils", Wins: 30, Losses: 5}},
			2027: {{Name: "Duke Blue Devils", Wins: 7, Losses: 1}, {Name: "New Haven Chargers", Wins: 2, Losses: 6}},
		},
	}}
	n, err := SeedWithCurrent(store, standings, "basketball_ncaab", 2026, 2027, 16)
	if err != nil || n != 2 {
		t.Fatalf("seeded %d, err %v", n, err)
	}
	nh := store.seeded["basketball_ncaab"][1]
	if nh.TeamName != "New Haven Chargers" || nh.PriorWins != 10 || nh.PriorLosses != 14 {
		t.Errorf("new team = %+v, want 8+2 / 8+6", nh)
	}
}
