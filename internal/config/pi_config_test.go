package config

import (
	"strings"
	"testing"

	"github.com/spf13/viper"
)

// loadPiConfig parses deploy/config.pi.yaml — the file the Aug-31 flip
// copies onto the Pi — so tests can pin its invariants.
func loadPiConfig(t *testing.T) *Config {
	t.Helper()
	v := viper.New()
	v.SetConfigFile("../../deploy/config.pi.yaml")
	if err := v.ReadInConfig(); err != nil {
		t.Fatalf("read pi config: %v", err)
	}
	var cfg Config
	if err := v.Unmarshal(&cfg); err != nil {
		t.Fatalf("unmarshal pi config: %v", err)
	}
	return &cfg
}

func TestPiConfigFallLineup(t *testing.T) {
	cfg := loadPiConfig(t)

	wantSports := map[string]bool{
		"baseball_mlb":           true,
		"americanfootball_nfl":   true,
		"americanfootball_ncaaf": true,
		"basketball_nba":         true,
		"basketball_ncaab":       true,
	}
	if len(cfg.Sports()) != len(wantSports) {
		t.Fatalf("sports = %v, want exactly %d", cfg.Sports(), len(wantSports))
	}
	for _, s := range cfg.Sports() {
		if !wantSports[s] {
			t.Errorf("unexpected sport %q", s)
		}
		if _, ok := cfg.Scheduler.CollectCrons[s]; !ok {
			t.Errorf("sport %q has no collect_crons entry (default cadence would blow the free tier)", s)
		}
	}

	models := cfg.Contenders()
	if len(models) != 26 {
		t.Fatalf("contenders = %d, want 26", len(models))
	}
	byName := map[string]ModelConfig{}
	for _, m := range models {
		byName[m.Name] = m
		// Every contender must be sport-scoped: an unpinned contender
		// bets every collected sport with one bankroll.
		if len(m.Sports) == 0 {
			t.Errorf("contender %q has no sports filter", m.Name)
		}
	}
	football := map[string]string{
		"elo-nfl":        "americanfootball_nfl",
		"thompson-nfl":   "americanfootball_nfl",
		"winner-nfl":     "americanfootball_nfl",
		"elo-ncaaf":      "americanfootball_ncaaf",
		"thompson-ncaaf": "americanfootball_ncaaf",
		"winner-ncaaf":   "americanfootball_ncaaf",
	}
	for name, sport := range football {
		m, ok := byName[name]
		if !ok {
			t.Errorf("missing football contender %q", name)
			continue
		}
		if len(m.Sports) != 1 || m.Sports[0] != sport {
			t.Errorf("%s sports = %v, want [%s]", name, m.Sports, sport)
		}
		if len(m.Adjusters) != 0 {
			t.Errorf("%s has adjusters %v; mlb_pitcher is MLB-only", name, m.Adjusters)
		}
		// A 17-game season never reaches the MLB-sized global warmup
		if m.WarmupGames == nil || *m.WarmupGames > 8 {
			t.Errorf("%s needs a short warmup_games override (got %v)", name, m.WarmupGames)
		}
	}
	for _, name := range []string{"winner-nfl", "winner-ncaaf"} {
		if byName[name].Strategy != "winner" {
			t.Errorf("%s strategy = %q, want winner", name, byName[name].Strategy)
		}
	}
	if cfg.OddsAPI.QuotaFloor <= 0 {
		t.Error("pi config: odds_api.quota_floor must be set (free tier needs the guard)")
	}
	for _, name := range []string{"thompson-pitcher", "thompson-raw", "historical-pitcher", "epsilon-pitcher", "elo-pitcher"} {
		m, ok := byName[name]
		if !ok {
			t.Errorf("missing MLB contender %q", name)
			continue
		}
		if len(m.Sports) != 1 || m.Sports[0] != "baseball_mlb" {
			t.Errorf("%s sports = %v, want [baseball_mlb]", name, m.Sports)
		}
	}
}

func TestPiConfigWinnerContenders(t *testing.T) {
	cfg := loadPiConfig(t)
	byName := map[string]ModelConfig{}
	for _, m := range cfg.Contenders() {
		byName[m.Name] = m
	}
	for _, name := range []string{"winner-historical", "winner-elo"} {
		m, ok := byName[name]
		if !ok {
			t.Errorf("missing winner contender %q", name)
			continue
		}
		if m.Strategy != "winner" {
			t.Errorf("%s strategy = %q, want winner", name, m.Strategy)
		}
		if len(m.Sports) != 1 || m.Sports[0] != "baseball_mlb" {
			t.Errorf("%s sports = %v, want [baseball_mlb]", name, m.Sports)
		}
	}
	// Record-based winner model needs the venue correction; elo has its own
	if adj := byName["winner-historical"].Adjusters; len(adj) != 2 || adj[1] != "home_field" {
		t.Errorf("winner-historical adjusters = %v, want [mlb_pitcher home_field]", adj)
	}
	for _, m := range cfg.Contenders() {
		if m.Strategy == "" && m.Name != "winner-historical" && m.Name != "winner-elo" {
			continue
		}
		if m.Strategy != "" && m.Strategy != "winner" && m.Strategy != "sniper" && m.Strategy != "steam" {
			t.Errorf("%s has unexpected strategy %q", m.Name, m.Strategy)
		}
	}
}

func TestPiConfigBasketballLineup(t *testing.T) {
	cfg := loadPiConfig(t)
	byName := map[string]ModelConfig{}
	for _, m := range cfg.Contenders() {
		byName[m.Name] = m
	}
	want := map[string]struct {
		sport, model, strategy string
	}{
		"elo-nba":      {"basketball_nba", "elo", ""},
		"thompson-nba": {"basketball_nba", "thompson", ""},
		"winner-nba":   {"basketball_nba", "elo", "winner"},
		"elo-ncaab":    {"basketball_ncaab", "elo", ""},
		"winner-ncaab": {"basketball_ncaab", "elo", "winner"},
	}
	for name, w := range want {
		m, ok := byName[name]
		if !ok {
			t.Errorf("missing basketball contender %q", name)
			continue
		}
		if len(m.Sports) != 1 || m.Sports[0] != w.sport || m.ModelType != w.model || m.Strategy != w.strategy {
			t.Errorf("%s = %+v, want %s %s %q", name, m, w.sport, w.model, w.strategy)
		}
		if m.WarmupGames == nil || *m.WarmupGames != 10 {
			t.Errorf("%s warmup_games = %v, want 10", name, m.WarmupGames)
		}
		if m.Paused {
			t.Errorf("%s must not start paused", name)
		}
		for _, a := range m.Adjusters {
			if a == "mlb_pitcher" {
				t.Errorf("%s has the MLB-only pitcher adjuster", name)
			}
		}
		if w.strategy == "winner" && (m.MinEdge == nil || *m.MinEdge != 0) {
			t.Errorf("%s min_edge = %v, want 0", name, m.MinEdge)
		}
	}
	// Thin college records chase longshots without the cap
	if m := byName["elo-ncaab"]; m.MaxOdds == nil || *m.MaxOdds != 4.0 {
		t.Errorf("elo-ncaab max_odds = %v, want 4.0", m.MaxOdds)
	}
	// injuries only where ESPN's injury feed has data (NBA, not NCAAB)
	wantAdj := map[string]string{
		"elo-nba": "rest,injuries,home_field", "thompson-nba": "rest,injuries,home_field", "winner-nba": "rest,injuries,home_field",
		"elo-ncaab": "rest,home_field", "winner-ncaab": "rest,home_field",
	}
	for name, adj := range wantAdj {
		if got := strings.Join(byName[name].Adjusters, ","); got != adj {
			t.Errorf("%s adjusters = %s, want %s", name, got, adj)
		}
	}
}

// TestPiConfigCreditBudget pins the free-tier spend: scores come from
// ESPN (free), MLB collection is off for the winter, and every collected
// sport has an explicit schedule whose monthly cost stays under ~450.
func TestPiConfigCreditBudget(t *testing.T) {
	cfg := loadPiConfig(t)
	if !cfg.Scores.UseESPN() {
		t.Fatalf("scores.source = %q, want espn (Odds API scores cost 2 credits/sport/run)", cfg.Scores.Source)
	}
	if cfg.Scores.FallbackOddsAPI {
		t.Error("scores.fallback_odds_api must stay off on the free tier with an hourly stats_cron")
	}
	if !CollectDisabled(cfg.Scheduler.CollectCrons["baseball_mlb"]) {
		t.Errorf("baseball_mlb collect = %q, want off for the winter", cfg.Scheduler.CollectCrons["baseball_mlb"])
	}

	// Collections per 30-day month from each 5-field spec (minute and hour
	// lists, day-of-week list; dom/month must be *)
	const creditsPerCollect = 3
	total := 0.0
	for sport, spec := range cfg.Scheduler.CollectCrons {
		if CollectDisabled(spec) {
			continue
		}
		f := strings.Fields(spec)
		if len(f) != 5 || f[2] != "*" || f[3] != "*" {
			t.Fatalf("%s: spec %q not in the simple form this budget check understands", sport, spec)
		}
		count := func(field string, all int) int {
			if field == "*" {
				return all
			}
			return len(strings.Split(field, ","))
		}
		perDay := count(f[0], 60) * count(f[1], 24)
		days := 30.0 * float64(count(f[4], 7)) / 7
		total += float64(perDay) * days * creditsPerCollect
	}
	if total > 450 {
		t.Errorf("collect budget = %.0f credits/month, want <= 450", total)
	}
	t.Logf("collect budget ≈ %.0f credits/month", total)
}

func TestPiConfigMarketContenders(t *testing.T) {
	cfg := loadPiConfig(t)
	byName := map[string]ModelConfig{}
	for _, m := range cfg.Contenders() {
		byName[m.Name] = m
	}
	want := map[string][2]string{
		"sniper-nfl":   {"sniper", "americanfootball_nfl"},
		"steam-nfl":    {"steam", "americanfootball_nfl"},
		"sniper-ncaaf": {"sniper", "americanfootball_ncaaf"},
		"steam-ncaaf":  {"steam", "americanfootball_ncaaf"},
		"sniper-nba":   {"sniper", "basketball_nba"},
		"steam-nba":    {"steam", "basketball_nba"},
		"sniper-ncaab": {"sniper", "basketball_ncaab"},
		"steam-ncaab":  {"steam", "basketball_ncaab"},
	}
	for name, w := range want {
		m, ok := byName[name]
		if !ok {
			t.Errorf("missing market contender %q", name)
			continue
		}
		if m.Strategy != w[0] {
			t.Errorf("%s strategy = %q, want %s", name, m.Strategy, w[0])
		}
		if len(m.Sports) != 1 || m.Sports[0] != w[1] {
			t.Errorf("%s sports = %v, want [%s]", name, m.Sports, w[1])
		}
		// No team model: a model_type or adjuster here fails the build
		if m.ModelType != "" || len(m.Adjusters) != 0 || m.WarmupGames != nil {
			t.Errorf("%s must not configure a team model: %+v", name, m)
		}
		if m.Strategy == "steam" && (m.MinBooks == nil || *m.MinBooks != 2) {
			t.Errorf("%s min_books = %v, want 2", name, m.MinBooks)
		}
	}
}

func TestPiConfigBooksEnabled(t *testing.T) {
	cfg := loadPiConfig(t)
	if !cfg.Books.Enabled || cfg.Books.Cron == "" || len(cfg.Books.Sources) != 2 {
		t.Errorf("pi config books = %+v, want enabled hourly with both sources", cfg.Books)
	}
}

func TestPiConfigNotifyEnabled(t *testing.T) {
	cfg := loadPiConfig(t)
	if !cfg.Notify.Enabled {
		t.Error("pi config: notify.enabled = false, want true")
	}
	if cfg.Notify.BaseURL != "http://betanalysis.homelab" {
		t.Errorf("pi config: notify.base_url = %q", cfg.Notify.BaseURL)
	}
}

func TestPiConfigRiskAndCalibration(t *testing.T) {
	cfg := loadPiConfig(t)
	if cfg.Trading.MaxCycleExposure != 0.25 {
		t.Errorf("trading.max_cycle_exposure = %v, want 0.25", cfg.Trading.MaxCycleExposure)
	}
	for _, m := range cfg.Analysis.Models {
		switch m.Name {
		case "winner-ncaaf", "elo-ncaaf", "thompson-ncaaf":
			if m.MarketWeight == nil || *m.MarketWeight != 1.0 {
				t.Errorf("%s market_weight = %v, want fitted 1.0", m.Name, m.MarketWeight)
			}
		}
	}
}
