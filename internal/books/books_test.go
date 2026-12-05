package books

import (
	"errors"
	"os"
	"testing"
	"time"

	"github.com/austinbyron/betanalysis/pkg/types"
)

// fixtureFetcher serves testdata files by URL substring
type fixtureFetcher struct {
	files map[string]string // url substring -> path
	urls  []string
}

func (f *fixtureFetcher) Get(url string) ([]byte, error) {
	f.urls = append(f.urls, url)
	for sub, path := range f.files {
		if contains(url, sub) {
			return os.ReadFile(path)
		}
	}
	return nil, errors.New("no fixture for " + url)
}

func contains(s, sub string) bool { return len(sub) > 0 && len(s) >= len(sub) && indexOf(s, sub) >= 0 }

func indexOf(s, sub string) int {
	for i := 0; i+len(sub) <= len(s); i++ {
		if s[i:i+len(sub)] == sub {
			return i
		}
	}
	return -1
}

func f64(v float64) *float64 { return &v }

func TestBovadaParsesGameLines(t *testing.T) {
	src := NewBovada(&fixtureFetcher{files: map[string]string{"football/nfl": "testdata/bovada_nfl.json"}})
	if src.Name() != "bovada" {
		t.Errorf("name = %q", src.Name())
	}
	lines, err := src.Fetch("americanfootball_nfl")
	if err != nil {
		t.Fatalf("Fetch: %v", err)
	}
	if len(lines) != 2 {
		t.Fatalf("lines = %d, want 2", len(lines))
	}
	l := lines[0]
	if l.Home != "Seattle Seahawks" || l.Away != "New England Patriots" {
		t.Errorf("teams = %q @ %q", l.Away, l.Home)
	}
	if l.Bookmaker != "bovada" {
		t.Errorf("bookmaker = %q", l.Bookmaker)
	}
	if want := time.UnixMilli(1788999600000).UTC(); !l.Commence.Equal(want) {
		t.Errorf("commence = %v, want %v", l.Commence, want)
	}
	if l.HomeML == nil || l.AwayML == nil || *l.AwayML != 2.6 || *l.HomeML < 1.54 || *l.HomeML > 1.55 {
		t.Errorf("moneyline = %v/%v, want home ~1.5405 away 2.6", deref(l.HomeML), deref(l.AwayML))
	}
	if l.HomeSpread == nil || *l.HomeSpread != -3.5 || l.AwaySpread == nil || *l.AwaySpread != 3.5 {
		t.Errorf("spread = %v/%v, want -3.5/+3.5", deref(l.HomeSpread), deref(l.AwaySpread))
	}
	if l.HomeSpreadOdds == nil || l.AwaySpreadOdds == nil {
		t.Error("spread odds missing")
	}
	if l.Total == nil || *l.Total != 44 || l.OverOdds == nil || l.UnderOdds == nil {
		t.Errorf("total = %v (%v/%v), want 44", deref(l.Total), deref(l.OverOdds), deref(l.UnderOdds))
	}
}

type bytesFetcher []byte

func (b bytesFetcher) Get(string) ([]byte, error) { return []byte(b), nil }

func TestBovadaEmptySlateIsNotAnError(t *testing.T) {
	lines, err := NewBovada(bytesFetcher("{}")).Fetch("baseball_mlb")
	if err != nil || len(lines) != 0 {
		t.Errorf("empty slate: lines=%v err=%v", lines, err)
	}
}

func TestBovadaUnsupportedSport(t *testing.T) {
	src := NewBovada(&fixtureFetcher{})
	if _, err := src.Fetch("soccer_epl"); !errors.Is(err, ErrUnsupportedSport) {
		t.Errorf("err = %v, want ErrUnsupportedSport", err)
	}
}

func TestDraftKingsParsesMainMarkets(t *testing.T) {
	src := NewDraftKings(&fixtureFetcher{files: map[string]string{
		"leagues/88808": "testdata/draftkings_nfl.json",
		"leagues/84240": "testdata/draftkings_mlb.json",
		"leagues/87637": "testdata/draftkings_ncaaf.json",
	}})
	if src.Name() != "draftkings" {
		t.Errorf("name = %q", src.Name())
	}

	nfl, err := src.Fetch("americanfootball_nfl")
	if err != nil {
		t.Fatalf("Fetch nfl: %v", err)
	}
	if len(nfl) != 2 {
		t.Fatalf("nfl lines = %d, want 2", len(nfl))
	}
	l := nfl[0]
	if l.Home != "SEA Seahawks" || l.Away != "NE Patriots" || l.Bookmaker != "draftkings" {
		t.Errorf("line = %+v", l)
	}
	if want := time.Date(2026, 9, 10, 0, 20, 0, 0, time.UTC); !l.Commence.Equal(want) {
		t.Errorf("commence = %v, want %v", l.Commence, want)
	}
	if l.AwayML == nil || *l.AwayML != 2.5 || l.HomeML == nil || *l.HomeML < 1.55 || *l.HomeML > 1.56 {
		t.Errorf("moneyline = %v/%v", deref(l.HomeML), deref(l.AwayML))
	}
	if l.HomeSpread == nil || l.AwaySpread == nil || *l.HomeSpread != -*l.AwaySpread {
		t.Errorf("spread = %v/%v", deref(l.HomeSpread), deref(l.AwaySpread))
	}
	if l.Total == nil || l.OverOdds == nil || l.UnderOdds == nil {
		t.Errorf("total missing: %+v", l)
	}

	// MLB fixture: first event was already in progress (skipped); DK names
	// the run line differently so MLB carries moneyline + total only
	mlb, err := src.Fetch("baseball_mlb")
	if err != nil || len(mlb) != 1 || mlb[0].Home != "PHI Phillies" || mlb[0].HomeML == nil || mlb[0].Total == nil {
		t.Errorf("mlb = %v, %+v", err, mlb)
	}
	ncaaf, err := src.Fetch("americanfootball_ncaaf")
	if err != nil || len(ncaaf) != 2 || ncaaf[0].Away != "SMU" {
		t.Errorf("ncaaf = %v, %+v", err, ncaaf)
	}
}

func TestDraftKingsSkipsStartedEvents(t *testing.T) {
	fx := &fixtureFetcher{files: map[string]string{"leagues/88808": "testdata/draftkings_nfl_started.json"}}
	src := NewDraftKings(fx)
	lines, err := src.Fetch("americanfootball_nfl")
	if err != nil {
		t.Fatal(err)
	}
	if len(lines) != 1 {
		t.Errorf("lines = %d, want 1 (STARTED event skipped)", len(lines))
	}
}

func TestMatchLinksLinesToGamesByNicknameAndTime(t *testing.T) {
	kick := time.Date(2026, 9, 10, 0, 20, 0, 0, time.UTC)
	games := []types.Game{
		{ID: "g1", SportKey: "americanfootball_nfl", HomeTeam: "Seattle Seahawks", AwayTeam: "New England Patriots", CommenceTime: kick},
		{ID: "g2", SportKey: "americanfootball_nfl", HomeTeam: "Los Angeles Rams", AwayTeam: "San Francisco 49ers", CommenceTime: kick.Add(72 * time.Hour)},
		{ID: "g3", SportKey: "americanfootball_ncaaf", HomeTeam: "Florida State Seminoles", AwayTeam: "SMU Mustangs", CommenceTime: kick},
	}
	now := time.Date(2026, 9, 7, 5, 0, 0, 0, time.UTC)
	lines := []Line{
		{Home: "SEA Seahawks", Away: "NE Patriots", Commence: kick, Bookmaker: "draftkings",
			HomeML: f64(1.55), AwayML: f64(2.5), HomeSpread: f64(-3.5), AwaySpread: f64(3.5),
			HomeSpreadOdds: f64(1.91), AwaySpreadOdds: f64(1.91), Total: f64(44), OverOdds: f64(1.87), UnderOdds: f64(1.95)},
		{Home: "Florida State", Away: "SMU", Commence: kick.Add(30 * time.Minute), Bookmaker: "draftkings", HomeML: f64(1.4), AwayML: f64(3.0)},
		{Home: "Dallas Cowboys", Away: "Philadelphia Eagles", Commence: kick, Bookmaker: "draftkings", HomeML: f64(2), AwayML: f64(1.9)},                      // not in slate
		{Home: "Seattle Seahawks", Away: "New England Patriots", Commence: kick.Add(30 * time.Hour), Bookmaker: "bovada", HomeML: f64(1.5), AwayML: f64(2.6)}, // too far even for the same-day fallback
	}

	odds, unmatched := Match(lines, games, "draftkings-scrape", now)
	if unmatched != 2 {
		t.Errorf("unmatched = %d, want 2", unmatched)
	}
	byKey := map[string]types.GameOdds{}
	for _, o := range odds {
		byKey[o.GameID+"/"+o.MarketType] = o
	}
	ml, ok := byKey["g1/"+types.MarketMoneyline]
	if !ok || *ml.HomeOdds != 1.55 || *ml.AwayOdds != 2.5 || ml.Bookmaker != "draftkings" || ml.Source != "draftkings-scrape" {
		t.Errorf("g1 moneyline = %+v", ml)
	}
	if !ml.RetrievedAt.Equal(now) || !ml.LastUpdate.Equal(now) {
		t.Errorf("timestamps should be the poll time: %+v", ml)
	}
	sp := byKey["g1/"+types.MarketSpread]
	if sp.HomeSpread == nil || *sp.HomeSpread != -3.5 || *sp.AwaySpread != 3.5 || *sp.HomeOdds != 1.91 {
		t.Errorf("g1 spread = %+v", sp)
	}
	tot := byKey["g1/"+types.MarketTotals]
	if tot.OverUnder == nil || *tot.OverUnder != 44 || *tot.OverOdds != 1.87 || *tot.UnderOdds != 1.95 {
		t.Errorf("g1 total = %+v", tot)
	}
	if _, ok := byKey["g3/"+types.MarketMoneyline]; !ok {
		t.Error("NCAAF line should match by name subset (SMU -> SMU Mustangs)")
	}
	if _, ok := byKey["g3/"+types.MarketSpread]; ok {
		t.Error("no spread row when the line has no spread")
	}
	if len(odds) != 4 {
		t.Errorf("odds rows = %d, want 4 (3 for g1 + 1 for g3)", len(odds))
	}
}

func TestMatchPrefersMoreSpecificNameOnSharedKickoff(t *testing.T) {
	kick := time.Date(2026, 9, 12, 16, 0, 0, 0, time.UTC)
	games := []types.Game{
		{ID: "gsu", SportKey: "americanfootball_ncaaf", HomeTeam: "Kennesaw State Owls", AwayTeam: "Georgia State Panthers", CommenceTime: kick},
		{ID: "uga", SportKey: "americanfootball_ncaaf", HomeTeam: "Georgia Bulldogs", AwayTeam: "Western Kentucky Hilltoppers", CommenceTime: kick},
	}
	lines := []Line{{Home: "Georgia", Away: "Western Kentucky", Commence: kick, Bookmaker: "draftkings", HomeML: f64(1.05), AwayML: f64(12)}}
	odds, unmatched := Match(lines, games, "x", kick)
	if unmatched != 0 || len(odds) != 1 || odds[0].GameID != "uga" {
		t.Errorf("odds = %+v unmatched %d, want uga", odds, unmatched)
	}
}

func TestMatchFallsBackToSameDayForPlaceholderKickoffs(t *testing.T) {
	placeholder := time.Date(2026, 9, 12, 16, 0, 0, 0, time.UTC) // aggregator TBD slot
	real := time.Date(2026, 9, 13, 2, 15, 0, 0, time.UTC)        // book's evening kickoff
	games := []types.Game{{ID: "utah", SportKey: "americanfootball_ncaaf", HomeTeam: "Utah Utes", AwayTeam: "Arkansas Razorbacks", CommenceTime: placeholder}}
	lines := []Line{{Home: "Utah (#21)", Away: "Arkansas", Commence: real, Bookmaker: "bovada", HomeML: f64(1.6), AwayML: f64(2.4)}}
	odds, unmatched := Match(lines, games, "x", real)
	if unmatched != 0 || len(odds) != 1 || odds[0].GameID != "utah" {
		t.Errorf("odds = %+v unmatched %d, want utah via same-day fallback", odds, unmatched)
	}

	// The fallback refuses when the pair is not unique in the day (doubleheader)
	dh := []types.Game{
		{ID: "dh1", SportKey: "baseball_mlb", HomeTeam: "Chicago Cubs", AwayTeam: "St. Louis Cardinals", CommenceTime: placeholder},
		{ID: "dh2", SportKey: "baseball_mlb", HomeTeam: "Chicago Cubs", AwayTeam: "St. Louis Cardinals", CommenceTime: placeholder.Add(4 * time.Hour)},
	}
	far := []Line{{Home: "CHI Cubs", Away: "STL Cardinals", Commence: placeholder.Add(10 * time.Hour), Bookmaker: "draftkings", HomeML: f64(1.8), AwayML: f64(2.0)}}
	if odds, unmatched := Match(far, dh, "x", real); unmatched != 1 || len(odds) != 0 {
		t.Errorf("ambiguous same-day pair must stay unmatched: odds=%+v unmatched=%d", odds, unmatched)
	}
}

func TestMatchPrefersClosestStartForDoubleheaders(t *testing.T) {
	first := time.Date(2026, 9, 12, 17, 0, 0, 0, time.UTC)
	games := []types.Game{
		{ID: "dh1", SportKey: "baseball_mlb", HomeTeam: "Chicago Cubs", AwayTeam: "St. Louis Cardinals", CommenceTime: first},
		{ID: "dh2", SportKey: "baseball_mlb", HomeTeam: "Chicago Cubs", AwayTeam: "St. Louis Cardinals", CommenceTime: first.Add(4 * time.Hour)},
	}
	lines := []Line{
		{Home: "CHI Cubs", Away: "STL Cardinals", Commence: first.Add(4*time.Hour + 5*time.Minute), Bookmaker: "draftkings", HomeML: f64(1.8), AwayML: f64(2.0)},
	}
	odds, unmatched := Match(lines, games, "x", first)
	if unmatched != 0 || len(odds) != 1 || odds[0].GameID != "dh2" {
		t.Errorf("odds = %+v unmatched %d, want dh2", odds, unmatched)
	}
}

func deref(p *float64) float64 {
	if p == nil {
		return 0
	}
	return *p
}

func TestDraftKingsBasketballLeagues(t *testing.T) {
	// League ids verified live 2026-12-04: the feeds' own leagues block
	// names 42648 "NBA" and 92483 "College Basketball (M)".
	f := &fixtureFetcher{files: map[string]string{
		"/leagues/42648": "testdata/draftkings_nba.json",
		"/leagues/92483": "testdata/draftkings_ncaab_basketball.json",
	}}
	src := NewDraftKings(f)
	nba, err := src.Fetch("basketball_nba")
	if err != nil {
		t.Fatalf("nba: %v", err)
	}
	if len(nba) != 7 {
		t.Errorf("nba lines = %d, want 7", len(nba))
	}
	if nba[0].Home != "DET Pistons" || nba[0].Away != "BOS Celtics" || nba[0].HomeML == nil || nba[0].Total == nil {
		t.Errorf("nba[0] = %+v", nba[0])
	}
	ncaab, err := src.Fetch("basketball_ncaab")
	if err != nil {
		t.Fatalf("ncaab: %v", err)
	}
	if len(ncaab) != 8 {
		t.Errorf("ncaab lines = %d, want 8", len(ncaab))
	}
}

// espnSpelling maps the fixtures' book spellings to ESPN displayNames —
// the closest free proxy for The Odds API's names.
var espnSpelling = map[string]string{
	"St. Johns":                "St. John's Red Storm",
	"Arizona":                  "Arizona Wildcats",
	"Gardner-Webb":             "Gardner-Webb Runnin' Bulldogs",
	"Queens NC":                "Queens University Royals",
	"Nicholls State":           "Nicholls Colonels",
	"A&M-Corpus Christi":       "Texas A&M-Corpus Christi Islanders",
	"Texas A&M Corpus Christi": "Texas A&M-Corpus Christi Islanders",
	"CSU Bakersfield":          "Cal State Bakersfield Roadrunners",
	"CSUN":                     "Cal State Northridge Matadors",
	"CS Bakersfield":           "Cal State Bakersfield Roadrunners",
	"CS Northridge":            "Cal State Northridge Matadors",
	"Oklahoma State":           "Oklahoma State Cowboys",
	"Saint Marys":              "Saint Mary's Gaels",
	"Saint Mary's CA":          "Saint Mary's Gaels",
	"Buffalo":                  "Buffalo Bulls",
	"Miami OH":                 "Miami (OH) RedHawks",
	"NC Central":               "North Carolina Central Eagles",
	"USC Upstate":              "South Carolina Upstate Spartans",
	"New Mexico":               "New Mexico Lobos",
	"New Mexico State":         "New Mexico State Aggies",
	"San Jose State":           "San José State Spartans",
	"Seattle":                  "Seattle U Redhawks",
	"Saint Joseph's":           "Saint Joseph's Hawks",
	"Villanova":                "Villanova Wildcats",
}

func espnGames(t *testing.T, lines []Line, swap map[string]bool) []types.Game {
	t.Helper()
	var games []types.Game
	for i, l := range lines {
		home, away := espnSpelling[l.Home], espnSpelling[l.Away]
		if home == "" || away == "" {
			t.Fatalf("no ESPN spelling for %q @ %q", l.Away, l.Home)
		}
		if swap[l.Home] {
			home, away = away, home
		}
		games = append(games, types.Game{ID: string(rune('a' + i)), SportKey: "basketball_ncaab",
			HomeTeam: home, AwayTeam: away, CommenceTime: l.Commence})
	}
	return games
}

func TestMatchCollegeBasketballBookSpellings(t *testing.T) {
	f := &fixtureFetcher{files: map[string]string{
		"/leagues/92483":     "testdata/draftkings_ncaab_basketball.json",
		"college-basketball": "testdata/bovada_ncaab.json",
	}}
	for _, src := range []Source{NewDraftKings(f), NewBovada(f)} {
		lines, err := src.Fetch("basketball_ncaab")
		if err != nil {
			t.Fatalf("%s: %v", src.Name(), err)
		}
		// Bovada lists Villanova at Saint Joseph's; ESPN has the reverse
		games := espnGames(t, lines, map[string]bool{"Saint Joseph's": true})
		odds, unmatched := Match(lines, games, src.Name(), time.Now())
		if unmatched != 0 {
			t.Errorf("%s: %d of %d lines unmatched", src.Name(), unmatched, len(lines))
		}
		for _, o := range odds {
			if o.MarketType != types.MarketMoneyline {
				continue
			}
			for i, l := range lines {
				if games[i].ID == o.GameID && l.HomeML != nil && *o.HomeOdds != *l.HomeML && games[i].HomeTeam == espnSpelling[l.Home] {
					t.Errorf("%s: %s home price %v, want %v", src.Name(), games[i].HomeTeam, *o.HomeOdds, *l.HomeML)
				}
			}
		}
	}
}

func TestMatchSwapsNeutralSiteLines(t *testing.T) {
	kick := time.Date(2026, 12, 6, 0, 30, 0, 0, time.UTC)
	games := []types.Game{{ID: "g", SportKey: "basketball_ncaab", HomeTeam: "Villanova Wildcats", AwayTeam: "Saint Joseph's Hawks", CommenceTime: kick}}
	lines := []Line{{Home: "Saint Joseph's", Away: "Villanova", Commence: kick, Bookmaker: "bovada",
		HomeML: f64(2.4), AwayML: f64(1.6), HomeSpread: f64(3.5), AwaySpread: f64(-3.5),
		HomeSpreadOdds: f64(1.9), AwaySpreadOdds: f64(1.95), Total: f64(140), OverOdds: f64(1.9), UnderOdds: f64(1.9)}}
	odds, unmatched := Match(lines, games, "bovada", kick)
	if unmatched != 0 || len(odds) != 3 {
		t.Fatalf("odds = %d unmatched = %d, want 3 rows", len(odds), unmatched)
	}
	for _, o := range odds {
		switch o.MarketType {
		case types.MarketMoneyline:
			if *o.HomeOdds != 1.6 || *o.AwayOdds != 2.4 {
				t.Errorf("moneyline not swapped: home %v away %v", *o.HomeOdds, *o.AwayOdds)
			}
		case types.MarketSpread:
			if *o.HomeSpread != -3.5 || *o.HomeOdds != 1.95 || *o.AwaySpread != 3.5 {
				t.Errorf("spread not swapped: %+v", o)
			}
		case types.MarketTotals:
			if *o.OverUnder != 140 {
				t.Errorf("total changed: %v", *o.OverUnder)
			}
		}
	}
}
