# commute-start-optimizer

Find the departure time that minimizes time in the car for a regular commute, and spot trends on the route (new slowdowns, new roadworks).

> Status: **v0, collecting data.** Go service + SQLite + HTML report.

## Run it

One container: a per-minute scheduler that collects travel times, plus a web report on port 8080.

```sh
docker compose up -d   # uses ghcr.io/samumatic/commute-start-optimizer:latest
open http://localhost:8080/settings
```

No environment variables needed. On first start `/settings` sends you to `/register` to create the one admin account (bcrypt-hashed); after that it's a normal sign-in form (`/login`).
Everything is configured on the settings page: home and work address with search-as-you-type (TomTom Search API, else Google Geocoding API), weekdays, departure windows, step, target arrival, time zone, API keys, daily caps, roadworks options, and optional single sign-on.
An address that no provider can find is rejected; a picked suggestion is stored as exact coordinates. "Test route now" runs one live home → work query per provider.
Saved values live in the `settings` table and apply without a restart. Until addresses and a key are saved, the scheduler idles.

Single sign-on (optional): any OpenID Connect provider (issuer URL, client ID/secret, allow list of emails, user names or groups). The page shows the redirect URI to register at the provider. Uses `coreos/go-oidc` + `golang.org/x/oauth2` (state, nonce, PKCE); sessions via `alexedwards/scs` in SQLite; cross-origin form posts are refused (`http.CrossOriginProtection`). The local account keeps working.

The whole app needs a sign-in, report and CSV included; sessions slide for 30 days, so you rarely sign in again. A "Public report" switch on the settings page (off by default) opens the report and CSV to anyone who can reach the app; settings always need a sign-in. `/healthz` is always open. The image contains no addresses or keys; what you save sits in the SQLite file on the data volume.

Only infrastructure env vars exist, both optional and already set in the image: `COMMUTE_DB` (`/data/commute.db`) and `COMMUTE_LISTEN` (`:8080`).

What it does on each configured weekday (default Mon–Fri, `Europe/Berlin`):

| Job | When | Stored as |
|---|---|---|
| Live sample, both directions | every step (10 min) inside the morning window (to work) and evening window (home) | `kind=observed` |
| Predicted curve for the same day | 03:00 by default, all remaining slots, with future departure time | `kind=predicted` |
| Roadworks sweep (Autobahn API, no key) | 04:00 by default; keeps items within 500 m (default) of any route queried in the last 14 days | `roadworks` table |

Every API response is stored verbatim (`samples.raw`) in SQLite at `/data/commute.db` (mount a volume), so any later analysis can be done from the raw data.
API calls are counted per provider per day and stop at `GOOGLE_DAILY_CAP` (150) / `TOMTOM_DAILY_CAP` (600).
With both keys set, both providers are queried for every slot; the report defaults to Google and can switch with `?provider=tomtom`.

Report (`/`): best departure per weekday and direction (morning: only departures whose p90 drive still arrives by the target arrival time), median drive time vs departure time per weekday, the latest provider prediction, mean per month, per season (winter/spring/summer/autumn), and roadworks near the route (new in the last 7 days are flagged). `/samples.csv` exports all samples.

Look: the [SakaniUI](https://www.sakaniui.com/) dashboard style (sidebar, stat cards, tables, light/dark), rebuilt as Go templates with no npm or JavaScript build. Sakani's design tokens and the Geist font are vendored in `internal/report/static/` (licenses in `LICENSES.md` there); charts and the heatmap are drawn server-side as SVG/HTML.

![Commute report: stat cards, drive time by departure, heatmap (demo data)](docs/screenshot.jpg)

Manual runs: `docker compose run --rm commute sample|predict|roadworks`.

Configuration: settings page; defaults in [`internal/config/config.go`](internal/config/config.go).

Development: `go test ./...`. CI runs gofmt/vet/tests on PRs and pushes a multi-arch image to GHCR on `main` (`latest`, `sha-…`) and on `v*` tags.

Not built yet: per-segment slowdown detection (needs Google `TRAFFIC_ON_POLYLINE`, which may be a pricier SKU) and alerts/notifications.

