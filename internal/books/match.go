package books

import (
	"math"
	"time"

	"github.com/austinbyron/betanalysis/internal/teams"
	"github.com/austinbyron/betanalysis/pkg/types"
	"github.com/rs/zerolog/log"
)

// matchWindow is how far a book's start time may sit from the stored
// commence time — books round kickoffs differently and reschedules drift.
const matchWindow = 3 * time.Hour

// placeholderWindow is the fallback for slates whose aggregator time is a
// TBD placeholder (college Saturdays arrive as 16:00 UTC until the TV
// window is set). A same-day match is accepted only when the team pair is
// unique inside it, so MLB doubleheaders can never be confused.
const placeholderWindow = 24 * time.Hour

// Match links book lines to known games (same sport, compatible team
// names, closest start within the window) and expands each into the odds
// rows the engine reads: one per market offered. Lines with no home are
// counted, not stored — the aggregator is the slate authority.
func Match(lines []Line, games []types.Game, source string, now time.Time) (odds []types.GameOdds, unmatched int) {
	for _, l := range lines {
		g, ok := bestGame(l, games)
		if !ok {
			// Neutral-site games (college tournaments, "home" by
			// convention only) can list the teams the other way round.
			if g, ok = bestGame(l.swapped(), games); ok {
				l = l.swapped()
			}
		}
		if !ok {
			unmatched++
			log.Debug().Str("book", l.Bookmaker).Str("away", l.Away).Str("home", l.Home).
				Time("start", l.Commence).Msg("books: line matched no upcoming game")
			continue
		}
		base := types.GameOdds{GameID: g.ID, Bookmaker: l.Bookmaker, Source: source, LastUpdate: now, RetrievedAt: now}

		if l.HomeML != nil && l.AwayML != nil {
			o := base
			o.MarketType = types.MarketMoneyline
			o.HomeOdds, o.AwayOdds = l.HomeML, l.AwayML
			odds = append(odds, o)
		}
		if l.HomeSpread != nil && l.AwaySpread != nil && l.HomeSpreadOdds != nil && l.AwaySpreadOdds != nil {
			o := base
			o.MarketType = types.MarketSpread
			o.HomeSpread, o.AwaySpread = l.HomeSpread, l.AwaySpread
			o.HomeOdds, o.AwayOdds = l.HomeSpreadOdds, l.AwaySpreadOdds
			odds = append(odds, o)
		}
		if l.Total != nil && l.OverOdds != nil && l.UnderOdds != nil {
			o := base
			o.MarketType = types.MarketTotals
			o.OverUnder, o.OverOdds, o.UnderOdds = l.Total, l.OverOdds, l.UnderOdds
			odds = append(odds, o)
		}
	}
	return odds, unmatched
}

// bestGame picks the closest-start compatible game; on equal gaps (a
// Saturday college slate shares kickoffs) the more specific name match
// wins — fewer tokens left over after the book's spelling.
func bestGame(l Line, games []types.Game) (types.Game, bool) {
	if g, ok := closestWithin(l, games, matchWindow); ok {
		return g, true
	}
	// Placeholder-time fallback: unique pair within a day
	var only types.Game
	n := 0
	for _, g := range games {
		gap := math.Abs(g.CommenceTime.Sub(l.Commence).Seconds())
		if gap > placeholderWindow.Seconds() {
			continue
		}
		if teams.Compatible(l.Home, g.HomeTeam) && teams.Compatible(l.Away, g.AwayTeam) {
			only = g
			n++
		}
	}
	return only, n == 1
}

func closestWithin(l Line, games []types.Game, window time.Duration) (types.Game, bool) {
	var best types.Game
	bestGap, bestLeft := math.MaxFloat64, math.MaxInt
	for _, g := range games {
		gap := math.Abs(g.CommenceTime.Sub(l.Commence).Seconds())
		if gap > window.Seconds() || gap > bestGap {
			continue
		}
		if !teams.Compatible(l.Home, g.HomeTeam) || !teams.Compatible(l.Away, g.AwayTeam) {
			continue
		}
		left := teams.Leftover(l.Home, g.HomeTeam) + teams.Leftover(l.Away, g.AwayTeam)
		if gap < bestGap || left < bestLeft {
			best, bestGap, bestLeft = g, gap, left
		}
	}
	return best, bestGap < math.MaxFloat64
}

// swapped returns the line with home and away exchanged, prices included
func (l Line) swapped() Line {
	s := l
	s.Home, s.Away = l.Away, l.Home
	s.HomeML, s.AwayML = l.AwayML, l.HomeML
	s.HomeSpread, s.AwaySpread = l.AwaySpread, l.HomeSpread
	s.HomeSpreadOdds, s.AwaySpreadOdds = l.AwaySpreadOdds, l.HomeSpreadOdds
	return s
}
