# Commute start optimizer

Find the best time to leave for the drives you make every week.

![The report: when to leave to arrive on time, drive time by departure time, heatmap](docs/screenshot.jpg)

**Why it exists.** Map apps show how long a drive takes right now, or a vague range for one chosen time. They don't show how the drive time changes across the morning, which weekday is quickest, or whether your route got slower this month.

**What it does.** Every few minutes inside your departure windows, it asks a traffic service (TomTom or Google) how long your drive takes, and keeps the history. The report shows the best departure per weekday, drive time by departure time, monthly and seasonal trends, and the Autobahn roadworks on your route: when they start and end, how much they slow you down (from TomTom), on a map.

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

2. Open `http://localhost:8080` and create your account. The first account is the admin.
3. Follow the short setup. It explains how to get a free API key, checks the key, then asks for your addresses.

Everything you enter stays in the SQLite file on the `/data` volume.

Several people can share one instance: each has their own commutes, report and API tokens. The admin adds accounts on the Users page, or opens sign-up (off by default); single sign-on (OIDC) creates an account for each allowed person at their first sign-in.

![Roadworks: the routes on a map, the roadworks on them with the delay they cause](docs/roadworks.jpg)

To look around before you have a key, fill an empty database with made-up data and sign in as `admin` / `demo-password`:

```sh
docker compose run --rm commute demo
```

The screenshots show that demo data.

On a phone, add the page to your home screen to use it like an app.

More docs can be found in [docs/](docs/).
