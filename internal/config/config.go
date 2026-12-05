package config

import (
	"fmt"
	"os"
	"strings"

	"github.com/spf13/viper"
)

type Config struct {
	Database  DatabaseConfig  `mapstructure:"database"`
	OddsAPI   OddsAPIConfig   `mapstructure:"odds_api"`
	Trading   TradingConfig   `mapstructure:"trading"`
	Analysis  AnalysisConfig  `mapstructure:"analysis"`
	Scheduler SchedulerConfig `mapstructure:"scheduler"`
	Server    ServerConfig    `mapstructure:"server"`
	Notify    NotifyConfig    `mapstructure:"notify"`
	Consensus ConsensusConfig `mapstructure:"consensus"`
	Books     BooksConfig     `mapstructure:"books"`
	Scores    ScoresConfig    `mapstructure:"scores"`
	SportKeys []string        `mapstructure:"sports"`
}

// Sports returns the configured sport keys
func (c *Config) Sports() []string {
	return c.SportKeys
}

type DatabaseConfig struct {
	Host     string `mapstructure:"host"`
	Port     int    `mapstructure:"port"`
	Name     string `mapstructure:"name"`
	User     string `mapstructure:"user"`
	Password string `mapstructure:"password"`
	SSLMode  string `mapstructure:"ssl_mode"`
}

type OddsAPIConfig struct {
	APIKey       string  `mapstructure:"api_key"`
	RateLimitRPS float64 `mapstructure:"rate_limit_rps"`
	Regions      string  `mapstructure:"regions"`
	DefaultSport string  `mapstructure:"default_sport"`
	BaseURL      string  `mapstructure:"base_url"`
	// QuotaFloor pauses API calls (and fires one Discord alert) once the
	// reported credits remaining drop below it. 0 disables the guard.
	QuotaFloor float64 `mapstructure:"quota_floor"`
}

type TradingConfig struct {
	InitialBankroll  float64 `mapstructure:"initial_bankroll"`
	MinStake         float64 `mapstructure:"min_stake"`
	MaxStakeFraction float64 `mapstructure:"max_stake_fraction"`
	KellyFraction    float64 `mapstructure:"kelly_fraction"`
	MinOdds          float64 `mapstructure:"min_odds"`
	MinExpectedValue float64 `mapstructure:"min_expected_value"`
	PortfolioID      string  `mapstructure:"portfolio_id"`
	// MaxCycleExposure caps the new stake one contender may place in a
	// single trading cycle, as a fraction of its balance at cycle start.
	// Bets are placed highest-EV first so the cap keeps the best. 0 = off.
	MaxCycleExposure float64 `mapstructure:"max_cycle_exposure"`
	// ModelName is set programmatically per contender by the daemon — never
	// from yaml. It names the bootstrap portfolio and log context.
	ModelName string `mapstructure:"-"`
}

type AnalysisConfig struct {
	ModelType          string  `mapstructure:"model_type"`
	MarketWeight       float64 `mapstructure:"market_weight"`
	Epsilon            float64 `mapstructure:"epsilon"`
	ThompsonAlphaPrior float64 `mapstructure:"thompson_alpha_prior"`
	ThompsonBetaPrior  float64 `mapstructure:"thompson_beta_prior"`
	// WarmupGames scales the model's share of the market blend by
	// min(games_played/warmup, 1) so thin records can't inflate underdogs
	// into fake edges. 0 disables.
	WarmupGames int           `mapstructure:"warmup_games"`
	Models      []ModelConfig `mapstructure:"models"`
	// HomeFieldShift is the probability added to the home side by the
	// home_field adjuster. 0 means the default (DefaultHomeFieldShift).
	HomeFieldShift float64 `mapstructure:"home_field_shift"`
	// RestShift is the probability the rest adjuster moves per back-to-back
	// differential. 0 means the default (DefaultRestShift).
	RestShift float64 `mapstructure:"rest_shift"`
	// InjuryShift is the probability the injuries adjuster moves per full
	// team share of missing minutes/points. 0 means DefaultInjuryShift.
	InjuryShift float64 `mapstructure:"injury_shift"`
}

// Winner-strategy defaults, applied when a model leaves the override unset
const (
	DefaultMinWinProb     = 0.55
	DefaultStakeFraction  = 0.02
	DefaultHomeFieldShift = 0.03
	DefaultRestShift      = 0.03
	DefaultInjuryShift    = 0.3
)

// ModelConfig defines one contender in the model race: an estimator plus its
// adjuster stack, portfolio, and optional overrides.
type ModelConfig struct {
	Name         string   `mapstructure:"name"`
	ModelType    string   `mapstructure:"model_type"`
	Adjusters    []string `mapstructure:"adjusters"`
	Portfolio    string   `mapstructure:"portfolio"`
	MarketWeight *float64 `mapstructure:"market_weight"`
	Sports       []string `mapstructure:"sports"`
	// Strategy is the selection rule: "ev" (default) bets edge against the
	// market, "winner" backs the likely winner whenever the blend clears
	// MinWinProb, staked at StakeFraction of the bankroll. "sniper" and
	// "steam" are market strategies with no team model (model_type must be
	// empty or "market"): sniper bets a book priced off the cross-book
	// consensus, steam follows line movement since the opener.
	Strategy      string   `mapstructure:"strategy"`
	MinWinProb    *float64 `mapstructure:"min_win_prob"`
	StakeFraction *float64 `mapstructure:"stake_fraction"`
	// WarmupGames overrides analysis.warmup_games for this contender —
	// a 17-game football season never reaches the MLB-sized default.
	WarmupGames *int `mapstructure:"warmup_games"`
	// MaxOdds skips EV bets priced above it — sparse-record models read
	// big underdogs as edges (NCAAF elo/thompson lost almost all their money
	// above 4.0). Unset means no cap, except the market strategies, which
	// default to 4.0 (de-vig overstates longshots).
	MaxOdds *float64 `mapstructure:"max_odds"`
	// MinEdge (winner strategy) skips favorites whose EV at the offered
	// price is below it — 0 means the blend must at least match the price.
	// Live winner-elo was +9.7% ROI on such bets vs -10.3% on the rest.
	// For the market strategies it is the EV floor against the cross-book
	// consensus (sniper default 0.02, steam default 0).
	MinEdge *float64 `mapstructure:"min_edge"`
	// MinBooks (sniper, steam) is how many books must have a fresh
	// moneyline before a consensus counts. Default 4.
	MinBooks *int `mapstructure:"min_books"`
	// MinMove (steam only) is the fair-probability shift since the opener
	// that counts as a move. Default 0.02.
	MinMove *float64 `mapstructure:"min_move"`
	// FreshHours (sniper, steam) drops books whose newest snapshot is more
	// than this many hours older than the newest of any book. Default 3.
	FreshHours *float64 `mapstructure:"fresh_hours"`
	// Paused keeps a contender on the leaderboard (pending bets still
	// settle) but stops it placing bets and voting in consensus.
	Paused bool `mapstructure:"paused"`
	// MaxCycleExposure overrides trading.max_cycle_exposure for this
	// contender (0 disables the cap for it).
	MaxCycleExposure *float64 `mapstructure:"max_cycle_exposure"`
}

// Contenders returns the configured model race lineup. With no models list
// it synthesizes the single pre-race contender from the legacy analysis.*
// keys, including the MLB pitcher adjuster when MLB is configured — so old
// configs behave exactly as before.
func (c *Config) Contenders() []ModelConfig {
	if len(c.Analysis.Models) > 0 {
		return c.Analysis.Models
	}
	mt := c.Analysis.ModelType
	if mt == "" {
		mt = "thompson"
	}
	var adjusters []string
	for _, sport := range c.Sports() {
		if sport == "baseball_mlb" {
			adjusters = []string{"mlb_pitcher"}
			break
		}
	}
	return []ModelConfig{{
		Name:      mt,
		ModelType: mt,
		Adjusters: adjusters,
		Portfolio: c.Trading.PortfolioID,
	}}
}

type SchedulerConfig struct {
	Enabled  bool   `mapstructure:"enabled"`
	Timezone string `mapstructure:"timezone"`
	// CollectCrons overrides the default per-sport collection schedule
	// (sport key -> 5-field cron spec). Each collection call costs
	// markets x regions credits, so this is the quota throttle. "off"
	// disables Odds API collection for a sport that stays configured
	// (off-season: its contenders stay on the leaderboard and dashboard
	// filters) — omitting the entry instead falls back to the default
	// every-15-minutes window schedule.
	CollectCrons map[string]string `mapstructure:"collect_crons"`
	// StatsCron overrides the scores/team-stats update schedule. With
	// scores.source odds_api each run costs 2 credits per sport; with espn
	// it is free.
	StatsCron string `mapstructure:"stats_cron"`
}

// CollectOff is the collect_crons value that disables a sport's collection
const CollectOff = "off"

// CollectDisabled reports whether a collect_crons spec turns collection off
func CollectDisabled(spec string) bool {
	return strings.EqualFold(strings.TrimSpace(spec), CollectOff)
}

type ServerConfig struct {
	Enabled bool `mapstructure:"enabled"`
	Port    int  `mapstructure:"port"`
}

// NotifyConfig controls Discord consensus notifications. The webhook URL
// itself is deliberately NOT here — the daemon reads it straight from the
// BETANALYSIS_DISCORD_WEBHOOK env var so it can never land in yaml.
type NotifyConfig struct {
	Enabled bool   `mapstructure:"enabled"`
	BaseURL string `mapstructure:"base_url"`
}

// ConsensusConfig controls the consensus record — the persisted track
// record of the "models that agree" shortlist. Stake is the flat notional
// each pick risks; it sizes the record's P&L, never a portfolio.
type ConsensusConfig struct {
	Stake float64 `mapstructure:"stake"`
}

// BooksConfig controls direct sportsbook polling (internal/books): free
// odds snapshots attached to games The Odds API already collected.
type BooksConfig struct {
	Enabled bool     `mapstructure:"enabled"`
	Cron    string   `mapstructure:"cron"`    // 5-field spec, scheduler timezone
	Sources []string `mapstructure:"sources"` // bovada, draftkings
}

// Score sources (scores.source)
const (
	// ScoresOddsAPI reads finals from The Odds API scores endpoint — 2
	// credits per sport per run, and the only source that also stores
	// games never collected with odds.
	ScoresOddsAPI = "odds_api"
	// ScoresESPN reads finals from ESPN's free scoreboard and matches them
	// to stored games by team names and ET date. No credits.
	ScoresESPN = "espn"
)

// ScoresConfig picks where final scores (team records, game status,
// settlement) come from.
type ScoresConfig struct {
	Source string `mapstructure:"source"` // odds_api (default) or espn
	// FallbackOddsAPI lets a sport whose ESPN scoreboard can't be read at
	// all fall back to The Odds API for that run. Off by default: on the
	// free tier a long ESPN outage would otherwise drain credits, and the
	// ESPN path's 7-day lookback heals a missed run for free.
	FallbackOddsAPI bool `mapstructure:"fallback_odds_api"`
}

// Validate rejects unknown score sources
func (s ScoresConfig) Validate() error {
	switch s.Source {
	case "", ScoresOddsAPI, ScoresESPN:
		return nil
	}
	return fmt.Errorf("scores.source %q: want %s or %s", s.Source, ScoresOddsAPI, ScoresESPN)
}

// UseESPN reports whether finals come from ESPN
func (s ScoresConfig) UseESPN() bool { return s.Source == ScoresESPN }

func Load() (*Config, error) {
	v := viper.New()

	// Set defaults
	v.SetDefault("database.host", "localhost")
	v.SetDefault("database.port", 5432)
	v.SetDefault("database.name", "betanalysis")
	v.SetDefault("database.user", "betuser")
	v.SetDefault("database.password", "betpass")
	v.SetDefault("database.ssl_mode", "disable")

	v.SetDefault("odds_api.base_url", "https://api.the-odds-api.com/v4")
	v.SetDefault("odds_api.rate_limit_rps", 0.5)
	v.SetDefault("odds_api.regions", "us")
	v.SetDefault("odds_api.default_sport", "americanfootball_nfl")
	v.SetDefault("odds_api.quota_floor", 25)

	v.SetDefault("trading.initial_bankroll", 1000.0)
	v.SetDefault("trading.min_stake", 1.0)
	v.SetDefault("trading.max_stake_fraction", 0.05)
	v.SetDefault("trading.kelly_fraction", 0.5)
	v.SetDefault("trading.min_odds", 1.5)
	v.SetDefault("trading.min_expected_value", 0.05)
	v.SetDefault("trading.portfolio_id", "default")

	v.SetDefault("analysis.model_type", "thompson")
	v.SetDefault("analysis.market_weight", 0.7)
	v.SetDefault("analysis.epsilon", 0.1)
	v.SetDefault("analysis.warmup_games", 20)
	v.SetDefault("analysis.thompson_alpha_prior", 1.0)
	v.SetDefault("analysis.thompson_beta_prior", 1.0)

	v.SetDefault("scheduler.enabled", true)
	v.SetDefault("scheduler.timezone", "America/New_York")

	v.SetDefault("server.enabled", true)
	v.SetDefault("server.port", 8090)

	v.SetDefault("notify.enabled", false)
	v.SetDefault("notify.base_url", "http://betanalysis.homelab")

	v.SetDefault("consensus.stake", 5.0)
	v.SetDefault("books.enabled", false)
	v.SetDefault("books.cron", "5 * * * *")
	v.SetDefault("books.sources", []string{"bovada", "draftkings"})
	v.SetDefault("scores.source", ScoresOddsAPI)
	v.SetDefault("scores.fallback_odds_api", false)

	v.SetDefault("sports", []string{
		"americanfootball_nfl",
		"americanfootball_ncaaf",
		"basketball_nba",
		"basketball_ncaab",
		"baseball_mlb",
	})

	// Support config.yaml and environment variables
	v.SetConfigName("config")
	v.SetConfigType("yaml")
	v.AddConfigPath(".")
	v.AddConfigPath("$HOME/.betanalysis")
	v.AddConfigPath("/etc/betanalysis")

	// Read config file
	if err := v.ReadInConfig(); err != nil {
		if _, ok := err.(viper.ConfigFileNotFoundError); !ok {
			return nil, fmt.Errorf("failed to read config file: %w", err)
		}
	}

	// Environment variables override config file values, e.g.
	// BETANALYSIS_DATABASE_HOST, BETANALYSIS_TRADING_KELLY_FRACTION
	v.SetEnvPrefix("BETANALYSIS")
	v.SetEnvKeyReplacer(strings.NewReplacer(".", "_"))
	v.AutomaticEnv()

	// ODDS_API_KEY keeps its unprefixed name for convenience
	if apiKey := os.Getenv("ODDS_API_KEY"); apiKey != "" {
		v.Set("odds_api.api_key", apiKey)
	}

	var cfg Config
	if err := v.Unmarshal(&cfg); err != nil {
		return nil, fmt.Errorf("failed to unmarshal config: %w", err)
	}

	// Validate required fields
	if err := cfg.Scores.Validate(); err != nil {
		return nil, err
	}
	if cfg.OddsAPI.APIKey == "" {
		return nil, fmt.Errorf("odds_api.api_key is required. Set via config.yaml or ODDS_API_KEY env var")
	}

	return &cfg, nil
}

// DSN returns PostgreSQL connection string
func (c *DatabaseConfig) DSN() string {
	return fmt.Sprintf("host=%s port=%d dbname=%s user=%s password=%s sslmode=%s",
		c.Host, c.Port, c.Name, c.User, c.Password, c.SSLMode)
}
