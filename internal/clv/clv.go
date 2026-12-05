// Package clv measures closing line value: whether the market moved toward
// a pick between bet time and first pitch/kickoff. Win/loss records need
// months to separate skill from luck; CLV says within weeks whether a model
// finds prices the market later agrees were too generous.
//
// Definitions (per pick, moneyline only):
//
//   - Closing snapshot: each bookmaker's last h2h snapshot taken at or
//     before commence_time. Books whose last quote is more than FreshWindow
//     older than the game's freshest pre-commence quote are dropped from the
//     consensus — the Odds API collects once per game-day, the direct book
//     polls hourly, and a morning line is not a close.
//   - Closing fair probability: each kept book's line is de-vigged
//     multiplicatively (implied probabilities scaled to sum to 1), then the
//     median across books is taken for the selection. Median, not mean: one
//     stale or offshore outlier book can't drag the close.
//   - CLV: the bet's EV at the closing fair line, odds * fair - 1. Positive
//     means the bet was +EV against where the market settled.
//   - Price CLV: odds / closing_odds - 1 against the same book's close.
package clv

import (
	"sort"
	"time"

	"github.com/austinbyron/betanalysis/pkg/types"
)

// FreshWindow bounds how stale a book's last pre-commence quote may be,
// relative to the game's freshest quote, and still count toward the close.
const FreshWindow = 12 * time.Hour

// Devig converts a moneyline's decimal odds to fair probabilities by
// scaling the implied probabilities to sum to 1. draw is 0 for two-way
// markets. ok is false when any required price is missing or invalid.
func Devig(home, away, draw float64) (ph, pa, pd float64, ok bool) {
	if home <= 1 || away <= 1 || (draw != 0 && draw <= 1) {
		return 0, 0, 0, false
	}
	ih, ia := 1/home, 1/away
	var id float64
	if draw > 0 {
		id = 1 / draw
	}
	sum := ih + ia + id
	return ih / sum, ia / sum, id / sum, true
}

// Median returns the median of xs (mean of the middle pair for even
// lengths). ok is false for an empty slice. xs is not modified.
func Median(xs []float64) (float64, bool) {
	if len(xs) == 0 {
		return 0, false
	}
	s := append([]float64(nil), xs...)
	sort.Float64s(s)
	mid := len(s) / 2
	if len(s)%2 == 1 {
		return s[mid], true
	}
	return (s[mid-1] + s[mid]) / 2, true
}

// price returns a snapshot's odds for a selection, 0 when absent
func price(o types.GameOdds, selection string) float64 {
	var p *float64
	switch selection {
	case types.OutcomeHome:
		p = o.HomeOdds
	case types.OutcomeAway:
		p = o.AwayOdds
	case types.OutcomeDraw:
		p = o.DrawOdds
	}
	if p == nil {
		return 0
	}
	return *p
}

// FairProb is the closing fair probability for a selection across the
// closing snapshots (one per bookmaker, all already pre-commence).
func FairProb(closing []types.GameOdds, selection string) (float64, bool) {
	var newest time.Time
	for _, o := range closing {
		if o.RetrievedAt.After(newest) {
			newest = o.RetrievedAt
		}
	}

	probs := make([]float64, 0, len(closing))
	for _, o := range closing {
		if newest.Sub(o.RetrievedAt) > FreshWindow {
			continue
		}
		ph, pa, pd, ok := Devig(price(o, types.OutcomeHome), price(o, types.OutcomeAway), price(o, types.OutcomeDraw))
		if !ok {
			continue
		}
		switch selection {
		case types.OutcomeHome:
			probs = append(probs, ph)
		case types.OutcomeAway:
			probs = append(probs, pa)
		case types.OutcomeDraw:
			if pd > 0 {
				probs = append(probs, pd)
			}
		}
	}
	return Median(probs)
}

// Compute scores one pick against its game's closing snapshots
func Compute(t types.CLVTarget, closing []types.GameOdds) types.CLVResult {
	var r types.CLVResult
	if fair, ok := FairProb(closing, t.Selection); ok && t.Odds > 1 {
		edge := t.Odds*fair - 1
		r.ClosingFairProb = &fair
		r.CLV = &edge
	}
	for _, o := range closing {
		if o.Bookmaker != t.Bookmaker {
			continue
		}
		if p := price(o, t.Selection); p > 1 && t.Odds > 1 {
			move := t.Odds/p - 1
			r.ClosingOdds = &p
			r.PriceCLV = &move
		}
		break
	}
	return r
}
