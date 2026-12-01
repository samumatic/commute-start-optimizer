# commute-start-optimizer

Find the departure time that minimizes time in the car for a regular commute, and spot trends on the route (new slowdowns, new roadworks).

> Status: **v0, collecting data.** Go service + SQLite + HTML report.

## Run it

One container: a per-minute scheduler that collects travel times, plus a web report on port 8080.

```sh
cp .env.example .env   # fill in addresses + at least one API key; never commit .env
docker compose up -d   # uses ghcr.io/samumatic/commute-start-optimizer:latest
open http://localhost:8080
```

The image contains no addresses or keys.

What it does on each configured weekday (default Mon–Fri, `Europe/Berlin`):

| Job | When | Stored as |
|---|---|---|
| Live sample, both directions | every `COMMUTE_STEP` (10 min) inside `COMMUTE_MORNING` (to work) and `COMMUTE_EVENING` (home) | `kind=observed` |
| Predicted curve for the same day | `COMMUTE_PREDICT_AT` (03:00), all remaining slots, with future departure time | `kind=predicted` |
| Roadworks sweep (Autobahn API, no key) | `COMMUTE_ROADWORKS_AT` (04:00); keeps items within `ROADWORKS_RADIUS_M` (500 m) of any route queried in the last 14 days | `roadworks` table |

Every API response is stored verbatim (`samples.raw`) in SQLite at `/data/commute.db` (mount a volume), so any later analysis can be done from the raw data.
API calls are counted per provider per day and stop at `GOOGLE_DAILY_CAP` (150) / `TOMTOM_DAILY_CAP` (600).
With both keys set, both providers are queried for every slot; the report defaults to Google and can switch with `?provider=tomtom`.

Report (`/`): best departure per weekday and direction (morning: only departures whose p90 drive still arrives by `COMMUTE_TARGET_ARRIVAL`), median drive time vs departure time per weekday, the latest provider prediction, mean per month, per season (winter/spring/summer/autumn), and roadworks near the route (new in the last 7 days are flagged). `/samples.csv` exports all samples.

Manual runs: `docker compose run --rm commute sample|predict|roadworks`.

Configuration: see [`.env.example`](.env.example) and [`internal/config/config.go`](internal/config/config.go) (also `AUTOBAHN_ROADS`, `COMMUTE_LISTEN`, `COMMUTE_DB`).

Development: `go test ./...`. CI runs gofmt/vet/tests on PRs and pushes a multi-arch image to GHCR on `main` (`latest`, `sha-…`) and on `v*` tags.

Not built yet: per-segment slowdown detection (needs Google `TRAFFIC_ON_POLYLINE`, which may be a pricier SKU) and alerts/notifications.

