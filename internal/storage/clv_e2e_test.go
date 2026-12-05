//go:build e2e

// End-to-end smoke for the CLV SQL against a real Postgres (embedded, no
// Docker). Run with: go test -tags e2e ./internal/storage/
package storage

import (
	"math"
	"os"
	"path/filepath"
	"sort"
	"testing"
	"time"

	embeddedpostgres "github.com/fergusstrange/embedded-postgres"

	"github.com/austinbyron/betanalysis/internal/clv"
	"github.com/austinbyron/betanalysis/internal/config"
	"github.com/austinbyron/betanalysis/pkg/types"
)

func startPostgres(t *testing.T) *PostgresDB {
	t.Helper()
	const port = 54329
	pg := embeddedpostgres.NewDatabase(embeddedpostgres.DefaultConfig().
		Version(embeddedpostgres.V16).Port(port).
		Username("betuser").Password("betpass").Database("betanalysis").
		RuntimePath(t.TempDir()).
		StartParameters(map[string]string{"timezone": "America/Los_Angeles"}))
	if err := pg.Start(); err != nil {
		t.Fatalf("start embedded postgres: %v", err)
	}
	t.Cleanup(func() { pg.Stop() })

	db, err := NewPostgres(config.DatabaseConfig{Host: "localhost", Port: port, Name: "betanalysis",
		User: "betuser", Password: "betpass", SSLMode: "disable"})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { db.Close() })

	files, _ := filepath.Glob("../../migrations/*.sql")
	sort.Strings(files)
	for _, f := range files {
		sql, err := os.ReadFile(f)
		if err != nil {
			t.Fatal(err)
		}
		if _, err := db.DB().Exec(string(sql)); err != nil {
			t.Fatalf("migration %s: %v", filepath.Base(f), err)
		}
	}
	return db
}

func fp(v float64) *float64 { return &v }

func TestCLVCaptureEndToEnd(t *testing.T) {
	db := startPostgres(t)
	now := time.Now().UTC().Truncate(time.Second)
	commence := now.Add(-3 * time.Hour)

	games := []types.Game{
		{ID: "g1", SportKey: "baseball_mlb", CommenceTime: commence, HomeTeam: "Padres", AwayTeam: "Dodgers", Status: "scheduled"},
		{ID: "g2", SportKey: "baseball_mlb", CommenceTime: commence, HomeTeam: "Cubs", AwayTeam: "Mets", Status: "scheduled"},
		{ID: "g3", SportKey: "baseball_mlb", CommenceTime: now.Add(2 * time.Hour), HomeTeam: "Rays", AwayTeam: "Twins", Status: "scheduled"},
	}
	if err := db.SaveGames(games); err != nil {
		t.Fatal(err)
	}

	odds := []types.GameOdds{
		// dk: early line, then the close at 1.909/1.909
		{GameID: "g1", Bookmaker: "draftkings", MarketType: "h2h", HomeOdds: fp(2.2), AwayOdds: fp(1.7),
			LastUpdate: commence.Add(-6 * time.Hour), RetrievedAt: commence.Add(-6 * time.Hour), Source: "draftkings"},
		{GameID: "g1", Bookmaker: "draftkings", MarketType: "h2h", HomeOdds: fp(1.909), AwayOdds: fp(1.909),
			LastUpdate: commence.Add(-30 * time.Minute), RetrievedAt: commence.Add(-30 * time.Minute), Source: "draftkings"},
		// in-play snapshot after commence must be ignored
		{GameID: "g1", Bookmaker: "draftkings", MarketType: "h2h", HomeOdds: fp(5.0), AwayOdds: fp(1.1),
			LastUpdate: commence.Add(time.Hour), RetrievedAt: commence.Add(time.Hour), Source: "draftkings"},
		// legacy local-stamped row: retrieved_at looks pre-commence, last_update says in-play
		{GameID: "g1", Bookmaker: "fanduel", MarketType: "h2h", HomeOdds: fp(6.0), AwayOdds: fp(1.05),
			LastUpdate: commence.Add(2 * time.Hour), RetrievedAt: commence.Add(-5 * time.Hour)},
		{GameID: "g1", Bookmaker: "fanduel", MarketType: "h2h", HomeOdds: fp(1.909), AwayOdds: fp(1.909),
			LastUpdate: commence.Add(-8 * time.Hour), RetrievedAt: commence.Add(-7 * time.Hour)},
		// spreads rows are not the moneyline
		{GameID: "g1", Bookmaker: "betmgm", MarketType: "spreads", HomeOdds: fp(1.5), AwayOdds: fp(2.6),
			LastUpdate: commence.Add(-time.Hour), RetrievedAt: commence.Add(-time.Hour)},
	}
	if err := db.SaveOdds(odds); err != nil {
		t.Fatal(err)
	}

	closing, err := db.GetClosingOdds("g1", commence)
	if err != nil {
		t.Fatal(err)
	}
	if len(closing) != 2 {
		t.Fatalf("closing snapshots = %d, want dk + fd: %+v", len(closing), closing)
	}
	for _, o := range closing {
		if *o.HomeOdds != 1.909 {
			t.Errorf("%s closing home = %v, want the last pre-commence 1.909", o.Bookmaker, *o.HomeOdds)
		}
	}

	if err := db.CreatePortfolio(types.Portfolio{ID: "p1", Name: "p1"}); err != nil {
		t.Fatal(err)
	}
	for _, b := range []types.Bet{
		{ID: "b1", PortfolioID: "p1", GameID: "g1", Selection: "home", MarketType: "h2h", Odds: 2.2, Stake: 10,
			Status: "pending", Bookmaker: "draftkings", ModelID: "m"},
		{ID: "b2", PortfolioID: "p1", GameID: "g2", Selection: "home", MarketType: "h2h", Odds: 2.0, Stake: 10,
			Status: "won", Bookmaker: "draftkings", ModelID: "m"}, // no snapshots
		{ID: "b3", PortfolioID: "p1", GameID: "g3", Selection: "home", MarketType: "h2h", Odds: 2.0, Stake: 10,
			Status: "pending", Bookmaker: "draftkings", ModelID: "m"}, // not started
		{ID: "b4", PortfolioID: "p1", GameID: "g1", Selection: "away", MarketType: "h2h", Odds: 2.0, Stake: 10,
			Status: "void", Bookmaker: "draftkings", ModelID: "m"},
	} {
		if err := db.PlaceBet(b); err != nil {
			t.Fatal(err)
		}
	}
	if _, err := db.RecordConsensusPick(types.ConsensusPick{GameID: "g1", Selection: "away", BestOdds: 2.05,
		BestBook: "fanduel", Stake: 10, Status: "pending", CreatedAt: now}); err != nil {
		t.Fatal(err)
	}

	st, err := clv.NewCapturer(db).Run()
	if err != nil {
		t.Fatal(err)
	}
	if st.Bets != 2 || st.BetsWithCLV != 1 || st.Picks != 1 || st.PicksWithCLV != 1 {
		t.Errorf("stats = %+v, want 2 bets (1 with clv), 1 pick", st)
	}

	pending, err := db.GetPendingBets()
	if err != nil {
		t.Fatalf("GetPendingBets scans CLV columns: %v", err)
	}
	var b1, b3 *types.Bet
	for i := range pending {
		switch pending[i].ID {
		case "b1":
			b1 = &pending[i]
		case "b3":
			b3 = &pending[i]
		}
	}
	if b1 == nil || b1.CLV == nil || b1.ClosingOdds == nil || b1.PriceCLV == nil || b1.CLVAt == nil {
		t.Fatalf("b1 not evaluated: %+v", b1)
	}
	if math.Abs(*b1.CLV-0.1) > 1e-9 || *b1.ClosingOdds != 1.909 || math.Abs(*b1.ClosingFairProb-0.5) > 1e-9 {
		t.Errorf("b1 clv=%v closing=%v fair=%v", *b1.CLV, *b1.ClosingOdds, *b1.ClosingFairProb)
	}
	if d := b1.CLVAt.Sub(now); d < -time.Minute || d > time.Minute {
		t.Errorf("clv_at %v not UTC wall clock near %v", b1.CLVAt, now)
	}
	if b3.CLVAt != nil {
		t.Error("b3's game has not started")
	}

	picks, err := db.GetPendingConsensusPicks()
	if err != nil || len(picks) != 1 || picks[0].CLV == nil {
		t.Fatalf("consensus pick clv: %v %+v", err, picks)
	}
	if math.Abs(*picks[0].CLV-0.025) > 1e-9 {
		t.Errorf("pick clv = %v, want 0.025", *picks[0].CLV)
	}

	// Rerun is a no-op; recompute re-evaluates the same rows
	if st, _ := clv.NewCapturer(db).Run(); st.Bets+st.Picks != 0 {
		t.Errorf("rerun re-evaluated: %+v", st)
	}
	if err := db.ResetCLV(); err != nil {
		t.Fatal(err)
	}
	if st, _ := clv.NewCapturer(db).Run(); st.Bets != 2 || st.Picks != 1 {
		t.Errorf("after reset: %+v", st)
	}
	if _, err := db.GetSettledBets(); err != nil {
		t.Fatalf("GetSettledBets: %v", err)
	}
	if _, err := db.GetSettledConsensusPicks(); err != nil {
		t.Fatalf("GetSettledConsensusPicks: %v", err)
	}
}
