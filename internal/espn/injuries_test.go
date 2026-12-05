package espn

import (
	"math"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/austinbyron/betanalysis/pkg/types"
)

const injuriesJSON = `{"injuries":[
 {"id":"2","displayName":"Boston Celtics","injuries":[
  {"status":"Out","athlete":{"links":[{"href":"https://www.espn.com/nba/player/_/id/100/star"}],"team":{"name":"Celtics","displayName":"Boston Celtics"}}},
  {"status":"Day-To-Day","athlete":{"links":[{"href":"https://www.espn.com/nba/player/_/id/101/bench"}],"team":{"name":"Celtics","displayName":"Boston Celtics"}}},
  {"status":"Out","athlete":{"links":[{"href":"https://www.espn.com/nba/player/_/id/102/longterm"}],"team":{"name":"Celtics","displayName":"Boston Celtics"}}}
 ]},
 {"id":"12","displayName":"LA Clippers","injuries":[
  {"status":"Out","athlete":{"links":[{"href":"https://www.espn.com/nba/player/_/id/200/role"}],"team":{"name":"Clippers","displayName":"LA Clippers"}}}
 ]}
]}`

// Celtics: star 36 min / 30 pts all 20 games; teammate 34 min / 85 pts
// fills out team PPG to 115. Clippers: role player 24 min / 11.5 pts in
// 10 of 20 games. Athlete 102 never played (absent from the feed).
const statsJSON = `{"categories":[
 {"name":"general","names":["gamesPlayed","avgMinutes"]},
 {"name":"offensive","names":["avgPoints"]}],
 "athletes":[
 {"athlete":{"id":"100","teamId":"2"},"categories":[{"name":"general","values":[20,36]},{"name":"offensive","values":[30]}]},
 {"athlete":{"id":"101","teamId":"2"},"categories":[{"name":"general","values":[20,34]},{"name":"offensive","values":[85]}]},
 {"athlete":{"id":"200","teamId":"12"},"categories":[{"name":"general","values":[10,24]},{"name":"offensive","values":[11.5]}]},
 {"athlete":{"id":"201","teamId":"12"},"categories":[{"name":"general","values":[20,40]},{"name":"offensive","values":[109.25]}]}
]}`

func injuryServer(t *testing.T, fail *bool, calls *int) *InjuryAdjuster {
	t.Helper()
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		*calls++
		if *fail {
			http.Error(w, "nope", http.StatusInternalServerError)
			return
		}
		switch {
		case strings.HasSuffix(r.URL.Path, "/basketball/nba/injuries"):
			w.Write([]byte(injuriesJSON))
		case strings.HasSuffix(r.URL.Path, "/basketball/nba/statistics/byathlete"):
			w.Write([]byte(statsJSON))
		default:
			http.NotFound(w, r)
		}
	}))
	t.Cleanup(srv.Close)
	a := NewInjuryAdjuster(0.3)
	a.siteBase, a.statsBase = srv.URL, srv.URL
	return a
}

func nba(home, away string, in time.Duration) types.Game {
	return types.Game{ID: "g", SportKey: "basketball_nba", HomeTeam: home, AwayTeam: away, CommenceTime: time.Now().Add(in)}
}

func TestInjuryAdjusterShiftsAwayFromShortHandedSide(t *testing.T) {
	fail, calls := false, 0
	a := injuryServer(t, &fail, &calls)

	// Star importance: (36/240 + 30/115)/2 * 1 = (0.15 + 0.26087)/2 = 0.205435
	// Role (Clippers): team PPG = (11.5*10 + 109.25*20)/20 = 115;
	// (24/240 + 11.5/115)/2 * 10/20 = 0.05
	home, away, ok := a.MissingShares(nba("Boston Celtics", "Los Angeles Clippers", time.Hour))
	if !ok {
		t.Fatal("report unavailable")
	}
	if math.Abs(home-0.205435) > 1e-5 || math.Abs(away-0.05) > 1e-9 {
		t.Errorf("missing shares = %.6f / %.6f, want 0.205435 / 0.05", home, away)
	}

	h, aw := a.Adjust(nba("Boston Celtics", "Los Angeles Clippers", time.Hour), 0.6, 0.4)
	want := 0.6 + 0.3*(0.05-0.205435)
	if math.Abs(h-want) > 1e-5 || math.Abs(h+aw-1) > 1e-12 {
		t.Errorf("adjusted = %.5f/%.5f, want home %.5f", h, aw, want)
	}
}

func TestInjuryAdjusterPassThroughCases(t *testing.T) {
	fail, calls := false, 0
	a := injuryServer(t, &fail, &calls)

	cases := map[string]types.Game{
		"other sport": {SportKey: "baseball_mlb", HomeTeam: "Boston Celtics", AwayTeam: "X", CommenceTime: time.Now()},
		"far future":  nba("Boston Celtics", "Los Angeles Clippers", 72*time.Hour),
		"no injuries": nba("Denver Nuggets", "Utah Jazz", time.Hour),
	}
	for name, g := range cases {
		if h, aw := a.Adjust(g, 0.6, 0.4); h != 0.6 || aw != 0.4 {
			t.Errorf("%s: got %.3f/%.3f, want unchanged", name, h, aw)
		}
	}
}

func TestInjuryAdjusterFailsOpenAndCaches(t *testing.T) {
	fail, calls := true, 0
	a := injuryServer(t, &fail, &calls)
	g := nba("Boston Celtics", "Los Angeles Clippers", time.Hour)

	if h, _ := a.Adjust(g, 0.6, 0.4); h != 0.6 {
		t.Errorf("failed fetch must pass through, got %.3f", h)
	}

	fail = false
	a.Adjust(g, 0.6, 0.4)
	before := calls
	a.Adjust(g, 0.6, 0.4)
	a.Adjust(g, 0.6, 0.4)
	if calls != before {
		t.Errorf("cached report re-fetched: %d extra calls", calls-before)
	}

	// After the report TTL a failed refresh keeps serving the last report
	now := time.Now()
	a.now = func() time.Time { return now.Add(2 * time.Hour) }
	fail = true
	g.CommenceTime = now.Add(2*time.Hour + time.Minute)
	if h, _ := a.Adjust(g, 0.6, 0.4); h == 0.6 {
		t.Error("stale report should still apply after a failed refresh")
	}
}
