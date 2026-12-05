package espn

import (
	"encoding/json"
	"fmt"
	"math"
	"net/http"
	"strings"
	"sync"
	"time"

	"github.com/austinbyron/betanalysis/pkg/types"
	"github.com/rs/zerolog/log"
)

// Injury adjuster tuning. A player's importance is the mean of his share of
// team minutes (avgMinutes/240) and team points (avgPoints/team PPG),
// discounted by the share of team games he has actually played — a player
// hurt since October is already priced into the team's record. A full-time
// 36-minute, 25-point starter is worth ~0.18 share, i.e. ~5% win probability
// at the default shift of 0.3.
const (
	injuryCacheTTL      = time.Hour
	injuryStatsCacheTTL = 24 * time.Hour
	// injuryHorizon limits the adjustment to games starting soon: today's
	// "Out" says little about a game five days away.
	injuryHorizon = 36 * time.Hour
	// maxMissingShare caps one team's missing importance so a decimated
	// injury list can't swamp the blend.
	maxMissingShare = 0.5
	teamMinutes     = 240.0 // 5 players x 48 minutes
)

// injurySports lists the sports with a usable ESPN injury feed. NCAAB's
// feed is empty in practice; it is harmless (no outs, no shift).
var injurySports = map[string]bool{
	"basketball_nba":   true,
	"basketball_ncaab": true,
}

// InjuryAdjuster shifts basketball probabilities away from the side missing
// more of its rotation, from ESPN's free public injuries and per-athlete
// season stats JSON. Fails open on any fetch or parse error.
type InjuryAdjuster struct {
	siteBase  string // .../apis/site/v2/sports
	statsBase string // .../apis/common/v3/sports
	client    *http.Client
	shift     float64
	now       func() time.Time

	mu      sync.Mutex
	reports map[string]injuryReport // sport -> team missing shares
	stats   map[string]statsTable   // sport -> athlete season stats
}

type injuryReport struct {
	missing   map[string]float64 // normalized team key -> missing share
	fetchedAt time.Time
}

type athleteStats struct {
	teamID     string
	gamesPlay  float64
	avgMinutes float64
	avgPoints  float64
}

type statsTable struct {
	athletes  map[string]athleteStats // athlete id -> stats
	teamGames map[string]float64      // team id -> games played (max GP on roster)
	teamPPG   map[string]float64      // team id -> points per team game
	fetchedAt time.Time
}

// NewInjuryAdjuster creates an injury adjuster against the public ESPN API
func NewInjuryAdjuster(shift float64) *InjuryAdjuster {
	return &InjuryAdjuster{
		siteBase:  "https://site.api.espn.com/apis/site/v2/sports",
		statsBase: "https://site.web.api.espn.com/apis/common/v3/sports",
		client:    &http.Client{Timeout: 15 * time.Second},
		shift:     shift,
		now:       time.Now,
		reports:   make(map[string]injuryReport),
		stats:     make(map[string]statsTable),
	}
}

// Name implements analysis.GameAdjuster
func (a *InjuryAdjuster) Name() string { return "injuries" }

// Adjust implements analysis.GameAdjuster
func (a *InjuryAdjuster) Adjust(game types.Game, homeProb, awayProb float64) (float64, float64) {
	if a.shift == 0 || !injurySports[game.SportKey] {
		return homeProb, awayProb
	}
	if until := game.CommenceTime.Sub(a.now()); until > injuryHorizon || until < -6*time.Hour {
		return homeProb, awayProb
	}
	report, ok := a.report(game.SportKey)
	if !ok {
		return homeProb, awayProb
	}
	homeMissing := report.lookup(game.HomeTeam)
	awayMissing := report.lookup(game.AwayTeam)
	if homeMissing == 0 && awayMissing == 0 {
		return homeProb, awayProb
	}
	home := math.Max(0.01, math.Min(0.99, homeProb+a.shift*(awayMissing-homeMissing)))
	log.Debug().Str("game", game.ID).Float64("home_missing", homeMissing).Float64("away_missing", awayMissing).
		Float64("home_prob", home).Msg("Injury adjustment")
	return home, 1 - home
}

// MissingShares reports each side's missing rotation share, for display
func (a *InjuryAdjuster) MissingShares(game types.Game) (home, away float64, ok bool) {
	if !injurySports[game.SportKey] {
		return 0, 0, false
	}
	report, ok := a.report(game.SportKey)
	if !ok {
		return 0, 0, false
	}
	return report.lookup(game.HomeTeam), report.lookup(game.AwayTeam), true
}

// lookup finds a team by full name, falling back to its nickname suffix
// ("Los Angeles Clippers" vs ESPN's "LA Clippers")
func (r injuryReport) lookup(team string) float64 {
	key := strings.ToLower(strings.TrimSpace(team))
	if v, ok := r.missing[key]; ok {
		return v
	}
	for k, v := range r.missing {
		if strings.HasPrefix(k, "nick:") && strings.HasSuffix(key, " "+strings.TrimPrefix(k, "nick:")) {
			return v
		}
	}
	return 0
}

// report returns the sport's cached missing shares, refreshing hourly.
// A failed refresh keeps serving the previous report until the stats
// themselves age out; with nothing cached it fails open.
func (a *InjuryAdjuster) report(sport string) (injuryReport, bool) {
	a.mu.Lock()
	defer a.mu.Unlock()

	if r, ok := a.reports[sport]; ok && a.now().Sub(r.fetchedAt) < injuryCacheTTL {
		return r, true
	}
	lg, ok := leagues[sport]
	if !ok {
		return injuryReport{}, false
	}

	outs, err := a.fetchOuts(lg)
	if err != nil {
		log.Warn().Err(err).Str("sport", sport).Msg("Injury report fetch failed; probabilities unadjusted")
		r, ok := a.reports[sport]
		if ok && a.now().Sub(r.fetchedAt) < injuryStatsCacheTTL {
			return r, true
		}
		return injuryReport{}, false
	}

	report := injuryReport{missing: make(map[string]float64), fetchedAt: a.now()}
	if len(outs) > 0 {
		table, err := a.statsFor(sport, lg)
		if err != nil {
			log.Warn().Err(err).Str("sport", sport).Msg("Athlete stats fetch failed; probabilities unadjusted")
			return injuryReport{}, false
		}
		for _, o := range outs {
			share := table.importance(o.athleteID)
			if share == 0 {
				continue
			}
			for _, key := range o.teamKeys {
				report.missing[key] = math.Min(report.missing[key]+share, maxMissingShare)
			}
		}
	}
	a.reports[sport] = report
	return report, true
}

// importance is a player's share of team minutes and points, discounted by
// the share of team games he has played. Unknown athletes (never played,
// or below the stats feed's cutoff) count zero.
func (t statsTable) importance(athleteID string) float64 {
	s, ok := t.athletes[athleteID]
	if !ok || s.gamesPlay <= 0 {
		return 0
	}
	teamGames := t.teamGames[s.teamID]
	if teamGames <= 0 {
		return 0
	}
	minShare := s.avgMinutes / teamMinutes
	ptsShare := 0.0
	if ppg := t.teamPPG[s.teamID]; ppg > 0 {
		ptsShare = s.avgPoints / ppg
	}
	played := math.Min(s.gamesPlay/teamGames, 1)
	return (minShare + ptsShare) / 2 * played
}

type outPlayer struct {
	athleteID string
	teamKeys  []string
}

// injuriesResponse is the subset of the ESPN league injuries feed we read
type injuriesResponse struct {
	Injuries []struct {
		ID          string `json:"id"`
		DisplayName string `json:"displayName"`
		Injuries    []struct {
			Status  string `json:"status"`
			Athlete struct {
				Links []struct {
					Href string `json:"href"`
				} `json:"links"`
				Team struct {
					Name        string `json:"name"`
					DisplayName string `json:"displayName"`
				} `json:"team"`
			} `json:"athlete"`
		} `json:"injuries"`
	} `json:"injuries"`
}

// fetchOuts lists players ruled Out (or suspended) by team
func (a *InjuryAdjuster) fetchOuts(lg league) ([]outPlayer, error) {
	var resp injuriesResponse
	if err := a.getJSON(fmt.Sprintf("%s/%s/injuries", a.siteBase, lg.apiPath), &resp); err != nil {
		return nil, err
	}
	var outs []outPlayer
	for _, team := range resp.Injuries {
		for _, inj := range team.Injuries {
			if inj.Status != "Out" && inj.Status != "Suspension" {
				continue
			}
			id := athleteIDFromLinks(inj.Athlete.Links)
			if id == "" {
				continue
			}
			keys := []string{strings.ToLower(team.DisplayName)}
			if n := strings.ToLower(inj.Athlete.Team.Name); n != "" {
				keys = append(keys, "nick:"+n)
			}
			outs = append(outs, outPlayer{athleteID: id, teamKeys: keys})
		}
	}
	return outs, nil
}

// athleteIDFromLinks pulls the numeric id out of ".../id/4397020/..."
func athleteIDFromLinks(links []struct {
	Href string `json:"href"`
}) string {
	for _, l := range links {
		i := strings.Index(l.Href, "/id/")
		if i < 0 {
			continue
		}
		rest := l.Href[i+4:]
		if j := strings.IndexByte(rest, '/'); j >= 0 {
			rest = rest[:j]
		}
		if rest != "" {
			return rest
		}
	}
	return ""
}

// statsResponse is the subset of ESPN's statistics/byathlete feed we read
type statsResponse struct {
	Categories []struct {
		Name  string   `json:"name"`
		Names []string `json:"names"`
	} `json:"categories"`
	Athletes []struct {
		Athlete struct {
			ID     string `json:"id"`
			TeamID string `json:"teamId"`
		} `json:"athlete"`
		Categories []struct {
			Name   string    `json:"name"`
			Values []float64 `json:"values"`
		} `json:"categories"`
	} `json:"athletes"`
}

// statsFor returns the sport's season athlete stats, refreshed daily
func (a *InjuryAdjuster) statsFor(sport string, lg league) (statsTable, error) {
	if t, ok := a.stats[sport]; ok && a.now().Sub(t.fetchedAt) < injuryStatsCacheTTL {
		return t, nil
	}
	var resp statsResponse
	url := fmt.Sprintf("%s/%s/statistics/byathlete?limit=1000&isqualified=false", a.statsBase, lg.apiPath)
	if err := a.getJSON(url, &resp); err != nil {
		return statsTable{}, err
	}
	t, err := parseStats(resp)
	if err != nil {
		return statsTable{}, err
	}
	t.fetchedAt = a.now()
	a.stats[sport] = t
	return t, nil
}

func parseStats(resp statsResponse) (statsTable, error) {
	index := func(cat, name string) (int, bool) {
		for _, c := range resp.Categories {
			if c.Name != cat {
				continue
			}
			for i, n := range c.Names {
				if n == name {
					return i, true
				}
			}
		}
		return 0, false
	}
	gpIdx, ok1 := index("general", "gamesPlayed")
	minIdx, ok2 := index("general", "avgMinutes")
	ptsIdx, ok3 := index("offensive", "avgPoints")
	if !ok1 || !ok2 || !ok3 {
		return statsTable{}, fmt.Errorf("stats feed missing gamesPlayed/avgMinutes/avgPoints columns")
	}
	value := func(cats []struct {
		Name   string    `json:"name"`
		Values []float64 `json:"values"`
	}, cat string, i int) float64 {
		for _, c := range cats {
			if c.Name == cat && i < len(c.Values) {
				return c.Values[i]
			}
		}
		return 0
	}

	t := statsTable{
		athletes:  make(map[string]athleteStats),
		teamGames: make(map[string]float64),
		teamPPG:   make(map[string]float64),
	}
	teamPoints := make(map[string]float64)
	for _, a := range resp.Athletes {
		s := athleteStats{
			teamID:     a.Athlete.TeamID,
			gamesPlay:  value(a.Categories, "general", gpIdx),
			avgMinutes: value(a.Categories, "general", minIdx),
			avgPoints:  value(a.Categories, "offensive", ptsIdx),
		}
		if a.Athlete.ID == "" || s.teamID == "" {
			continue
		}
		t.athletes[a.Athlete.ID] = s
		if s.gamesPlay > t.teamGames[s.teamID] {
			t.teamGames[s.teamID] = s.gamesPlay
		}
		teamPoints[s.teamID] += s.avgPoints * s.gamesPlay
	}
	for team, pts := range teamPoints {
		if g := t.teamGames[team]; g > 0 {
			t.teamPPG[team] = pts / g
		}
	}
	return t, nil
}

func (a *InjuryAdjuster) getJSON(url string, out any) error {
	resp, err := a.client.Get(url)
	if err != nil {
		return err
	}
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		return fmt.Errorf("ESPN returned %d for %s", resp.StatusCode, url)
	}
	return json.NewDecoder(resp.Body).Decode(out)
}
