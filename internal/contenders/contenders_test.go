package contenders

import (
	"strings"
	"testing"

	"github.com/austinbyron/betanalysis/internal/analysis"
	"github.com/austinbyron/betanalysis/internal/config"
	"github.com/austinbyron/betanalysis/pkg/types"
	"github.com/spf13/viper"
)

type fakeStats struct{}

func (fakeStats) TeamRecord(string, string) (int, int) { return 0, 0 }

func raceConfig(models ...config.ModelConfig) *config.Config {
	return &config.Config{
		Analysis:  config.AnalysisConfig{ModelType: "thompson", MarketWeight: 0.7, Models: models},
		Trading:   config.TradingConfig{PortfolioID: "default", MinOdds: 1.5, MinExpectedValue: 0.05},
		SportKeys: []string{"baseball_mlb"},
	}
}

func TestBuildConstructsLineup(t *testing.T) {
	cfg := raceConfig(
		config.ModelConfig{Name: "thompson-pitcher", ModelType: "thompson", Adjusters: []string{"mlb_pitcher"}, Portfolio: "default"},
		config.ModelConfig{Name: "thompson-raw", ModelType: "thompson"},
	)

	cs, err := Build(cfg, fakeStats{}, nil)
	if err != nil {
		t.Fatalf("Build: %v", err)
	}
	if len(cs) != 2 {
		t.Fatalf("contenders = %d, want 2", len(cs))
	}
	if cs[0].Portfolio != "default" {
		t.Errorf("explicit portfolio = %q, want default", cs[0].Portfolio)
	}
	if cs[1].Portfolio != "thompson-raw" {
		t.Errorf("defaulted portfolio = %q, want contender name", cs[1].Portfolio)
	}
	if !cs[0].CoversSport("baseball_mlb") {
		t.Error("no sports filter must cover all configured sports")
	}
}

func TestBuildLegacySingleModel(t *testing.T) {
	cfg := raceConfig() // no models list -> synthesized thompson w/ pitcher
	cs, err := Build(cfg, fakeStats{}, nil)
	if err != nil {
		t.Fatalf("Build: %v", err)
	}
	if len(cs) != 1 || cs[0].Name != "thompson" || cs[0].Portfolio != "default" {
		t.Fatalf("legacy contender = %+v", cs)
	}
}

func TestBuildRejectsBadConfig(t *testing.T) {
	cases := []struct {
		name   string
		models []config.ModelConfig
		want   string
	}{
		{"empty name", []config.ModelConfig{{Name: "", ModelType: "thompson"}}, "name"},
		{"duplicate", []config.ModelConfig{{Name: "a", ModelType: "thompson"}, {Name: "a", ModelType: "historical"}}, "duplicate"},
		{"unknown model", []config.ModelConfig{{Name: "a", ModelType: "oracle"}}, "unknown model type"},
		{"unknown adjuster", []config.ModelConfig{{Name: "a", ModelType: "thompson", Adjusters: []string{"vibes"}}}, "unknown adjuster"},
	}
	for _, tc := range cases {
		if _, err := Build(raceConfig(tc.models...), fakeStats{}, nil); err == nil || !strings.Contains(err.Error(), tc.want) {
			t.Errorf("%s: err = %v, want containing %q", tc.name, err, tc.want)
		}
	}
}

func TestCoversSportFilter(t *testing.T) {
	c := Contender{Sports: []string{"americanfootball_nfl"}}
	if c.CoversSport("baseball_mlb") || !c.CoversSport("americanfootball_nfl") {
		t.Error("sports filter not honored")
	}
}

func TestBuildWiresWinnerStrategy(t *testing.T) {
	cfg := raceConfig(
		config.ModelConfig{Name: "winner-historical", ModelType: "historical", Strategy: "winner", Adjusters: []string{"home_field"}},
		config.ModelConfig{Name: "ev-historical", ModelType: "historical"},
	)
	cs, err := Build(cfg, fakeStats{}, nil)
	if err != nil {
		t.Fatalf("Build: %v", err)
	}
	if got := cs[0].Selector.Strategy(); got != analysis.StrategyWinner {
		t.Errorf("strategy = %q, want winner", got)
	}
	if got := cs[1].Selector.Strategy(); got != analysis.StrategyEV {
		t.Errorf("default strategy = %q, want ev", got)
	}
	// home_field with the default shift moves a 50/50 record toward home
	v := cs[0].Selector.View(types.Game{HomeTeam: "H", AwayTeam: "A"})
	if !v.HasAdjusters || v.AdjHome <= v.RawHome {
		t.Errorf("home_field adjuster not applied: %+v", v)
	}
}

func TestBuildRejectsUnknownStrategy(t *testing.T) {
	cfg := raceConfig(config.ModelConfig{Name: "a", ModelType: "historical", Strategy: "yolo"})
	if _, err := Build(cfg, fakeStats{}, nil); err == nil || !strings.Contains(err.Error(), "unknown strategy") {
		t.Fatalf("err = %v, want unknown strategy", err)
	}
}

func TestBuildRejectsBadWinnerOverrides(t *testing.T) {
	bad := 1.5
	cfg := raceConfig(config.ModelConfig{Name: "a", ModelType: "historical", Strategy: "winner", MinWinProb: &bad})
	if _, err := Build(cfg, fakeStats{}, nil); err == nil || !strings.Contains(err.Error(), "min_win_prob") {
		t.Fatalf("err = %v, want min_win_prob complaint", err)
	}
}

func TestBuildAppliesPerModelWarmup(t *testing.T) {
	six := 6
	cfg := raceConfig(
		config.ModelConfig{Name: "short", ModelType: "historical", WarmupGames: &six},
		config.ModelConfig{Name: "global", ModelType: "historical"},
	)
	cfg.Analysis.WarmupGames = 20
	cs, err := Build(cfg, recordStats{6, 6}, nil)
	if err != nil {
		t.Fatalf("Build: %v", err)
	}
	g := types.Game{HomeTeam: "H", AwayTeam: "A", SportKey: "baseball_mlb"}
	if c := cs[0].Selector.Confidence(g); c != 1 {
		t.Errorf("warmup 6 with 12-game records: confidence = %v, want 1", c)
	}
	if c := cs[1].Selector.Confidence(g); c != 0.6 {
		t.Errorf("global warmup 20: confidence = %v, want 0.6", c)
	}
}

// recordStats gives every team the same fixed record
type recordStats struct{ w, l int }

func (r recordStats) TeamRecord(string, string) (int, int) { return r.w, r.l }

func TestBuildAppliesMaxOdds(t *testing.T) {
	four := 4.0
	cfg := raceConfig(
		config.ModelConfig{Name: "capped", ModelType: "historical", MaxOdds: &four},
		config.ModelConfig{Name: "open", ModelType: "historical"},
	)
	cs, err := Build(cfg, fakeStats{}, nil)
	if err != nil {
		t.Fatalf("Build: %v", err)
	}
	if got := cs[0].Selector.MaxOdds(); got != 4.0 {
		t.Errorf("max odds = %v, want 4", got)
	}
	if got := cs[1].Selector.MaxOdds(); got != 0 {
		t.Errorf("unset max odds = %v, want 0 (no cap)", got)
	}
}

func TestBuildRejectsBadMaxOdds(t *testing.T) {
	bad := 1.0
	cfg := raceConfig(config.ModelConfig{Name: "a", ModelType: "historical", MaxOdds: &bad})
	if _, err := Build(cfg, fakeStats{}, nil); err == nil || !strings.Contains(err.Error(), "max_odds") {
		t.Fatalf("err = %v, want max_odds complaint", err)
	}
}

func TestBuildCarriesPausedAndMinEdge(t *testing.T) {
	zero := 0.0
	cfg := raceConfig(
		config.ModelConfig{Name: "benched", ModelType: "historical", Paused: true},
		config.ModelConfig{Name: "edgy", ModelType: "historical", Strategy: "winner", MinEdge: &zero},
	)
	cs, err := Build(cfg, fakeStats{}, nil)
	if err != nil {
		t.Fatalf("Build: %v", err)
	}
	if !cs[0].Paused || cs[1].Paused {
		t.Errorf("paused = %v/%v, want true/false", cs[0].Paused, cs[1].Paused)
	}
}

func TestBuildRejectsMinEdgeOnEVStrategy(t *testing.T) {
	zero := 0.0
	cfg := raceConfig(config.ModelConfig{Name: "a", ModelType: "historical", MinEdge: &zero})
	if _, err := Build(cfg, fakeStats{}, nil); err == nil || !strings.Contains(err.Error(), "min_edge") {
		t.Fatalf("err = %v, want min_edge complaint", err)
	}
}

// The deployed lineup must build: knob validation lives here, not in the
// config package, so a bad contender in config.pi.yaml would otherwise
// only surface when the daemon restarts on the Pi.
func TestPiConfigLineupBuilds(t *testing.T) {
	v := viper.New()
	v.SetConfigFile("../../deploy/config.pi.yaml")
	if err := v.ReadInConfig(); err != nil {
		t.Fatalf("read pi config: %v", err)
	}
	var cfg config.Config
	if err := v.Unmarshal(&cfg); err != nil {
		t.Fatalf("unmarshal pi config: %v", err)
	}
	cs, err := Build(&cfg, fakeStats{}, fakeGames{}, WithOddsHistory(fakeHistory{}))
	if err != nil {
		t.Fatalf("Build: %v", err)
	}
	market := 0
	for _, c := range cs {
		if c.Selector.MarketBased() {
			market++
		}
	}
	if market != 8 {
		t.Errorf("market contenders = %d, want 8", market)
	}
}

type fakeHistory struct{}

func (fakeHistory) GetOddsHistory(string) ([]types.GameOdds, error) { return nil, nil }

func TestBuildMarketStrategies(t *testing.T) {
	cfg := raceConfig(
		config.ModelConfig{Name: "sniper-nfl", Strategy: "sniper"},
		config.ModelConfig{Name: "steam-nfl", Strategy: "steam", ModelType: "market"},
	)
	cs, err := Build(cfg, fakeStats{}, nil, WithOddsHistory(fakeHistory{}))
	if err != nil {
		t.Fatalf("Build: %v", err)
	}
	g := types.Game{HomeTeam: "H", AwayTeam: "A", SportKey: "baseball_mlb"}
	for _, c := range cs {
		if !c.Selector.MarketBased() {
			t.Errorf("%s should be market-based", c.Name)
		}
		// No team model, so nothing to warm up — even with 0-0 records
		if conf := c.Selector.Confidence(g); conf != 1 {
			t.Errorf("%s confidence = %v, want 1", c.Name, conf)
		}
		// De-vig overstates longshots: market strategies cap prices by default
		if got := c.Selector.MaxOdds(); got != analysis.DefaultMarketMaxOdds {
			t.Errorf("%s max odds = %v, want default %v", c.Name, got, analysis.DefaultMarketMaxOdds)
		}
	}
	if cs[0].Selector.Strategy() != analysis.StrategySniper || cs[1].Selector.Strategy() != analysis.StrategySteam {
		t.Errorf("strategies = %s/%s", cs[0].Selector.Strategy(), cs[1].Selector.Strategy())
	}
}

func TestBuildMarketStrategyHonorsExplicitMaxOdds(t *testing.T) {
	six := 6.0
	cfg := raceConfig(config.ModelConfig{Name: "sniper", Strategy: "sniper", MaxOdds: &six})
	cs, err := Build(cfg, fakeStats{}, nil)
	if err != nil {
		t.Fatalf("Build: %v", err)
	}
	if got := cs[0].Selector.MaxOdds(); got != 6 {
		t.Errorf("max odds = %v, want the explicit 6", got)
	}
}

func TestBuildSteamNeedsOddsHistory(t *testing.T) {
	cfg := raceConfig(config.ModelConfig{Name: "steam", Strategy: "steam"})
	if _, err := Build(cfg, fakeStats{}, nil); err == nil || !strings.Contains(err.Error(), "odds history") {
		t.Fatalf("err = %v, want odds history complaint", err)
	}
}

func TestBuildRejectsMisplacedMarketKnobs(t *testing.T) {
	i := func(v int) *int { return &v }
	f := func(v float64) *float64 { return &v }
	cases := []struct {
		name string
		m    config.ModelConfig
		want string
	}{
		{"min_books on ev", config.ModelConfig{ModelType: "historical", MinBooks: i(4)}, "min_books"},
		{"min_move on winner", config.ModelConfig{ModelType: "historical", Strategy: "winner", MinMove: f(0.02)}, "min_move"},
		{"fresh_hours on ev", config.ModelConfig{ModelType: "historical", FreshHours: f(3)}, "fresh_hours"},
		{"min_move on sniper", config.ModelConfig{Strategy: "sniper", MinMove: f(0.02)}, "min_move"},
		{"stake_fraction on sniper", config.ModelConfig{Strategy: "sniper", StakeFraction: f(0.02)}, "stake_fraction"},
		{"min_win_prob on steam", config.ModelConfig{Strategy: "steam", MinWinProb: f(0.6)}, "min_win_prob"},
		{"team model on sniper", config.ModelConfig{Strategy: "sniper", ModelType: "elo"}, "no team model"},
		{"adjusters on steam", config.ModelConfig{Strategy: "steam", Adjusters: []string{"home_field"}}, "no team model"},
		{"market_weight on sniper", config.ModelConfig{Strategy: "sniper", MarketWeight: f(0.9)}, "no team model"},
		{"warmup on steam", config.ModelConfig{Strategy: "steam", WarmupGames: i(6)}, "no team model"},
		{"market model on ev", config.ModelConfig{ModelType: "market"}, "model_type market"},
		{"one-book consensus", config.ModelConfig{Strategy: "sniper", MinBooks: i(1)}, "min_books"},
		{"zero sniper edge", config.ModelConfig{Strategy: "sniper", MinEdge: f(0)}, "min_edge"},
		{"implausible edge floor", config.ModelConfig{Strategy: "sniper", MinEdge: f(0.2)}, "min_edge"},
		{"zero move", config.ModelConfig{Strategy: "steam", MinMove: f(0)}, "min_move"},
		{"zero fresh window", config.ModelConfig{Strategy: "steam", FreshHours: f(0)}, "fresh_hours"},
		{"unknown strategy", config.ModelConfig{ModelType: "historical", Strategy: "arb"}, "unknown strategy"},
	}
	for _, tc := range cases {
		tc.m.Name = "m"
		_, err := Build(raceConfig(tc.m), fakeStats{}, nil, WithOddsHistory(fakeHistory{}))
		if err == nil || !strings.Contains(err.Error(), tc.want) {
			t.Errorf("%s: err = %v, want %q complaint", tc.name, err, tc.want)
		}
	}
}

type fakeGames struct{}

func (fakeGames) FinishedGames(string) ([]types.Game, error) { return nil, nil }

type noGames struct{}

func (noGames) FinishedGames(string) ([]types.Game, error) { return nil, nil }

func TestBuildWiresBasketballAdjusters(t *testing.T) {
	cfg := raceConfig(config.ModelConfig{Name: "elo-nba", ModelType: "elo", Adjusters: []string{"rest", "injuries", "home_field"}})
	cs, err := Build(cfg, fakeStats{}, noGames{})
	if err != nil {
		t.Fatalf("Build: %v", err)
	}
	if !cs[0].Selector.View(types.Game{SportKey: "basketball_nba"}).HasAdjusters {
		t.Error("adjusters not applied")
	}

	// rest needs a games source
	cfg = raceConfig(config.ModelConfig{Name: "t", ModelType: "thompson", Adjusters: []string{"rest"}})
	if _, err := Build(cfg, fakeStats{}, nil); err == nil || !strings.Contains(err.Error(), "rest") {
		t.Fatalf("err = %v, want rest/games complaint", err)
	}
}

func TestBuildResolvesCycleExposure(t *testing.T) {
	tight, off := 0.1, 0.0
	cfg := raceConfig(
		config.ModelConfig{Name: "default", ModelType: "historical"},
		config.ModelConfig{Name: "tight", ModelType: "historical", MaxCycleExposure: &tight},
		config.ModelConfig{Name: "uncapped", ModelType: "historical", MaxCycleExposure: &off},
	)
	cfg.Trading.MaxCycleExposure = 0.25
	cs, err := Build(cfg, fakeStats{}, nil)
	if err != nil {
		t.Fatalf("Build: %v", err)
	}
	got := []float64{cs[0].MaxCycleExposure, cs[1].MaxCycleExposure, cs[2].MaxCycleExposure}
	if got[0] != 0.25 || got[1] != 0.1 || got[2] != 0 {
		t.Errorf("exposure = %v, want [0.25 0.1 0]", got)
	}
}

func TestReplayEstimatorSkipsLiveOnlyAdjusters(t *testing.T) {
	warm := 6
	cfg := raceConfig()
	m := config.ModelConfig{Name: "x", ModelType: "elo", WarmupGames: &warm,
		Adjusters: []string{"mlb_pitcher", "home_field", "rest", "injuries"}}
	est, skipped, err := ReplayEstimator(cfg, m, fakeStats{}, noGames{})
	if err != nil {
		t.Fatalf("ReplayEstimator: %v", err)
	}
	if strings.Join(skipped, ",") != "mlb_pitcher,injuries" {
		t.Errorf("skipped = %v, want [mlb_pitcher injuries]", skipped)
	}
	if est == nil {
		t.Fatal("nil estimator")
	}
	if _, err := Find(cfg, "nope"); err == nil {
		t.Error("Find of unknown contender should fail")
	}
}

func TestReplayEstimatorForMarketStrategy(t *testing.T) {
	// A market contender replays on the no-op estimator, never a team model
	est, skipped, err := ReplayEstimator(raceConfig(), config.ModelConfig{Name: "s", Strategy: "sniper"}, fakeStats{}, nil)
	if err != nil || len(skipped) != 0 {
		t.Fatalf("ReplayEstimator: %v (skipped %v)", err, skipped)
	}
	if est.Name() != "market" || est.Confidence(types.Game{}) != 1 {
		t.Errorf("estimator = %s, want the market no-op at full confidence", est.Name())
	}
	if _, _, err := ReplayEstimator(raceConfig(), config.ModelConfig{Name: "s", Strategy: "steam", ModelType: "elo"}, fakeStats{}, nil); err == nil {
		t.Error("a team model on a market strategy should fail the replay too")
	}
}
