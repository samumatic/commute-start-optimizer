# Commute start optimizer

Find the best time to leave for the drives you make every week.

![The report: best departure per weekday, drive time by departure time, heatmap](docs/screenshot.jpg)

**Why it exists.** Map apps show how long a drive takes right now, or a vague range for one chosen time. They don't show how the drive time changes across the morning, which weekday is quickest, or whether your route got slower this month.

**What it does.** Every few minutes inside your departure windows, it asks a traffic service (TomTom or Google) how long your drive takes, and keeps the history. The report shows the best departure per weekday, drive time by departure time, monthly and seasonal trends, and Autobahn roadworks near your route.

## Set up

1. Start it with Docker:

   ```yaml
   services:
     commute:
       image: ghcr.io/samumatic/commute-start-optimizer:latest
       restart: unless-stopped
       ports:
         - "8080:8080"
       volumes:
         - commute-data:/data
   volumes:
     commute-data:
   ```

2. Open `http://localhost:8080` and create your account.
3. Follow the short setup. It explains how to get a free API key, checks the key, then asks for your addresses.

Everything you enter stays in the SQLite file on the `/data` volume.

## Read-only API

For scripts and assistants. Create a token under **Settings → API tokens** (shown once, stored only as a hash, revocable), then send it as a bearer token:

```sh
curl -H "Authorization: Bearer $TOKEN" https://commute.example.com/api/v1/status
```

| Endpoint | Returns |
| --- | --- |
| `GET /api/v1/status` | Settings without secrets, commutes, sample counts per commute/provider/kind, recent request use and errors |
| `GET /api/v1/report?commute=ID&provider=tomtom` | The numbers behind a commute's report: per-weekday slot stats, best departure, months, seasons, latest prediction (minutes) |
| `GET /api/v1/query?sql=SELECT…` or `POST /api/v1/query` with the SQL as body | Any read-only `SELECT` on `samples`, `commutes`, `roadworks`, `api_calls` (max 10 000 rows, 15 s) |

Queries run on a separate read-only connection with an SQLite authorizer: writes, `PRAGMA`, `ATTACH` and reads of accounts, sessions, tokens and settings (API keys) are refused.
