package main

import (
	"encoding/json"
	"fmt"
	"math"
	"os"
	"path/filepath"
	"time"

	"github.com/austinbyron/betanalysis/internal/analysis"
	"github.com/austinbyron/betanalysis/internal/api"
	"github.com/austinbyron/betanalysis/internal/books"
	"github.com/austinbyron/betanalysis/internal/clv"
	"github.com/austinbyron/betanalysis/internal/config"
	"github.com/austinbyron/betanalysis/internal/consensus"
	"github.com/austinbyron/betanalysis/internal/contenders"
	"github.com/austinbyron/betanalysis/internal/espn"
	"github.com/austinbyron/betanalysis/internal/mlb"
	"github.com/austinbyron/betanalysis/internal/priors"
	"github.com/austinbyron/betanalysis/internal/scheduler"
	"github.com/austinbyron/betanalysis/internal/storage"
	"github.com/austinbyron/betanalysis/internal/trading"
	"github.com/austinbyron/betanalysis/pkg/types"
	"github.com/rs/zerolog"
	"github.com/rs/zerolog/log"
	"github.com/urfave/cli/v2"
)

func main() {
	zerolog.TimeFieldFormat = zerolog.TimeFormatUnix
	log.Logger = log.Output(zerolog.ConsoleWriter{Out: os.Stderr})

	app := &cli.App{
		Name:  "betanalysis",
		Usage: "Sports betting data analysis and paper trading",
		Commands: []*cli.Command{
			{
				Name:  "collect",
				Usage: "Collect games and odds from The Odds API",
				Flags: []cli.Flag{
					&cli.StringFlag{
						Name:  "sport",
						Usage: "Sport key (e.g., americanfootball_nfl)",
						Value: "americanfootball_nfl",
					},
					&cli.BoolFlag{
						Name:  "all",
						Usage: "Collect for all configured sports",
					},
				},
				Action: runCollect,
			},
			{
				Name:  "scores",
				Usage: "Fetch recent scores and update team records",
				Flags: []cli.Flag{
					&cli.StringFlag{
						Name:  "sport",
						Usage: "Sport key",
					},
				},
				Action: runScores,
			},
			{
				Name:  "sim",
				Usage: "Run one paper trading cycle",
				Flags: []cli.Flag{
					&cli.StringFlag{
						Name:  "sport",
						Usage: "Sport key",
						Value: "americanfootball_nfl",
					},
					&cli.StringFlag{
						Name:  "model",
						Usage: "Model type (thompson, epsilon_greedy, historical)",
					},
				},
				Action: runSimulation,
			},
			{
				Name:  "backtest",
				Usage: "Backtest a model against stored historical games and odds",
				Flags: []cli.Flag{
					&cli.StringFlag{
						Name:  "sport",
						Usage: "Sport key",
						Value: "americanfootball_nfl",
					},
					&cli.StringFlag{
						Name:  "model",
						Usage: "Model type (thompson, epsilon_greedy, historical)",
					},
					&cli.StringFlag{
						Name: "contender",
						Usage: "Replay a configured analysis.models entry by name with its " +
							"strategy and home_field adjuster (mlb_pitcher is skipped: records-only replay)",
					},
					&cli.IntFlag{
						Name:  "days",
						Usage: "How many days of history to replay",
						Value: 365,
					},
					&cli.Float64Flag{
						Name:  "bankroll",
						Usage: "Starting bankroll",
						Value: 1000,
					},
				},
				Action: runBacktest,
			},
			{
				Name: "fit-market-weight",
				Usage: "Read-only: replay a contender over settled games and score the blended " +
					"probability (log loss, Brier) for market_weight 0.50..1.00",
				Flags: []cli.Flag{
					&cli.StringFlag{
						Name:     "contender",
						Usage:    "Configured analysis.models entry by name",
						Required: true,
					},
					&cli.StringFlag{
						Name:  "sport",
						Usage: "Sport key (default: the contender's only sport)",
					},
					&cli.IntFlag{
						Name:  "days",
						Usage: "How many days of history to replay",
						Value: 365,
					},
					&cli.BoolFlag{
						Name:  "priors",
						Usage: "Layer seeded team priors on the replayed records, as live does",
						Value: true,
					},
				},
				Action: runFitMarketWeight,
			},
			{
				Name:   "settle",
				Usage:  "Settle completed bets",
				Action: runSettle,
			},
			{
				Name:   "poll-books",
				Usage:  "Poll the configured sportsbooks once (books.sources) and attach lines to upcoming games",
				Action: runPollBooks,
			},
			{
				Name: "backfill-consensus",
				Usage: "One-time: replay the Discord consensus ledger into the consensus " +
					"record (odds reconstructed as of each ping), then settle finished picks",
				Action: runBackfillConsensus,
			},
			{
				Name: "clv-backfill",
				Usage: "Fill closing line value for every commenced bet and consensus pick " +
					"not yet evaluated, from the append-only odds history (the daemon does " +
					"the same hourly for new games)",
				Flags: []cli.Flag{
					&cli.BoolFlag{
						Name:  "recompute",
						Usage: "Clear all stored CLV first and recompute everything (after a definition change)",
					},
				},
				Action: runCLVBackfill,
			},
			{
				Name: "seed-priors",
				Usage: "Seed per-team Beta priors — from last season's ESPN standings " +
					"(default; the daemon also does this automatically for cold sports) " +
					"or from a win-totals JSON file (object of team name -> projected wins)",
				Flags: []cli.Flag{
					&cli.StringFlag{
						Name:     "sport",
						Usage:    "Sport key (e.g., americanfootball_nfl)",
						Required: true,
					},
					&cli.StringFlag{
						Name:  "file",
						Usage: "JSON file mapping team name to projected season wins (overrides the standings source)",
					},
					&cli.IntFlag{
						Name:  "season",
						Usage: "Season year to pull standings from (default: last year)",
					},
					&cli.Float64Flag{
						Name:  "season-games",
						Usage: "Games in a season (17 NFL, 162 MLB) — required with --file",
					},
					&cli.Float64Flag{
						Name:  "pseudo-games",
						Usage: "Prior strength in pseudo-games per team",
						Value: priors.DefaultPseudoGames,
					},
				},
				Action: runSeedPriors,
			},
			{
				Name:   "report",
				Usage:  "Show portfolio performance",
				Action: runReport,
			},
			{
				Name:   "serve",
				Usage:  "Run the background scheduler",
				Action: runServe,
			},
		},
	}

	if err := app.Run(os.Args); err != nil {
		log.Fatal().Err(err).Msg("Application failed")
	}
}

// newClient builds an Odds API client that persists the credit counters it
// sees on every response, so the dashboard quota stays fresh no matter which
// process last talked to the API.
func newClient(cfg *config.Config, db *storage.PostgresDB) *api.Client {
	client := api.NewClient(cfg.OddsAPI)
	client.SetQuotaHook(func(remaining, used float64) {
		if err := db.SaveAPIQuota(remaining, used); err != nil {
			log.Error().Err(err).Msg("Failed to save API quota")
		}
	})
	return client
}

func runCollect(c *cli.Context) error {
	cfg, err := config.Load()
	if err != nil {
		return err
	}

	db, err := storage.NewPostgres(cfg.Database)
	if err != nil {
		return err
	}
	defer db.Close()

	client := newClient(cfg, db)

	sports := []string{c.String("sport")}
	if c.Bool("all") {
		// --all follows the daemon: sports with collect_crons "off" are
		// out of season and not worth the credits.
		sports = nil
		for _, sport := range cfg.Sports() {
			if config.CollectDisabled(cfg.Scheduler.CollectCrons[sport]) {
				continue
			}
			sports = append(sports, sport)
		}
	}

	for _, sport := range sports {
		games, odds, err := client.GetOdds(sport)
		if err != nil {
			log.Error().Err(err).Str("sport", sport).Msg("Failed to collect odds")
			continue
		}

		// Games first: game_odds has a foreign key to games
		if err := db.SaveGames(games); err != nil {
			log.Error().Err(err).Str("sport", sport).Msg("Failed to save games")
			continue
		}

		if err := db.SaveOdds(odds); err != nil {
			log.Error().Err(err).Str("sport", sport).Msg("Failed to save odds")
			continue
		}

		log.Info().Str("sport", sport).Int("games", len(games)).Int("odds", len(odds)).Msg("Collected")
	}

	return nil
}

func runScores(c *cli.Context) error {
	cfg, err := config.Load()
	if err != nil {
		return err
	}

	db, err := storage.NewPostgres(cfg.Database)
	if err != nil {
		return err
	}
	defer db.Close()

	client := newClient(cfg, db)
	teamService := analysis.NewTeamStatsService(db, client)
	if cfg.Scores.UseESPN() {
		teamService.UseESPN(espn.NewLinker(), cfg.Scores.FallbackOddsAPI)
	}

	sports := cfg.Sports()
	if s := c.String("sport"); s != "" {
		sports = []string{s}
	}

	for _, sport := range sports {
		if err := teamService.UpdateTeamStats(sport); err != nil {
			log.Error().Err(err).Str("sport", sport).Msg("Failed to update team stats")
		}
	}

	return nil
}

func buildEngine(cfg *config.Config, db *storage.PostgresDB, client *api.Client, modelOverride string) (*trading.Engine, error) {
	analysisCfg := cfg.Analysis
	if modelOverride != "" {
		analysisCfg.ModelType = modelOverride
	}

	teamService := analysis.NewTeamStatsService(db, client)
	stats := analysis.WithPriors(teamService, db)
	estimator, err := analysis.NewEstimator(analysisCfg, stats, db)
	if err != nil {
		return nil, err
	}
	for _, sport := range cfg.Sports() {
		if sport == types.SportMLB {
			estimator = analysis.WithAdjusters(estimator, mlb.NewPitcherAdjuster(mlb.NewClient()))
			break
		}
	}

	selector := analysis.NewSelector(estimator, "", analysisCfg.MarketWeight, cfg.Trading.MinOdds, cfg.Trading.MinExpectedValue)
	return trading.NewEngine(db, selector, cfg.Trading), nil
}

func runSimulation(c *cli.Context) error {
	cfg, err := config.Load()
	if err != nil {
		return err
	}

	db, err := storage.NewPostgres(cfg.Database)
	if err != nil {
		return err
	}
	defer db.Close()

	client := newClient(cfg, db)
	engine, err := buildEngine(cfg, db, client, c.String("model"))
	if err != nil {
		return err
	}

	if err := engine.RunTradingCycle(c.String("sport")); err != nil {
		return err
	}

	return printPortfolio(db, cfg.Trading.PortfolioID)
}

func runBacktest(c *cli.Context) error {
	cfg, err := config.Load()
	if err != nil {
		return err
	}

	db, err := storage.NewPostgres(cfg.Database)
	if err != nil {
		return err
	}
	defer db.Close()

	analysisCfg := cfg.Analysis
	if model := c.String("model"); model != "" {
		analysisCfg.ModelType = model
	}

	// UTC to match commence_time's UTC wall clock in the range query.
	end := time.Now().UTC()
	start := end.AddDate(0, 0, -c.Int("days"))

	var result *analysis.BacktestResult
	if name := c.String("contender"); name != "" {
		build, err := contenderBacktestBuilder(cfg, name, db)
		if err != nil {
			return err
		}
		result, err = analysis.RunSelectorBacktest(db, build, cfg.Trading, c.String("sport"), start, end, c.Float64("bankroll"))
		if err != nil {
			return err
		}
	} else {
		result, err = analysis.RunBacktest(db, analysisCfg, cfg.Trading, c.String("sport"), start, end, c.Float64("bankroll"))
		if err != nil {
			return err
		}
	}

	fmt.Printf("Model:          %s\n", result.ModelType)
	fmt.Printf("Bets:           %d (%d won, %d lost)\n", result.TotalBets, result.Wins, result.Losses)
	fmt.Printf("Win rate:       %.1f%%\n", result.WinRate)
	fmt.Printf("Total staked:   %.2f\n", result.TotalStaked)
	fmt.Printf("Profit:         %.2f\n", result.TotalProfit)
	fmt.Printf("ROI:            %.2f%%\n", result.ROI)
	fmt.Printf("Final bankroll: %.2f\n", result.FinalBankroll)
	fmt.Printf("Max drawdown:   %.1f%%\n", result.MaxDrawdown)
	fmt.Printf("Sharpe:         %.2f\n", result.SharpeRatio)

	return nil
}

// contenderBacktestBuilder replays one configured contender on the
// backtest's records-only stats: same estimator type, warmup, strategy,
// market weight and replayable adjusters (home_field, rest) as live.
// mlb_pitcher and injuries need live lookups and are skipped with a note.
func contenderBacktestBuilder(cfg *config.Config, name string, history analysis.OddsHistory) (analysis.SelectorBuilder, error) {
	model, err := contenders.Find(cfg, name)
	if err != nil {
		return nil, err
	}
	return func(stats analysis.StatsProvider, games analysis.GamesProvider) (*analysis.Selector, error) {
		estimator, skipped, err := contenders.ReplayEstimator(cfg, model, stats, games)
		if err != nil {
			return nil, err
		}
		for _, adj := range skipped {
			fmt.Printf("note: adjuster %q skipped in backtest (needs live lookups)\n", adj)
		}
		selector := analysis.NewSelector(estimator, model.Name, contenders.MarketWeight(cfg, model), cfg.Trading.MinOdds, cfg.Trading.MinExpectedValue)
		if err := contenders.ApplyStrategy(selector, model, contenders.WithOddsHistory(history)); err != nil {
			return nil, err
		}
		return selector, nil
	}, nil
}

// runFitMarketWeight scores a contender's blended probability over replayed
// settled games for a grid of market weights. Strictly read-only: the
// connection runs with default_transaction_read_only=on.
func runFitMarketWeight(c *cli.Context) error {
	cfg, err := config.Load()
	if err != nil {
		return err
	}
	model, err := contenders.Find(cfg, c.String("contender"))
	if err != nil {
		return err
	}
	if analysis.IsMarketStrategy(model.Strategy) {
		return fmt.Errorf("contender %q uses the %s strategy: it has no team model to blend, so there is no market_weight to fit", model.Name, model.Strategy)
	}
	sport := c.String("sport")
	if sport == "" {
		if len(model.Sports) != 1 {
			return fmt.Errorf("contender %q covers %d sports — pass --sport", model.Name, len(model.Sports))
		}
		sport = model.Sports[0]
	}

	db, err := storage.NewPostgresReadOnly(cfg.Database)
	if err != nil {
		return err
	}
	defer db.Close()

	var skipped []string
	build := func(stats analysis.StatsProvider, games analysis.GamesProvider) (analysis.Estimator, error) {
		if c.Bool("priors") {
			stats = analysis.WithPriors(stats, analysis.CachedPriors(db))
		}
		est, sk, err := contenders.ReplayEstimator(cfg, model, stats, games)
		skipped = sk
		return est, err
	}

	end := time.Now().UTC()
	start := end.AddDate(0, 0, -c.Int("days"))
	res, err := analysis.FitMarketWeight(db, build, sport, start, end, analysis.MarketWeightGrid())
	if err != nil {
		return err
	}

	fmt.Printf("Contender:       %s (%s, %s)\n", model.Name, model.ModelType, sport)
	fmt.Printf("Current weight:  %.2f\n", contenders.MarketWeight(cfg, model))
	if len(skipped) > 0 {
		fmt.Printf("Skipped adjusters (live-only): %v\n", skipped)
	}
	fmt.Printf("Games scored:    %d (%d skipped: tie or no pre-kickoff odds)\n", res.Games, res.Skipped)
	fmt.Printf("Mean confidence: %.2f\n\n", res.MeanConfidence)
	fmt.Printf("%-13s %-9s %-8s\n", "market_weight", "log_loss", "brier")
	for _, s := range res.Scores {
		mark := ""
		if s.MarketWeight == res.Best.MarketWeight {
			mark = "  <- best"
		}
		fmt.Printf("%-13.2f %-9.5f %-8.5f%s\n", s.MarketWeight, s.LogLoss, s.Brier, mark)
	}
	fmt.Printf("\nBest market_weight: %.2f (log loss %+.5f vs market-only, SE %.5f)\n",
		res.Best.MarketWeight, res.DeltaVsMarket, res.DeltaSE)
	current := contenders.MarketWeight(cfg, model)
	if d, se := res.Compare(res.Best.MarketWeight, current); current != res.Best.MarketWeight {
		fmt.Printf("Best vs current %.2f: log loss %+.5f (SE %.5f, z %.1f)\n", current, d, se, safeZ(d, se))
	}
	return nil
}

func safeZ(d, se float64) float64 {
	if se == 0 {
		return 0
	}
	return d / se
}

func runPollBooks(c *cli.Context) error {
	cfg, err := config.Load()
	if err != nil {
		return err
	}
	db, err := storage.NewPostgres(cfg.Database)
	if err != nil {
		return err
	}
	defer db.Close()

	sources, err := books.Build(cfg.Books.Sources)
	if err != nil {
		return err
	}
	for _, r := range books.Poll(db, sources, cfg.Sports(), time.Now().UTC()) {
		status := "ok"
		if r.Err != nil {
			status = "ERR " + r.Err.Error()
		}
		fmt.Printf("%-11s %-24s lines=%-3d rows=%-3d unmatched=%-3d %s\n", r.Source, r.Sport, r.Lines, r.Rows, r.Unmatched, status)
	}
	return nil
}

func runSettle(c *cli.Context) error {
	cfg, err := config.Load()
	if err != nil {
		return err
	}

	db, err := storage.NewPostgres(cfg.Database)
	if err != nil {
		return err
	}
	defer db.Close()

	settler := trading.NewSettler(db)
	if err := settler.SettleBets(); err != nil {
		return err
	}

	// Heal bets whose odds-feed event vanished (reschedule id churn,
	// postponements) — the scores path above can never settle those.
	reconciler := trading.NewReconciler(db, espn.NewLinker())
	return reconciler.ReconcileStaleBets()
}

// runCLVBackfill evaluates closing line value for all of history. Safe to
// rerun: only picks never evaluated are touched unless --recompute.
func runCLVBackfill(c *cli.Context) error {
	cfg, err := config.Load()
	if err != nil {
		return err
	}

	db, err := storage.NewPostgres(cfg.Database)
	if err != nil {
		return err
	}
	defer db.Close()

	if c.Bool("recompute") {
		if err := db.ResetCLV(); err != nil {
			return err
		}
	}

	st, err := clv.NewCapturer(db).Run()
	if err != nil {
		return err
	}
	fmt.Printf("CLV evaluated: %d bets (%d with a closing line), %d consensus picks (%d with a closing line)\n",
		st.Bets, st.BetsWithCLV, st.Picks, st.PicksWithCLV)
	return nil
}

// runBackfillConsensus seeds the consensus record from the notification
// ledger (rows predate live recording), then runs a normal settlement
// pass so finished picks grade immediately. Idempotent — the record's
// first-write-wins insert makes re-runs harmless.
func runBackfillConsensus(c *cli.Context) error {
	cfg, err := config.Load()
	if err != nil {
		return err
	}

	db, err := storage.NewPostgres(cfg.Database)
	if err != nil {
		return err
	}
	defer db.Close()

	created, upgraded, skipped, err := consensus.Backfill(db, cfg.Consensus.Stake)
	if err != nil {
		return err
	}
	fmt.Printf("Backfilled %d picks (%d strong upgrades, %d skipped)\n", created, upgraded, skipped)

	settler := trading.NewSettler(db)
	if err := settler.SettleBets(); err != nil {
		return err
	}
	reconciler := trading.NewReconciler(db, espn.NewLinker())
	return reconciler.ReconcileStaleBets()
}

// runSeedPriors seeds per-team Beta pseudo-counts. Default source is last
// season's ESPN standings (regressed 1/3 to the mean — the same seeding the
// daemon runs automatically for cold sports). A win-totals JSON file
// (p = wins/season_games) overrides it for anyone wanting sharper
// market-derived priors; The Odds API itself has no win-total futures
// (checked 2026-07: only championship-winner markets).
func runSeedPriors(c *cli.Context) error {
	cfg, err := config.Load()
	if err != nil {
		return err
	}

	db, err := storage.NewPostgres(cfg.Database)
	if err != nil {
		return err
	}
	defer db.Close()

	sport := c.String("sport")
	pseudoGames := c.Float64("pseudo-games")
	if pseudoGames <= 0 {
		return fmt.Errorf("pseudo-games must be positive")
	}

	if c.String("file") == "" {
		season := c.Int("season")
		if season == 0 {
			season = time.Now().Year() - 1
		}
		seeded, err := priors.SeedFromSeason(db, espn.NewStandingsClient(), sport, season, pseudoGames)
		if err != nil {
			return err
		}
		fmt.Printf("Seeded %d team priors for %s from ESPN %d standings (%g pseudo-games each)\n",
			seeded, sport, season, pseudoGames)
		return nil
	}

	raw, err := os.ReadFile(c.String("file"))
	if err != nil {
		return fmt.Errorf("failed to read priors file: %w", err)
	}
	var winTotals map[string]float64
	if err := json.Unmarshal(raw, &winTotals); err != nil {
		return fmt.Errorf("failed to parse priors file (want {\"Team Name\": projected_wins}): %w", err)
	}
	if len(winTotals) == 0 {
		return fmt.Errorf("priors file has no teams")
	}

	seasonGames := c.Float64("season-games")
	if seasonGames <= 0 {
		return fmt.Errorf("--season-games is required with --file (17 NFL, 162 MLB)")
	}
	source := filepath.Base(c.String("file"))

	seeded := 0
	for team, wins := range winTotals {
		p := math.Max(0.05, math.Min(0.95, wins/seasonGames))
		prior := types.TeamPrior{
			TeamName:    team,
			SportKey:    sport,
			PriorWins:   p * pseudoGames,
			PriorLosses: (1 - p) * pseudoGames,
			Source:      source,
		}
		if err := db.SeedTeamPrior(prior); err != nil {
			return fmt.Errorf("failed to seed %s: %w", team, err)
		}
		seeded++
	}

	fmt.Printf("Seeded %d team priors for %s (%g pseudo-games each) from %s\n",
		seeded, sport, pseudoGames, source)
	fmt.Println("Note: team names must match The Odds API exactly (e.g. \"Kansas City Chiefs\").")
	return nil
}

func runReport(c *cli.Context) error {
	cfg, err := config.Load()
	if err != nil {
		return err
	}

	db, err := storage.NewPostgres(cfg.Database)
	if err != nil {
		return err
	}
	defer db.Close()

	return printPortfolio(db, cfg.Trading.PortfolioID)
}

func printPortfolio(db *storage.PostgresDB, portfolioID string) error {
	portfolio, err := db.GetPortfolio(portfolioID)
	if err != nil {
		return err
	}
	if portfolio == nil {
		return fmt.Errorf("no portfolio found — run a trading cycle first")
	}

	fmt.Printf("Portfolio:     %s\n", portfolio.Name)
	fmt.Printf("Balance:       %.2f (started %.2f)\n", portfolio.Balance, portfolio.InitialBankroll)
	fmt.Printf("Bets placed:   %d (%d won, %d lost, %d active)\n",
		portfolio.BetsPlaced, portfolio.BetsWon, portfolio.BetsLost, portfolio.ActiveBetsCount)
	fmt.Printf("Total wagered: %.2f\n", portfolio.TotalWagered)
	fmt.Printf("Profit/loss:   %.2f\n", portfolio.TotalProfitLoss)
	fmt.Printf("ROI:           %.2f%%\n", portfolio.ROI())
	fmt.Printf("Win rate:      %.1f%%\n", portfolio.WinRate())

	return nil
}

func runServe(c *cli.Context) error {
	cfg, err := config.Load()
	if err != nil {
		return err
	}

	db, err := storage.NewPostgres(cfg.Database)
	if err != nil {
		return err
	}
	defer db.Close()

	client := newClient(cfg, db)

	sched := scheduler.NewScheduler(db, client, cfg)
	sched.Start()
	defer sched.Stop()

	log.Info().Msg("Scheduler started. Press Ctrl+C to stop.")
	select {}
}
