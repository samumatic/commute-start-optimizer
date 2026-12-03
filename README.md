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

A token-protected JSON API for scripts and assistants (status, report numbers, read-only SQL): see [docs/api.md](docs/api.md).
