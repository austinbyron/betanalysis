package web

import (
	"embed"
	"fmt"
	"html/template"
	"net/http"
	"sort"
	"strings"
	"time"

	"github.com/austinbyron/betanalysis/internal/analysis"
	"github.com/austinbyron/betanalysis/internal/config"
	"github.com/austinbyron/betanalysis/internal/consensus"
	"github.com/austinbyron/betanalysis/internal/contenders"
	"github.com/austinbyron/betanalysis/pkg/types"
	"github.com/rs/zerolog/log"
)

//go:embed templates/*.html
var templateFS embed.FS

// Store is the storage surface the dashboard needs
type Store interface {
	GetPortfolio(id string) (*types.Portfolio, error)
	GetPendingBets() ([]types.Bet, error)
	GetSettledBets() ([]types.Bet, error)
	GetUpcomingGames(sportKey string) ([]types.Game, error)
	GetOddsForGame(gameID string) ([]types.GameOdds, error)
	GetGameByID(id string) (*types.Game, error)
	BetExists(portfolioID, gameID string) (bool, error)
	GetPendingPreviewBets() ([]types.PreviewBet, error)
	GetSettledPreviewBets() ([]types.PreviewBet, error)
	GetAPIQuota() (*types.APIQuota, error)
	FinishedGames(sportKey string) ([]types.Game, error)
	GetAllTeamStats(sportKey string) ([]types.TeamStats, error)
	GetPendingConsensusPicks() ([]types.ConsensusPick, error)
	GetSettledConsensusPicks() ([]types.ConsensusPick, error)
}

// GameLinker resolves a game to an external detail page (ESPN gamecast).
// Implementations are best-effort; "" means no link.
type GameLinker interface {
	GameURL(game types.Game) string
}

// Server renders the paper trading dashboard
type Server struct {
	store   Store
	lineup  []contenders.Contender
	linker  GameLinker // may be nil
	cfg     *config.Config
	tmpl    *template.Template
	httpSrv *http.Server
	// stats is the priors-layered record source the contenders read; the
	// analysis pages use it so charts show exactly what the models see.
	stats analysis.StatsProvider
}

// NewServer creates the dashboard server for a model-race lineup. linker
// may be nil to render without game links.
func NewServer(store Store, lineup []contenders.Contender, cfg *config.Config, linker GameLinker, stats analysis.StatsProvider) (*Server, error) {
	funcs := template.FuncMap{
		"inc":    func(i int) int { return i + 1 },
		"money":  func(v float64) string { return fmt.Sprintf("$%.2f", v) },
		"signed": func(v float64) string { return fmt.Sprintf("%+.2f", v) },
		"pct":    func(v float64) string { return fmt.Sprintf("%.1f%%", v) },
		"odds":   func(v float64) string { return fmt.Sprintf("%.2f", v) },
		"prob":   func(v float64) string { return fmt.Sprintf("%.0f%%", v*100) },
		"clv":    func(v float64) string { return fmt.Sprintf("%+.1f%%", v*100) },
		"sport":  sportLabel,
		"title": func(s string) string {
			words := strings.Fields(strings.ReplaceAll(s, "_", " "))
			for i, w := range words {
				words[i] = strings.ToUpper(w[:1]) + w[1:]
			}
			return strings.Join(words, " ")
		},
		"spanW": func(x1, x2 float64) float64 {
			if w := x2 - x1; w > 1 {
				return w
			}
			return 1 // a zero-width span still draws a sliver
		},
	}

	tmpl, err := template.New("dashboard.html").Funcs(funcs).ParseFS(templateFS, "templates/*.html")
	if err != nil {
		return nil, fmt.Errorf("failed to parse templates: %w", err)
	}

	s := &Server{
		store:  store,
		lineup: lineup,
		linker: linker,
		cfg:    cfg,
		tmpl:   tmpl,
		stats:  stats,
	}

	mux := http.NewServeMux()
	mux.HandleFunc("/", s.handleDashboard)
	mux.HandleFunc("GET /analysis", s.handleAnalysis)
	mux.HandleFunc("GET /analysis/game/{id}", s.handleMatchup)
	mux.HandleFunc("/healthz", func(w http.ResponseWriter, _ *http.Request) {
		w.WriteHeader(http.StatusOK)
		w.Write([]byte("ok"))
	})

	s.httpSrv = &http.Server{
		Addr:         fmt.Sprintf(":%d", cfg.Server.Port),
		Handler:      mux,
		ReadTimeout:  10 * time.Second,
		WriteTimeout: 30 * time.Second,
	}

	return s, nil
}

// Start blocks serving HTTP until the server is closed
func (s *Server) Start() error {
	log.Info().Str("addr", s.httpSrv.Addr).Msg("Dashboard server started")
	err := s.httpSrv.ListenAndServe()
	if err == http.ErrServerClosed {
		return nil
	}
	return err
}

// Close shuts the server down
func (s *Server) Close() error {
	return s.httpSrv.Close()
}

// Handler exposes the mux for tests
func (s *Server) Handler() http.Handler {
	return s.httpSrv.Handler
}

type recommendation struct {
	Model      string
	Game       types.Game
	GameURL    string
	Bet        types.Bet
	Stake      float64
	AlreadyBet bool
	OddsAge    string
}

// previewRow is one persisted warmup-suppressed pick, joined to its game
type previewRow struct {
	P       types.PreviewBet
	Game    *types.Game
	GameURL string
	Matchup string
}

// Pick names the selected team when the game is known
func (r previewRow) Pick() string {
	if r.Game == nil {
		return strings.ToUpper(r.P.Selection[:1]) + r.P.Selection[1:]
	}
	if r.P.Selection == types.OutcomeHome {
		return r.Game.HomeTeam
	}
	return r.Game.AwayTeam
}

// shadowRow is one model's settled-preview track record — how the model
// would have done had the warmup gate not held it back
type shadowRow struct {
	Model          string
	Sports         string // see leaderRow.Sports
	Won            int
	Lost           int
	Pending        int
	Profit         float64 // would-be P/L across settled previews
	ProfitPositive bool
}

// consensusPickRow is one settled consensus-record pick, joined to its game
type consensusPickRow struct {
	P       types.ConsensusPick
	Game    *types.Game
	GameURL string
	Matchup string
	Won     bool
	Void    bool
}

// Pick names the selected team when the game is known
func (r consensusPickRow) Pick() string {
	if r.Game == nil {
		return strings.ToUpper(r.P.Selection[:1]) + r.P.Selection[1:]
	}
	if r.P.Selection == types.OutcomeHome {
		return r.Game.HomeTeam
	}
	return r.Game.AwayTeam
}

// Pnl returns the settled P/L, 0 while pending. html/template neither
// dereferences pointer args to funcs nor prints *float64 usefully, so
// the template goes through this.
func (r consensusPickRow) Pnl() float64 {
	if r.P.Pnl == nil {
		return 0
	}
	return *r.P.Pnl
}

// Strong reports whether the pick was strong at capture or upgraded later.
// html/template only sees the value type ConsensusPick on the P field, so
// the pointer-receiver IsStrong method isn't in its method set — this
// wrapper is what the template must call instead.
func (r consensusPickRow) Strong() bool {
	return r.P.IsStrong()
}

// Settled renders the settle date, or "" while pending.
func (r consensusPickRow) Settled() string {
	if r.P.SettledAt == nil {
		return ""
	}
	return r.P.SettledAt.Local().Format("Jan 2")
}

// Agreement renders the vote count, or the backfilled bucket label for
// ledger rows that never stored votes.
func (r consensusPickRow) Agreement() string {
	if r.P.Votes == nil || r.P.Total == nil {
		return "notified"
	}
	return fmt.Sprintf("%d/%d", *r.P.Votes, *r.P.Total)
}

// recordLine is one split of the consensus record (all picks, strong
// only, per vote count, backfilled)
type recordLine struct {
	Label          string
	Won, Lost      int
	Pending        int
	Profit         float64
	ProfitPositive bool
	ROI            float64 // percent of settled stake
	HasSettled     bool
	CLV            clvSummary
}

// clvSummary aggregates closing line value over the picks that have one
type clvSummary struct {
	N     int     // picks with a CLV
	Avg   float64 // mean CLV as a fraction (0.02 = +2%)
	Beat  float64 // percent of those picks with CLV > 0 (beat the closing fair line)
	sum   float64
	beats int
}

func (c *clvSummary) add(v *float64) {
	if v == nil {
		return
	}
	c.N++
	c.sum += *v
	if *v > 0 {
		c.beats++
	}
	c.Avg = c.sum / float64(c.N)
	c.Beat = float64(c.beats) / float64(c.N) * 100
}

// Has reports whether any pick carried a CLV
func (c clvSummary) Has() bool { return c.N > 0 }

// Positive reports whether the average CLV is non-negative
func (c clvSummary) Positive() bool { return c.Avg >= 0 }

// consensusRecord is the dashboard's shortlist track record
type consensusRecord struct {
	Stake  float64
	Lines  []recordLine
	Recent []consensusPickRow // newest settled first
}

// gameURL resolves a game's external link, tolerating a nil linker
func (s *Server) gameURL(game types.Game) string {
	if s.linker == nil {
		return ""
	}
	return s.linker.GameURL(game)
}

type betRow struct {
	Bet     types.Bet
	Game    *types.Game
	GameURL string
	Matchup string
	Won     bool
	Void    bool
}

// HasCLV reports whether the bet's closing line value is known. The
// template can't dereference *float64 fields, so it goes through these.
func (r betRow) HasCLV() bool { return r.Bet.CLV != nil }

// CLV returns the bet's closing line value, 0 when unknown
func (r betRow) CLV() float64 {
	if r.Bet.CLV == nil {
		return 0
	}
	return *r.Bet.CLV
}

type equityPoint struct {
	X, Y  float64
	Label string
}

type gridLine struct {
	Y     float64
	Label string
}

// equitySeries is one contender's cash-balance line. Slot is the 1-based
// eloSeeder mirrors the live Elo estimator's prior seeding on display
// pages when the store also serves priors; nil (unseeded) otherwise.
func (s *Server) eloSeeder(sport string) analysis.EloSeeder {
	if p, ok := s.store.(analysis.PriorsProvider); ok {
		return analysis.EloSeederFromPriors(p, sport)
	}
	return nil
}

// palette slot, fixed by lineup order — color follows the entity even when
// other contenders have no series yet.
type equitySeries struct {
	Name   string
	Slot   int
	Path   string
	Points []equityPoint
	EndX   float64
	EndY   float64
}

type equityChart struct {
	Series    []equitySeries
	Grid      []gridLine
	BaselineY float64
	Width     float64
	Height    float64
}

// leaderRow is one contender's standing on the leaderboard
type leaderRow struct {
	Name           string
	Portfolio      *types.Portfolio
	ProfitPositive bool
	Sports         string // space-joined sport keys the contender covers; "" = all
	Paused         bool
	CLV            clvSummary // over all non-void bets with a closing line
}

// sportLabel is the short name for a sport key on chips and tags
func sportLabel(key string) string {
	switch key {
	case "baseball_mlb":
		return "MLB"
	case "americanfootball_nfl":
		return "NFL"
	case "americanfootball_ncaaf":
		return "NCAAF"
	case "basketball_nba":
		return "NBA"
	case "basketball_ncaab":
		return "NCAAB"
	case "icehockey_nhl":
		return "NHL"
	}
	return strings.ToUpper(key)
}

// contenderSports is the data-sport value for a contender's own rows
func contenderSports(c contenders.Contender) string {
	return strings.Join(c.Sports, " ")
}

type dashboardData struct {
	Models          []string // lineup names in slot order, for the filter chips
	Leaderboard     []leaderRow
	Consensus       []consensus.Pick
	ConsensusRecord *consensusRecord
	Recommendations []recommendation
	Previews        []previewRow // warmup-suppressed picks, never placed
	Shadow          []shadowRow  // settled-preview records per model
	ActiveBets      []betRow
	SettledBets     []betRow
	Equity          *equityChart
	Quota           *types.APIQuota
	QuotaAge        string
	QuotaLow        bool
	ModelName       string
	Sports          []string
	GeneratedAt     time.Time
}

func (s *Server) handleDashboard(w http.ResponseWriter, r *http.Request) {
	if r.URL.Path != "/" {
		http.NotFound(w, r)
		return
	}

	data := s.buildDashboard()
	w.Header().Set("Content-Type", "text/html; charset=utf-8")
	if err := s.tmpl.ExecuteTemplate(w, "dashboard.html", data); err != nil {
		log.Error().Err(err).Msg("Failed to render dashboard")
	}
}

func (s *Server) buildDashboard() dashboardData {
	names := make([]string, len(s.lineup))
	for i, c := range s.lineup {
		names[i] = c.Name
	}
	data := dashboardData{
		Models:      names,
		ModelName:   strings.Join(names, ", "),
		Sports:      s.cfg.Sports(),
		GeneratedAt: time.Now(),
	}

	for _, c := range s.lineup {
		portfolio, err := s.store.GetPortfolio(c.Portfolio)
		if err != nil {
			log.Error().Err(err).Str("model", c.Name).Msg("dashboard: portfolio lookup failed")
			continue
		}
		if portfolio == nil {
			continue // created on the contender's first trading cycle
		}
		data.Leaderboard = append(data.Leaderboard, leaderRow{
			Name:           c.Name,
			Portfolio:      portfolio,
			ProfitPositive: portfolio.TotalProfitLoss >= 0,
			Sports:         contenderSports(c),
			Paused:         c.Paused,
		})
	}
	sort.Slice(data.Leaderboard, func(i, j int) bool {
		return data.Leaderboard[i].Portfolio.TotalProfitLoss > data.Leaderboard[j].Portfolio.TotalProfitLoss
	})

	s.attachCLV(data.Leaderboard)

	portfolios := make(map[string]*types.Portfolio, len(data.Leaderboard))
	for _, row := range data.Leaderboard {
		portfolios[row.Name] = row.Portfolio
	}

	var picks map[string]consensus.GamePicks
	data.Recommendations, picks = s.buildRecommendations(portfolios)
	// Consensus needs a real panel — with fewer than 3 contenders the
	// section stays hidden.
	if len(s.lineup) >= 3 {
		data.Consensus = consensus.Build(picks, len(s.lineup), s.cfg.Trading.MinExpectedValue)
		for i := range data.Consensus {
			data.Consensus[i].GameURL = s.gameURL(data.Consensus[i].Game)
		}
	}
	data.ConsensusRecord = s.buildConsensusRecord()
	data.Previews, data.Shadow = s.buildPreviews()
	data.ActiveBets, data.SettledBets = s.buildBetRows()
	data.Equity = s.buildEquityChart()

	if quota, err := s.store.GetAPIQuota(); err != nil {
		log.Error().Err(err).Msg("dashboard: api quota lookup failed")
	} else if quota != nil {
		data.Quota = quota
		data.QuotaAge = formatAge(time.Since(quota.UpdatedAt))
		data.QuotaLow = quota.RequestsRemaining < 50
	}

	return data
}

// attachCLV fills each leaderboard row's closing-line-value summary from
// its portfolio's bets — settled and pending alike, since a pending bet's
// CLV is known from first pitch. Voids are left out: their game never ran
// as listed.
func (s *Server) attachCLV(rows []leaderRow) {
	settled, err := s.store.GetSettledBets()
	if err != nil {
		log.Error().Err(err).Msg("dashboard: settled bets for clv failed")
	}
	pending, err := s.store.GetPendingBets()
	if err != nil {
		log.Error().Err(err).Msg("dashboard: pending bets for clv failed")
	}

	byPortfolio := make(map[string]*clvSummary, len(rows))
	for i := range rows {
		byPortfolio[rows[i].Portfolio.ID] = &rows[i].CLV
	}
	for _, list := range [][]types.Bet{settled, pending} {
		for _, bet := range list {
			if bet.Status == types.BetStatusVoid {
				continue
			}
			if sum := byPortfolio[bet.PortfolioID]; sum != nil {
				sum.add(bet.CLV)
			}
		}
	}
}

// buildPreviews reads the persisted warmup previews: pending picks for the
// preview table plus each model's settled shadow record. Previews are
// recorded by the trading cycle at decision time — they capture the actual
// sampled decision, which is what makes the shadow record scoreable.
func (s *Server) buildPreviews() ([]previewRow, []shadowRow) {
	pending, err := s.store.GetPendingPreviewBets()
	if err != nil {
		log.Error().Err(err).Msg("dashboard: pending preview bets failed")
	}
	settled, err := s.store.GetSettledPreviewBets()
	if err != nil {
		log.Error().Err(err).Msg("dashboard: settled preview bets failed")
	}

	rows := make([]previewRow, 0, len(pending))
	for _, pb := range pending {
		row := previewRow{P: pb, Matchup: pb.GameID}
		if game, err := s.store.GetGameByID(pb.GameID); err == nil && game != nil {
			row.Game = game
			row.GameURL = s.gameURL(*game)
			row.Matchup = fmt.Sprintf("%s @ %s", game.AwayTeam, game.HomeTeam)
		}
		rows = append(rows, row)
	}
	sort.Slice(rows, func(i, j int) bool {
		return rows[i].P.ExpectedValue > rows[j].P.ExpectedValue
	})

	byModel := make(map[string]*shadowRow)
	for _, pb := range settled {
		row := byModel[pb.ModelID]
		if row == nil {
			row = &shadowRow{Model: pb.ModelID}
			byModel[pb.ModelID] = row
		}
		switch pb.Status {
		case types.BetStatusWon:
			row.Won++
		case types.BetStatusLost:
			row.Lost++
		}
		row.Profit += pb.Profit()
	}
	for _, pb := range pending {
		if row := byModel[pb.ModelID]; row != nil {
			row.Pending++
		} else {
			byModel[pb.ModelID] = &shadowRow{Model: pb.ModelID, Pending: 1}
		}
	}

	// Lineup order keeps shadow rows aligned with the palette slots
	shadow := make([]shadowRow, 0, len(byModel))
	for _, c := range s.lineup {
		if row, ok := byModel[c.Name]; ok {
			row.ProfitPositive = row.Profit >= 0
			row.Sports = contenderSports(c)
			shadow = append(shadow, *row)
			delete(byModel, c.Name)
		}
	}
	for _, row := range byModel { // retired models keep their history
		row.ProfitPositive = row.Profit >= 0
		shadow = append(shadow, *row)
	}

	return rows, shadow
}

// buildConsensusRecord aggregates the persisted shortlist picks into the
// record card: overall and split W–L / P&L at the flat notional stake.
// Voids show in the recent list but stay out of every W–L and ROI.
// Returns nil when nothing has ever been recorded, hiding the section.
func (s *Server) buildConsensusRecord() *consensusRecord {
	settled, err := s.store.GetSettledConsensusPicks()
	if err != nil {
		log.Error().Err(err).Msg("dashboard: settled consensus picks failed")
	}
	pending, err := s.store.GetPendingConsensusPicks()
	if err != nil {
		log.Error().Err(err).Msg("dashboard: pending consensus picks failed")
	}
	if len(settled) == 0 && len(pending) == 0 {
		return nil
	}

	// Split keys: every pick lands in "All picks", strong picks also in
	// "Strong", and each in its vote bucket ("5/5"…) or "notified" for
	// backfilled rows whose votes the ledger never stored.
	buckets := func(cp types.ConsensusPick) []string {
		keys := []string{"All picks"}
		if cp.IsStrong() {
			keys = append(keys, "Strong")
		}
		if cp.Votes != nil && cp.Total != nil {
			keys = append(keys, fmt.Sprintf("%d/%d", *cp.Votes, *cp.Total))
		} else {
			keys = append(keys, "notified")
		}
		return keys
	}

	lines := make(map[string]*recordLine)
	line := func(key string) *recordLine {
		if lines[key] == nil {
			lines[key] = &recordLine{Label: key}
		}
		return lines[key]
	}

	var staked = make(map[string]float64) // settled stake per line, for ROI
	for _, cp := range settled {
		if cp.Status == types.BetStatusVoid {
			continue
		}
		for _, key := range buckets(cp) {
			l := line(key)
			if cp.Status == types.BetStatusWon {
				l.Won++
			} else {
				l.Lost++
			}
			if cp.Pnl != nil {
				l.Profit += *cp.Pnl
			}
			staked[key] += cp.Stake
			l.CLV.add(cp.CLV)
		}
	}
	for _, cp := range pending {
		for _, key := range buckets(cp) {
			l := line(key)
			l.Pending++
			l.CLV.add(cp.CLV) // a pending pick's close is known from first pitch
		}
	}

	rec := &consensusRecord{Stake: s.cfg.Consensus.Stake}
	for _, key := range []string{"All picks", "Strong", "5/5", "4/5", "3/5", "notified"} {
		l, ok := lines[key]
		if !ok {
			continue
		}
		l.ProfitPositive = l.Profit >= 0
		l.HasSettled = l.Won+l.Lost > 0
		if st := staked[key]; st > 0 {
			l.ROI = l.Profit / st * 100
		}
		rec.Lines = append(rec.Lines, *l)
	}

	// Recent settled picks, newest first (store returns oldest first)
	const maxRecent = 8
	for i := len(settled) - 1; i >= 0 && len(rec.Recent) < maxRecent; i-- {
		cp := settled[i]
		row := consensusPickRow{
			P:       cp,
			Matchup: cp.GameID,
			Won:     cp.Status == types.BetStatusWon,
			Void:    cp.Status == types.BetStatusVoid,
		}
		if game, err := s.store.GetGameByID(cp.GameID); err == nil && game != nil {
			row.Game = game
			row.GameURL = s.gameURL(*game)
			row.Matchup = fmt.Sprintf("%s @ %s", game.AwayTeam, game.HomeTeam)
		}
		rec.Recent = append(rec.Recent, row)
	}

	return rec
}

// buildRecommendations runs every contender read-only over upcoming games —
// each model's posterior-mean pick, without placing anything. Means, not
// live samples: Thompson and epsilon-greedy re-roll per call, and a table
// that changes on every refresh reads as a bug. Odds are
// fetched once per game and shared across the lineup. The returned picks
// (per game, per model) feed the consensus section. Warmup-suppressed picks
// deliberately stay out of both: the preview section reads the persisted
// rows the trading cycle recorded, and the real-money consensus shortlist
// only ever reflects models trusted enough to bet.
func (s *Server) buildRecommendations(portfolios map[string]*types.Portfolio) ([]recommendation, map[string]consensus.GamePicks) {
	const maxGamesPerSport = 25
	var recs []recommendation
	picks := make(map[string]consensus.GamePicks)

	for _, sport := range s.cfg.Sports() {
		games, err := s.store.GetUpcomingGames(sport)
		if err != nil {
			log.Error().Err(err).Str("sport", sport).Msg("dashboard: upcoming games failed")
			continue
		}
		if len(games) > maxGamesPerSport {
			games = games[:maxGamesPerSport]
		}

		for _, game := range games {
			odds, err := s.store.GetOddsForGame(game.ID)
			if err != nil || len(odds) == 0 {
				continue
			}

			var oddsAge string
			var newest time.Time
			for _, o := range odds {
				if o.RetrievedAt.After(newest) {
					newest = o.RetrievedAt
				}
			}
			if !newest.IsZero() {
				oddsAge = formatAge(time.Since(newest))
			}

			gameURL := s.gameURL(game)

			for _, c := range s.lineup {
				if c.Paused || !c.CoversSport(sport) {
					continue
				}

				bet := c.Selector.RecommendMeanBet(game, odds)
				if bet == nil {
					continue
				}

				bankroll := s.cfg.Trading.InitialBankroll
				if p := portfolios[c.Name]; p != nil {
					bankroll = p.Balance
				}
				// The selector's own sizing rule: Kelly for edge strategies,
				// flat for winner and steam (whose picks have ~no Kelly edge)
				stake := c.Selector.Stake(bet, bankroll, s.cfg.Trading)
				if stake < s.cfg.Trading.MinStake {
					continue
				}

				alreadyBet, _ := s.store.BetExists(c.Portfolio, game.ID)

				recs = append(recs, recommendation{
					Model:      c.Name,
					Game:       game,
					GameURL:    gameURL,
					Bet:        *bet,
					Stake:      stake,
					AlreadyBet: alreadyBet,
					OddsAge:    oddsAge,
				})

				gp := picks[game.ID]
				gp.Game = game
				gp.Picks = append(gp.Picks, consensus.ModelPick{
					Model:     c.Name,
					Selection: bet.Selection,
					Prob:      bet.Probability,
					EV:        bet.ExpectedValue,
					Odds:      bet.Odds,
					Bookmaker: bet.Bookmaker,
				})
				picks[game.ID] = gp
			}
		}
	}

	sort.Slice(recs, func(i, j int) bool {
		return recs[i].Bet.ExpectedValue > recs[j].Bet.ExpectedValue
	})

	return recs, picks
}

func (s *Server) buildBetRows() (active, settled []betRow) {
	pending, err := s.store.GetPendingBets()
	if err != nil {
		log.Error().Err(err).Msg("dashboard: pending bets failed")
	}
	for _, bet := range pending {
		active = append(active, s.toBetRow(bet))
	}

	all, err := s.store.GetSettledBets()
	if err != nil {
		log.Error().Err(err).Msg("dashboard: settled bets failed")
	}
	// Most recent 20 for the table
	for i := len(all) - 1; i >= 0 && len(settled) < 20; i-- {
		settled = append(settled, s.toBetRow(all[i]))
	}

	return active, settled
}

func (s *Server) toBetRow(bet types.Bet) betRow {
	row := betRow{Bet: bet, Won: bet.Status == types.BetStatusWon, Void: bet.Status == types.BetStatusVoid}
	game, err := s.store.GetGameByID(bet.GameID)
	if err == nil && game != nil {
		row.Game = game
		row.GameURL = s.gameURL(*game)
		row.Matchup = fmt.Sprintf("%s @ %s", game.AwayTeam, game.HomeTeam)
	} else {
		row.Matchup = bet.GameID
	}
	return row
}

// buildEquityChart renders one cash-balance series per contender as SVG
// geometry. Each series tracks cash: down by the stake when a bet is
// placed, up by the payout when one settles, so every curve ends at its
// portfolio's current balance. Lost settlements move no cash and add no
// point. A contender with no bets draws no series but keeps its palette
// slot — color follows the entity.
func (s *Server) buildEquityChart() *equityChart {
	settled, err := s.store.GetSettledBets()
	if err != nil {
		return nil
	}
	pending, err := s.store.GetPendingBets()
	if err != nil {
		return nil
	}

	const width, height = 800.0, 240.0
	const padLeft, padRight, padTop, padBottom = 56.0, 112.0, 14.0, 26.0

	byPortfolio := make(map[string][]types.Bet)
	for _, bet := range append(append([]types.Bet{}, settled...), pending...) {
		byPortfolio[bet.PortfolioID] = append(byPortfolio[bet.PortfolioID], bet)
	}

	type event struct {
		at    time.Time
		delta float64
	}
	type sample struct {
		at    time.Time
		value float64
	}
	type seriesData struct {
		name    string
		slot    int
		samples []sample
	}

	// Build every series' samples first: axis scales span all of them.
	var all []seriesData
	var minY, maxY float64
	var startT, endT time.Time
	first := true

	extend := func(v float64) {
		if v < minY {
			minY = v
		}
		if v > maxY {
			maxY = v
		}
	}

	baseline := s.cfg.Trading.InitialBankroll
	for i, c := range s.lineup {
		portfolio, err := s.store.GetPortfolio(c.Portfolio)
		if err != nil || portfolio == nil {
			continue
		}
		if i == 0 {
			baseline = portfolio.InitialBankroll
		}

		events := []event{}
		for _, bet := range byPortfolio[c.Portfolio] {
			if !bet.CreatedAt.IsZero() {
				events = append(events, event{at: bet.CreatedAt, delta: -bet.Stake})
			}
			if bet.SettledAt != nil && bet.ActualWin != nil && *bet.ActualWin > 0 {
				events = append(events, event{at: *bet.SettledAt, delta: *bet.ActualWin})
			}
		}
		if len(events) == 0 {
			continue
		}
		sort.Slice(events, func(a, b int) bool { return events[a].at.Before(events[b].at) })

		bankroll := portfolio.InitialBankroll
		samples := make([]sample, 0, len(events))
		for _, ev := range events {
			bankroll += ev.delta
			samples = append(samples, sample{at: ev.at, value: bankroll})
		}

		if first {
			minY, maxY = portfolio.InitialBankroll, portfolio.InitialBankroll
			startT, endT = samples[0].at, samples[len(samples)-1].at
			first = false
		}
		extend(portfolio.InitialBankroll)
		for _, p := range samples {
			extend(p.value)
		}
		if samples[0].at.Before(startT) {
			startT = samples[0].at
		}
		if samples[len(samples)-1].at.After(endT) {
			endT = samples[len(samples)-1].at
		}

		all = append(all, seriesData{name: c.Name, slot: i + 1, samples: samples})
	}
	if len(all) == 0 {
		return nil
	}

	span := maxY - minY
	if span < 1 {
		span = 1
	}
	minY -= span * 0.1
	maxY += span * 0.1

	timeSpan := endT.Sub(startT).Seconds()
	if timeSpan < 1 {
		timeSpan = 1
	}

	plotW := width - padLeft - padRight
	plotH := height - padTop - padBottom

	toX := func(t time.Time) float64 {
		return padLeft + (t.Sub(startT).Seconds()/timeSpan)*plotW
	}
	toY := func(v float64) float64 {
		return padTop + (1-(v-minY)/(maxY-minY))*plotH
	}

	series := make([]equitySeries, 0, len(all))
	for _, sd := range all {
		var path strings.Builder
		points := make([]equityPoint, 0, len(sd.samples))
		for i, p := range sd.samples {
			x, y := toX(p.at), toY(p.value)
			if i == 0 {
				fmt.Fprintf(&path, "M%.1f %.1f", x, y)
			} else {
				fmt.Fprintf(&path, " L%.1f %.1f", x, y)
			}
			points = append(points, equityPoint{
				X:     x,
				Y:     y,
				Label: fmt.Sprintf("%s — %s — $%.2f", sd.name, p.at.Format("Jan 2 15:04"), p.value),
			})
		}
		last := points[len(points)-1]
		series = append(series, equitySeries{
			Name:   sd.name,
			Slot:   sd.slot,
			Path:   path.String(),
			Points: points,
			// Labels live in the right gutter so long names never clip
			EndX: width - padRight + 4,
			EndY: last.Y,
		})
	}

	// Stagger end labels: names anchored to line ends must not overlap.
	order := make([]int, len(series))
	for i := range order {
		order[i] = i
	}
	sort.Slice(order, func(a, b int) bool { return series[order[a]].EndY < series[order[b]].EndY })
	const labelGap = 14.0
	prev := -labelGap
	for _, idx := range order {
		if series[idx].EndY < prev+labelGap {
			series[idx].EndY = prev + labelGap
		}
		prev = series[idx].EndY
	}

	grid := make([]gridLine, 0, 4)
	for i := 0; i <= 3; i++ {
		v := minY + (maxY-minY)*float64(i)/3
		grid = append(grid, gridLine{Y: toY(v), Label: fmt.Sprintf("$%.0f", v)})
	}

	return &equityChart{
		Series:    series,
		Grid:      grid,
		BaselineY: toY(baseline),
		Width:     width,
		Height:    height,
	}
}

func formatAge(d time.Duration) string {
	switch {
	case d < time.Minute:
		return "just now"
	case d < time.Hour:
		return fmt.Sprintf("%dm ago", int(d.Minutes()))
	case d < 48*time.Hour:
		return fmt.Sprintf("%dh ago", int(d.Hours()))
	default:
		return fmt.Sprintf("%dd ago", int(d.Hours()/24))
	}
}
