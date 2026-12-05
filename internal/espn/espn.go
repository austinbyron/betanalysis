// Package espn reads ESPN's free public scoreboard and standings APIs:
// gamecast links, final scores, and last season's records. Best-effort:
// a miss or failure yields no link or result, never an outage.
package espn

import (
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/austinbyron/betanalysis/internal/teams"
	"github.com/austinbyron/betanalysis/pkg/types"
	"github.com/rs/zerolog/log"
)

// league maps an Odds API sport key to ESPN's API path and web slug.
// query narrows the scoreboard: ESPN's college basketball default is the
// featured games only (one or two a night), so NCAAB asks for all of
// Division I (group 50) with a limit above any real slate.
type league struct {
	apiPath string
	webPath string
	query   string
}

var leagues = map[string]league{
	"baseball_mlb":           {"baseball/mlb", "mlb", ""},
	"americanfootball_nfl":   {"football/nfl", "nfl", ""},
	"americanfootball_ncaaf": {"football/college-football", "college-football", "&limit=500"},
	"basketball_nba":         {"basketball/nba", "nba", ""},
	"basketball_ncaab":       {"basketball/mens-college-basketball", "mens-college-basketball", "&groups=50&limit=500"},
}

// Supports reports whether a sport key has an ESPN league mapping
func Supports(sportKey string) bool {
	_, ok := leagues[sportKey]
	return ok
}

// ErrUnsupportedSport is returned for sport keys with no ESPN mapping
var ErrUnsupportedSport = errors.New("no ESPN league mapping for sport")

// retryEmptyAfter re-fetches a day whose scoreboard came back empty or
// failed — rosters publish early, so this mostly covers transient errors.
// The same window paces re-fetches of days whose matched game hasn't
// reached a terminal status yet (see GameResult).
const retryEmptyAfter = 15 * time.Minute

// lateNightCutoff: a game starting before this hour (ET) may sit on the
// previous day's scoreboard — West Coast and Hawaii tips run past midnight.
const lateNightCutoff = 6

// Result statuses, collapsed from ESPN's status.type.name
const (
	ResultFinal     = "final"
	ResultPostponed = "postponed"
	ResultCanceled  = "canceled"
	ResultPending   = "pending" // scheduled, in progress, delayed, ...
)

// Result is the outcome of an ESPN scoreboard event. Scores are oriented
// to the game that was looked up: when ESPN lists a neutral-site game
// with home and away the other way round, the scores are swapped back.
type Result struct {
	EventID   string
	Status    string
	HomeScore int
	AwayScore int
	StartTime time.Time
}

// Terminal reports whether the game can no longer produce a score update
func (r Result) Terminal() bool {
	return r.Status == ResultFinal || r.Status == ResultPostponed || r.Status == ResultCanceled
}

// event is one scoreboard entry in ESPN's own orientation and spelling
type event struct {
	home, away string
	url        string
	result     Result
}

type dayEvents struct {
	events    []event
	err       error // fetch or decode failure; the day is retried
	fetchedAt time.Time
}

// Linker matches games to ESPN events, one cached scoreboard fetch per
// sport per (Eastern-time) day. Team names match exactly when the feeds
// agree, then through the shared teams matcher (accents, aliases,
// abbreviations), then with home and away swapped (neutral sites), then
// on one compatible team plus a shared nickname — each step only when
// exactly one ESPN matchup fits.
type Linker struct {
	baseURL string
	client  *http.Client
	loc     *time.Location

	mu    sync.Mutex
	cache map[string]dayEvents // "sport|YYYYMMDD"
}

// NewLinker creates a Linker against the public ESPN API
func NewLinker() *Linker {
	loc, err := time.LoadLocation("America/New_York")
	if err != nil {
		loc = time.UTC
	}
	return &Linker{
		baseURL: "https://site.api.espn.com",
		client:  &http.Client{Timeout: 10 * time.Second},
		loc:     loc,
		cache:   make(map[string]dayEvents),
	}
}

// GameURL returns the ESPN gamecast link for a game, or "" when the sport
// is unmapped, the scoreboard is unreachable, or no event matches.
func (l *Linker) GameURL(game types.Game) string {
	m, _ := l.resolve(game, func(day dayEvents, _ []match) bool {
		return day.err != nil || len(day.events) == 0
	})
	if len(m) == 0 {
		return ""
	}
	return m[0].url
}

// GameResult returns the outcome of the ESPN event matching the game's
// matchup on its (Eastern-time) date. On a doubleheader day the event
// starting nearest the game's commence time wins. ok is false when the
// sport is unmapped, the scoreboard is unreachable, or nothing matches.
func (l *Linker) GameResult(game types.Game) (Result, bool) {
	rs, err := l.MatchupResults(game)
	if err != nil || len(rs) == 0 {
		return Result{}, false
	}
	best := rs[0]
	for _, r := range rs[1:] {
		if absDuration(r.StartTime.Sub(game.CommenceTime)) < absDuration(best.StartTime.Sub(game.CommenceTime)) {
			best = r
		}
	}
	return best, true
}

// MatchupResults returns every ESPN event for the game's matchup on its
// (Eastern-time) date — more than one on a doubleheader day — with scores
// oriented to the game. A nil error with no results means ESPN answered
// but has no such matchup; an error means the scoreboard could not be
// read (or the sport is unmapped), so the caller can retry or fall back.
func (l *Linker) MatchupResults(game types.Game) ([]Result, error) {
	if !Supports(game.SportKey) {
		return nil, fmt.Errorf("%w: %s", ErrUnsupportedSport, game.SportKey)
	}
	m, err := l.resolve(game, func(day dayEvents, matched []match) bool {
		if day.err != nil || len(day.events) == 0 {
			return true
		}
		for _, x := range matched {
			if !x.result.Terminal() {
				return true
			}
		}
		return false
	})
	if len(m) == 0 {
		return nil, err
	}
	out := make([]Result, len(m))
	for i, x := range m {
		out[i] = x.result
	}
	return out, nil
}

// match is an event resolved for one game, oriented to that game
type match struct {
	url    string
	result Result
}

// resolve finds the game's events on its ET date, then — for games that
// start after midnight ET — on the previous date. err reports a failed
// scoreboard read when nothing matched.
func (l *Linker) resolve(game types.Game, wantsRefresh func(dayEvents, []match) bool) ([]match, error) {
	lg, ok := leagues[game.SportKey]
	if !ok {
		return nil, fmt.Errorf("%w: %s", ErrUnsupportedSport, game.SportKey)
	}
	local := game.CommenceTime.In(l.loc)
	dates := []string{local.Format("20060102")}
	if local.Hour() < lateNightCutoff {
		dates = append(dates, local.AddDate(0, 0, -1).Format("20060102"))
	}

	var firstErr error
	for _, date := range dates {
		day, m := l.day(lg, game, date, wantsRefresh)
		if len(m) > 0 {
			return m, nil
		}
		if day.err != nil && firstErr == nil {
			firstErr = day.err
		}
	}
	return nil, firstErr
}

// day returns the cached scoreboard for one date and the game's matches
// on it, re-fetching when there is no cache entry or when wantsRefresh
// says the entry is incomplete and it is older than retryEmptyAfter.
func (l *Linker) day(lg league, game types.Game, date string, wantsRefresh func(dayEvents, []match) bool) (dayEvents, []match) {
	key := game.SportKey + "|" + date

	l.mu.Lock()
	defer l.mu.Unlock()
	day, ok := l.cache[key]
	var m []match
	if ok {
		m = matchEvents(day.events, game)
	}
	if !ok || (wantsRefresh(day, m) && time.Since(day.fetchedAt) > retryEmptyAfter) {
		events, err := l.fetchDay(lg, date)
		day = dayEvents{events: events, err: err, fetchedAt: time.Now()}
		l.cache[key] = day
		m = matchEvents(day.events, game)
	}
	return day, m
}

// matchEvents applies the matching ladder to one day's events
func matchEvents(events []event, game types.Game) []match {
	steps := []struct {
		fits    func(e event) bool
		swapped bool
	}{
		{func(e event) bool {
			return strings.EqualFold(e.home, game.HomeTeam) && strings.EqualFold(e.away, game.AwayTeam)
		}, false},
		{func(e event) bool {
			return teams.Compatible(e.home, game.HomeTeam) && teams.Compatible(e.away, game.AwayTeam)
		}, false},
		{func(e event) bool {
			return teams.Compatible(e.home, game.AwayTeam) && teams.Compatible(e.away, game.HomeTeam)
		}, true},
		{func(e event) bool { return nicknameFit(e.home, e.away, game.HomeTeam, game.AwayTeam) }, false},
		{func(e event) bool { return nicknameFit(e.home, e.away, game.AwayTeam, game.HomeTeam) }, true},
	}
	for _, step := range steps {
		var found []event
		for _, e := range events {
			if step.fits(e) {
				found = append(found, e)
			}
		}
		if len(found) == 0 {
			continue
		}
		// Every hit must be the same ESPN matchup (doubleheaders repeat
		// it); two different matchups fitting means the names are too
		// loose to trust.
		for _, e := range found[1:] {
			if e.home != found[0].home || e.away != found[0].away {
				return nil
			}
		}
		out := make([]match, len(found))
		for i, e := range found {
			r := e.result
			if step.swapped {
				r.HomeScore, r.AwayScore = r.AwayScore, r.HomeScore
			}
			out[i] = match{url: e.url, result: r}
		}
		return out
	}
	return nil
}

// nicknameFit: one side compatible, the other sharing its nickname —
// "CSU Northridge Matadors" vs "Cal State Northridge Matadors" opposite a
// clean match. A team plays once a day, so the strong side anchors it.
func nicknameFit(espnHome, espnAway, home, away string) bool {
	return (teams.Compatible(espnHome, home) && teams.SameNickname(espnAway, away)) ||
		(teams.Compatible(espnAway, away) && teams.SameNickname(espnHome, home))
}

func absDuration(d time.Duration) time.Duration {
	if d < 0 {
		return -d
	}
	return d
}

// fetchDay pulls one day's scoreboard
func (l *Linker) fetchDay(lg league, date string) ([]event, error) {
	url := fmt.Sprintf("%s/apis/site/v2/sports/%s/scoreboard?dates=%s%s", l.baseURL, lg.apiPath, date, lg.query)
	resp, err := l.client.Get(url)
	if err != nil {
		log.Debug().Err(err).Str("date", date).Msg("ESPN scoreboard fetch failed")
		return nil, fmt.Errorf("ESPN scoreboard %s %s: %w", lg.apiPath, date, err)
	}
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		log.Debug().Int("status", resp.StatusCode).Str("date", date).Msg("ESPN scoreboard fetch failed")
		return nil, fmt.Errorf("ESPN scoreboard %s %s: status %d", lg.apiPath, date, resp.StatusCode)
	}

	var payload struct {
		Events []struct {
			ID     string `json:"id"`
			Date   string `json:"date"`
			Status struct {
				Type struct {
					Name string `json:"name"`
				} `json:"type"`
			} `json:"status"`
			Competitions []struct {
				Competitors []struct {
					HomeAway string `json:"homeAway"`
					Score    string `json:"score"`
					Team     struct {
						DisplayName string `json:"displayName"`
					} `json:"team"`
				} `json:"competitors"`
			} `json:"competitions"`
		} `json:"events"`
	}
	if err := json.NewDecoder(resp.Body).Decode(&payload); err != nil {
		log.Debug().Err(err).Msg("ESPN scoreboard decode failed")
		return nil, fmt.Errorf("ESPN scoreboard %s %s: decode: %w", lg.apiPath, date, err)
	}

	events := make([]event, 0, len(payload.Events))
	for _, ev := range payload.Events {
		if len(ev.Competitions) == 0 {
			continue
		}
		e := event{result: Result{EventID: ev.ID, Status: mapStatus(ev.Status.Type.Name), StartTime: parseEventTime(ev.Date)}}
		for _, c := range ev.Competitions[0].Competitors {
			switch c.HomeAway {
			case "home":
				e.home = c.Team.DisplayName
				e.result.HomeScore, _ = strconv.Atoi(c.Score)
			case "away":
				e.away = c.Team.DisplayName
				e.result.AwayScore, _ = strconv.Atoi(c.Score)
			}
		}
		if e.home == "" || e.away == "" {
			continue
		}
		e.url = fmt.Sprintf("https://www.espn.com/%s/game/_/gameId/%s", lg.webPath, ev.ID)
		events = append(events, e)
	}
	return events, nil
}

func mapStatus(name string) string {
	switch name {
	case "STATUS_FINAL":
		return ResultFinal
	case "STATUS_POSTPONED":
		return ResultPostponed
	case "STATUS_CANCELED", "STATUS_CANCELLED":
		return ResultCanceled
	default:
		return ResultPending
	}
}

// parseEventTime handles ESPN's minute-precision timestamps ("2026-07-08T22:40Z")
func parseEventTime(s string) time.Time {
	for _, layout := range []string{"2006-01-02T15:04Z", time.RFC3339} {
		if t, err := time.Parse(layout, s); err == nil {
			return t
		}
	}
	return time.Time{}
}
