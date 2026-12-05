package clv

import (
	"fmt"
	"time"

	"github.com/austinbyron/betanalysis/pkg/types"
	"github.com/rs/zerolog/log"
)

// Store is the storage surface the capture job needs
type Store interface {
	// GetBetsAwaitingCLV / GetConsensusPicksAwaitingCLV return picks whose
	// game commenced before the cutoff (UTC wall clock) and that have not
	// been evaluated yet.
	GetBetsAwaitingCLV(cutoff time.Time) ([]types.CLVTarget, error)
	GetConsensusPicksAwaitingCLV(cutoff time.Time) ([]types.CLVTarget, error)
	// GetClosingOdds returns each bookmaker's last h2h snapshot taken at
	// or before commence.
	GetClosingOdds(gameID string, commence time.Time) ([]types.GameOdds, error)
	SaveBetCLV(id string, r types.CLVResult, at time.Time) error
	SaveConsensusPickCLV(id string, r types.CLVResult, at time.Time) error
}

// SettleDelay keeps the job off games that only just started: a book poll
// stamped before first pitch may still be writing. Closing data is final
// once it lands, so waiting costs nothing.
const SettleDelay = 15 * time.Minute

// Capturer evaluates closing line value for commenced picks
type Capturer struct {
	store Store
	now   func() time.Time
}

// NewCapturer creates a capture job over a store
func NewCapturer(store Store) *Capturer {
	return &Capturer{store: store, now: time.Now}
}

// Stats summarizes one capture pass
type Stats struct {
	Bets, BetsWithCLV   int
	Picks, PicksWithCLV int
}

// Run evaluates every pending pick once. Picks with no closing snapshot are
// still stamped (clv_at) with nil values: commenced games get no new
// pre-commence odds, so retrying could never help.
func (c *Capturer) Run() (Stats, error) {
	var st Stats
	now := c.now().UTC()
	cutoff := now.Add(-SettleDelay)

	closing := make(map[string][]types.GameOdds) // per game, shared by bets and picks
	lookup := func(t types.CLVTarget) ([]types.GameOdds, error) {
		if odds, ok := closing[t.GameID]; ok {
			return odds, nil
		}
		odds, err := c.store.GetClosingOdds(t.GameID, t.CommenceTime)
		if err != nil {
			return nil, err
		}
		closing[t.GameID] = odds
		return odds, nil
	}

	bets, err := c.store.GetBetsAwaitingCLV(cutoff)
	if err != nil {
		return st, fmt.Errorf("bets awaiting clv: %w", err)
	}
	for _, t := range bets {
		odds, err := lookup(t)
		if err != nil {
			return st, fmt.Errorf("closing odds for %s: %w", t.GameID, err)
		}
		r := Compute(t, odds)
		if err := c.store.SaveBetCLV(t.ID, r, now); err != nil {
			return st, fmt.Errorf("save bet clv %s: %w", t.ID, err)
		}
		st.Bets++
		if r.CLV != nil {
			st.BetsWithCLV++
		}
	}

	picks, err := c.store.GetConsensusPicksAwaitingCLV(cutoff)
	if err != nil {
		return st, fmt.Errorf("consensus picks awaiting clv: %w", err)
	}
	for _, t := range picks {
		odds, err := lookup(t)
		if err != nil {
			return st, fmt.Errorf("closing odds for %s: %w", t.GameID, err)
		}
		r := Compute(t, odds)
		if err := c.store.SaveConsensusPickCLV(t.ID, r, now); err != nil {
			return st, fmt.Errorf("save consensus clv %s: %w", t.ID, err)
		}
		st.Picks++
		if r.CLV != nil {
			st.PicksWithCLV++
		}
	}

	if st.Bets+st.Picks > 0 {
		log.Info().Int("bets", st.Bets).Int("bets_with_clv", st.BetsWithCLV).
			Int("picks", st.Picks).Int("picks_with_clv", st.PicksWithCLV).
			Msg("Closing line value captured")
	}
	return st, nil
}
