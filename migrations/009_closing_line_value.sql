-- Closing line value: how a bet's price compares with the market's last
-- pre-commence line. CLV converges in weeks where win/loss needs months.
-- Filled by the CLV capture job (internal/clv) once a game commences; the
-- `clv-backfill` CLI fills history from the append-only game_odds.
--
--   closing_odds       same bookmaker's last pre-commence price for the
--                      selection (NULL when that book has no snapshot)
--   closing_fair_prob  median across books of each book's de-vigged
--                      (multiplicative) probability for the selection, from
--                      each book's last pre-commence snapshot, keeping books
--                      quoted within 12h of the freshest one
--   clv                bet EV at the closing fair line: odds * closing_fair_prob - 1
--   price_clv          odds / closing_odds - 1 (same-book price move)
--   clv_at             when the closing line was evaluated (UTC). Set even
--                      when no snapshot existed, so the job never retries a
--                      closed game: closing data cannot change after commence.
--
-- Apply manually via psql on the live Pi BEFORE deploying the code that
-- reads these columns (deploy.sh does not run migrations). Idempotent.

ALTER TABLE bets ADD COLUMN IF NOT EXISTS closing_odds DECIMAL(10, 4);
ALTER TABLE bets ADD COLUMN IF NOT EXISTS closing_fair_prob DOUBLE PRECISION;
ALTER TABLE bets ADD COLUMN IF NOT EXISTS clv DOUBLE PRECISION;
ALTER TABLE bets ADD COLUMN IF NOT EXISTS price_clv DOUBLE PRECISION;
ALTER TABLE bets ADD COLUMN IF NOT EXISTS clv_at TIMESTAMP;

-- Consensus record: best_odds vs the closing fair line
ALTER TABLE consensus_picks ADD COLUMN IF NOT EXISTS closing_fair_prob DOUBLE PRECISION;
ALTER TABLE consensus_picks ADD COLUMN IF NOT EXISTS clv DOUBLE PRECISION;
ALTER TABLE consensus_picks ADD COLUMN IF NOT EXISTS clv_at TIMESTAMP;

-- The capture job's work queue: bets not yet evaluated
CREATE INDEX IF NOT EXISTS idx_bets_clv_pending ON bets(game_id) WHERE clv_at IS NULL;
