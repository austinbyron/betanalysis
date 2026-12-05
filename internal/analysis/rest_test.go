package analysis

import (
	"math"
	"testing"
	"time"

	"github.com/austinbyron/betanalysis/pkg/types"
)

func nbaGame(id, home, away string, start time.Time) types.Game {
	return types.Game{ID: id, SportKey: "basketball_nba", HomeTeam: home, AwayTeam: away, Status: "scheduled", CommenceTime: start}
}

// 7:30pm Eastern on the given December day
func eastern(day int) time.Time {
	loc, _ := time.LoadLocation("America/New_York")
	return time.Date(2026, 12, day, 19, 30, 0, 0, loc)
}

func TestRestAdjusterPenalizesBackToBack(t *testing.T) {
	history := stubGames{
		nbaGame("prev", "Celtics", "Knicks", eastern(3)), // Celtics played last night
		nbaGame("old", "Lakers", "Suns", eastern(1)),     // Lakers rested two days
	}
	adj := NewRestAdjuster(history, 0.03)
	tonight := nbaGame("g", "Celtics", "Lakers", eastern(4))

	home, away := adj.Adjust(tonight, 0.6, 0.4)
	if math.Abs(home-0.57) > 1e-9 || math.Abs(away-0.43) > 1e-9 {
		t.Errorf("tired home side = %.4f/%.4f, want 0.57/0.43", home, away)
	}

	// Mirror: tired away side shifts toward home
	flipped := nbaGame("g2", "Lakers", "Celtics", eastern(4))
	home, _ = adj.Adjust(flipped, 0.5, 0.5)
	if math.Abs(home-0.53) > 1e-9 {
		t.Errorf("tired away side: home = %.4f, want 0.53", home)
	}
}

func TestRestAdjusterBothTiredCancels(t *testing.T) {
	history := stubGames{
		nbaGame("a", "Celtics", "Knicks", eastern(3)),
		nbaGame("b", "Lakers", "Suns", eastern(3)),
	}
	adj := NewRestAdjuster(history, 0.03)
	home, away := adj.Adjust(nbaGame("g", "Celtics", "Lakers", eastern(4)), 0.6, 0.4)
	if home != 0.6 || away != 0.4 {
		t.Errorf("both on back-to-backs should cancel, got %.3f/%.3f", home, away)
	}
}

func TestRestAdjusterFailsOpenWithoutHistory(t *testing.T) {
	adj := NewRestAdjuster(stubGames{}, 0.03)
	home, away := adj.Adjust(nbaGame("g", "Celtics", "Lakers", eastern(4)), 0.6, 0.4)
	if home != 0.6 || away != 0.4 {
		t.Errorf("no history must pass through, got %.3f/%.3f", home, away)
	}
}

func TestRestAdjusterIgnoresTheGameItselfAndLaterGames(t *testing.T) {
	tonight := nbaGame("g", "Celtics", "Lakers", eastern(4))
	history := stubGames{
		tonight,
		nbaGame("future", "Celtics", "Knicks", eastern(5)),
	}
	adj := NewRestAdjuster(history, 0.03)
	if home, _ := adj.Adjust(tonight, 0.5, 0.5); home != 0.5 {
		t.Errorf("only earlier games count, got home %.3f", home)
	}
}

func TestRestAdjusterLateTipStillCountsAsPreviousDay(t *testing.T) {
	loc, _ := time.LoadLocation("America/New_York")
	lateTip := time.Date(2026, 12, 3, 22, 30, 0, 0, loc) // 10:30pm ET
	history := stubGames{nbaGame("late", "Lakers", "Suns", lateTip)}
	adj := NewRestAdjuster(history, 0.03)
	early := nbaGame("g", "Celtics", "Lakers", time.Date(2026, 12, 4, 15, 0, 0, 0, loc)) // 3pm next day

	home, _ := adj.Adjust(early, 0.5, 0.5)
	if math.Abs(home-0.53) > 1e-9 {
		t.Errorf("Eastern calendar day boundary: home = %.4f, want 0.53", home)
	}
	hd, hok, ad, aok := adj.RestDays(early)
	if hok || !aok || ad != 1 {
		t.Errorf("RestDays = %d/%v %d/%v, want home none, away 1", hd, hok, ad, aok)
	}
}

// scheduleGames serves the ScheduleProvider path (unscored games included)
type scheduleGames struct {
	finished, schedule []types.Game
}

func (s scheduleGames) FinishedGames(string) ([]types.Game, error) { return s.finished, nil }
func (s scheduleGames) ScheduleGames(string, time.Time) ([]types.Game, error) {
	return s.schedule, nil
}

func TestRestAdjusterPrefersScheduleProvider(t *testing.T) {
	// Last night's game has no score yet: only the schedule knows about it
	src := scheduleGames{schedule: []types.Game{nbaGame("prev", "Celtics", "Knicks", eastern(3))}}
	adj := NewRestAdjuster(src, 0.03)
	home, _ := adj.Adjust(nbaGame("g", "Celtics", "Lakers", eastern(4)), 0.5, 0.5)
	if math.Abs(home-0.47) > 1e-9 {
		t.Errorf("unscored back-to-back should count: home = %.4f, want 0.47", home)
	}
}
