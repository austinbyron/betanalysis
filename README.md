# betanalysis

Sports betting odds analysis and paper trading. Collects odds from
[The Odds API](https://the-odds-api.com/), stores line history in PostgreSQL,
recommends positive-EV moneyline bets, sizes stakes with fractional Kelly, and
tracks results in a paper portfolio.

**Paper trading only.** No real money is ever placed.

## How it works

- **Collection** stores games and append-only odds snapshots (line history is
  preserved for backtesting).
- **Team records** are built from final scores in the `team_stats` table, so
  everything the strategies learn survives restarts. Finals come from The Odds
  API scores endpoint by default, or from ESPN's free scoreboard with
  `scores.source: espn` (see Notes).
- **Estimators** (`thompson`, `epsilon_greedy`, `historical`) turn team
  records into win probabilities. The selector blends them with the de-vigged
  market probability (`analysis.market_weight`, default 0.7) before computing
  EV — raw win rates alone will hallucinate edges against sharp lines.
- **MLB pitcher adjustment**: when `baseball_mlb` is configured, probable
  starters from MLB's free StatsAPI adjust the model probability before the
  market blend — regressed FIP vs league average, ~0.07 win probability per
  run/9 of starter quality. Lookup failures pass through unadjusted, and
  backtests stay records-only (no historical pitcher store).
- **Basketball adjusters** (opt-in per contender): `rest` penalizes the side
  on the second night of a back-to-back (`analysis.rest_shift`, default 0.03
  per back-to-back differential, from the stored schedule); `injuries` shifts
  away from the side missing more of its rotation, from ESPN's public
  injuries + season-stats JSON (importance = minutes/points share x games
  played, `analysis.injury_shift` default 0.3; games within 36h only). Both
  fail open.
- **Staking** is fractional Kelly (default half-Kelly), capped at 5% of
  bankroll. If Kelly says the edge is too small for the minimum stake, the bet
  is skipped. `trading.max_cycle_exposure` (per-model override allowed) caps
  what one contender may newly stake per trading cycle as a fraction of its
  balance; bets are placed highest-EV first, so the cap keeps the best.
- **Market-weight calibration**: `fit-market-weight --contender NAME` replays
  settled games (read-only DB session) and prints log loss / Brier of the
  blended probability for market_weight 0.50..1.00, plus the best weight's
  edge over the current one with a standard error.
- **Backtesting** replays stored finished games chronologically using only
  pre-kickoff odds snapshots and the records known at the time — no lookahead.
- **Closing line value**: once a game starts, every bet and consensus pick
  is scored against the market's closing line — the median, across books,
  of each book's de-vigged last pre-commence moneyline (books quoted within
  12h of the freshest). `clv = odds * closing_fair_prob - 1`: positive means
  the bet was +EV against where the market settled, a skill signal that
  converges in weeks where win/loss needs months. `price_clv` compares with
  the same book's close. The daemon captures it hourly; `betanalysis
  clv-backfill` fills history (`--recompute` after a definition change).
  Longshots (odds 4+) read optimistic: multiplicative de-vig overstates
  their fair probability.
- **Dashboard** (`server.port`, default 8090): portfolio tiles, live model
  recommendations with suggested Kelly stakes, open positions, results, and a
  bankroll curve. Served by the daemon; on the homelab it's
  `http://betanalysis.homelab`.

## Quickstart

```bash
cp .env.example .env      # add your ODDS_API_KEY
docker compose up -d      # postgres (migrations auto-applied) + daemon
```

Or run pieces by hand against a local Postgres:

```bash
go build -o bin/betanalysis ./cmd/cli

bin/betanalysis collect --all      # fetch games + odds
bin/betanalysis scores             # fetch finals, update team records
bin/betanalysis sim                # one paper trading cycle
bin/betanalysis settle             # settle finished bets
bin/betanalysis report             # portfolio status
bin/betanalysis backtest --model historical --days 90
bin/betanalysis fit-market-weight --contender elo-nfl
```

The daemon (`./cmd/daemon`) runs everything on schedules: odds collection
during game windows, hourly scores/team-stats updates, 30-minute trading
cycles, hourly settlement.

## Configuration

Defaults live in `internal/config/config.go`. Override via `config.yaml`
(searched in `.`, `~/.betanalysis`, `/etc/betanalysis`) or `BETANALYSIS_*`
environment variables — see `.env.example`. Only `ODDS_API_KEY` is required.

## Pi deployment

`./deploy.sh` cross-compiles arm64 binaries and ships them (plus migrations,
config, and `.env`) to the Pi, then restarts `betanalysis.service`. First-time
setup is `sudo bash ~/betanalysis/bootstrap-pi.sh` on the Pi — installs
PostgreSQL with its data directory on the SSD, creates the database, applies
migrations, installs the systemd unit, adds the Caddy route for
`betanalysis.homelab`, and scopes passwordless sudo for future deploys.
`deploy/config.pi.yaml` is the free-tier production config: NFL, NCAAF, NBA
and NCAAB collected once per game day (MLB collection `off` for the winter),
scores from ESPN — about 245 credits/month; its header has the math.

## Season priors

New seasons start every team at 0-0, which the warmup gate answers with
silence. Priors fix that, and they seed themselves: on startup the daemon
finds any configured sport with no recorded games and no priors, pulls last
season's final standings from ESPN's free API, regresses each record 1/3
toward .500, and stores it as ~16 pseudo-games per team. Adding
`americanfootball_nfl` to `sports:` in the fall is the whole job.

The same seeding is available by hand (e.g. to reseed or pick a season):

```bash
bin/betanalysis seed-priors --sport americanfootball_nfl            # ESPN standings
bin/betanalysis seed-priors --sport americanfootball_nfl \
    --file win-totals.json --season-games 17                        # market override
```

The optional `--file` override maps team names (exactly as The Odds API
spells them) to projected wins — see `docs/priors-example.json` — for anyone
who wants sharper Vegas win-total priors; The Odds API itself has no
win-total futures market (checked 2026-07: championship winners only).
Reseeding upserts; the Elo model reads game scores and ignores priors.

## Notes

- A meaningful backtest needs accumulated data: run collection for a few
  weeks first. Odds snapshots only exist from the moment you start collecting.
- The Odds API free tier is 500 requests/month — the default schedules are
  sized for a paid tier; trim `sports` or the cron windows in
  `internal/scheduler/scheduler.go` if you're on the free tier. The dashboard
  footer shows credits remaining as of the last API call. `odds_api.quota_floor`
  (default 25) pauses collection once remaining credits drop below it — one
  probe per day checks for the monthly reset — and posts a single Discord
  alert per dip when `BETANALYSIS_DISCORD_WEBHOOK` is set.
- `books.enabled` polls Bovada and DraftKings directly (free, hourly by
  default) and attaches their moneyline/spread/total snapshots to games The
  Odds API already collected, so intraday line movement doesn't need a paid
  tier. Both are unofficial endpoints and fail open when they change;
  `game_odds.source` records where each snapshot came from.
- `scores.source: espn` reads finals from ESPN's free scoreboard instead of
  the Odds API scores endpoint (2 credits per sport per run), matching ESPN
  events to stored games by team names and Eastern date through the shared
  `internal/teams` matcher (aliases, abbreviations, accents, neutral-site
  home/away swaps). It looks back 7 days, so a missed run heals itself, and
  claims each ESPN final once per matchup-day so a reissued Odds API event id
  can't double-count. Unlike the Odds API path it can't store games that were
  never collected with odds. `scores.fallback_odds_api: true` falls back to
  the Odds API for a sport whose ESPN scoreboard can't be read at all.
- `scheduler.collect_crons` accepts `off` to stop collecting an out-of-season
  sport that stays in `sports:` — leaving the entry out instead falls back to
  the default every-15-minutes schedule.
- Basketball priors: ESPN names NBA/NCAAB seasons by the year they end in,
  and those sports usually join mid-season, so auto-seeding adds the current
  season's record so far on top of last season's regressed pseudo-games.
- Each `analysis.models` entry can override `warmup_games` (short seasons)
  and pick `strategy: winner` — back the likely winner whenever the blend
  clears `min_win_prob`, flat-staked — instead of the default EV hunt. The
  Elo model seeds starting ratings from the same standings priors.
- Two market strategies need no team model at all (leave `model_type` and
  `adjusters` unset): `strategy: sniper` bets the single best price whose EV
  against the cross-book consensus (median de-vigged moneyline of at least
  `min_books` fresh books, default 4) reaches `min_edge` (default 0.02),
  Kelly-staked; `strategy: steam` backs the side whose fair probability has
  moved at least `min_move` (default 0.02) since each book's first stored
  snapshot, at the best price whose EV against the latest consensus reaches
  `min_edge` (default 0), staked flat at `stake_fraction`. Books whose
  newest snapshot is more than `fresh_hours` (default 3) behind the newest
  of any book are ignored, so an old stored row is never mistaken for a
  stale live line. Both default `max_odds` to 4.0 and skip edges above 15%
  as data errors. They work for any sport, never warm up, and
  `backtest --contender NAME` replays them snapshot by snapshot.
- While the warmup gate holds a model quiet, its would-be picks are recorded
  as preview bets and settled for score — the dashboard's "Warmup preview"
  shadow record answers whether the gate helped or hurt.

## Development

```bash
go test ./...
go vet ./...
go test -tags e2e ./internal/storage/   # SQL smoke against embedded Postgres
```

Tests cover the betting math (Kelly, EV, devig), the estimators, the selector,
the API client against v4 fixture payloads, the trading engine and settlement
against a fake store, and the backtest replay.
