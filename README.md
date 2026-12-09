<p align="center"><img src="docs/brand/mark.svg" width="72" height="72" alt=""></p>
<h1 align="center">Wannlos</h1>
<p align="center"><b>Wann los?</b> (VAHN-lohs) is German for “when do we leave?”.<br>Wannlos finds the best time to leave for the drives you make every week.</p>
<p align="center">
<a href="https://github.com/samumatic/wannlos/actions/workflows/ci.yml"><img src="https://github.com/samumatic/wannlos/actions/workflows/ci.yml/badge.svg" alt="CI"></a>
<a href="https://github.com/samumatic/wannlos/pkgs/container/wannlos"><img src="https://img.shields.io/badge/image-ghcr.io%2Fsamumatic%2Fwannlos-1f6feb" alt="Image"></a>
<a href="go.mod"><img src="https://img.shields.io/github/go-mod/go-version/samumatic/wannlos" alt="Go"></a>
<a href="LICENSE"><img src="https://img.shields.io/badge/license-AGPL--3.0-d29922" alt="License: AGPL-3.0"></a>
</p>

![The report: when to leave to arrive on time, drive time by departure time, heatmap](docs/screenshot.jpg)

**Why it exists.** Map apps show how long a drive takes right now, or a vague range for one chosen time. They don't show how the drive time changes across the morning, which weekday is quickest, or whether your route got slower this month.

**What it does.** Every few minutes inside your departure windows, it asks a traffic service (TomTom or Google) how long your drive takes, and keeps the history. The report shows the best departure per weekday, drive time by departure time, monthly and seasonal trends, and the Autobahn roadworks on your route: when they start and end, how much they slow you down (from TomTom), on a map.

## Set up

1. Start it with Docker:

   ```yaml
   services:
     wannlos:
       image: ghcr.io/samumatic/wannlos:latest
       restart: unless-stopped
       ports:
         - "8080:8080"
       volumes:
         - wannlos-data:/data
   volumes:
     wannlos-data:
   ```

2. Open `http://localhost:8080` and create your account. The first account is the admin.
3. Follow the short setup. It explains how to get a free API key, checks the key, then asks for your addresses.

Everything you enter stays in the SQLite file on the `/data` volume.

**Trips** are for a drive you make once, like a Sunday trip home or a holiday. Pick one of your commutes, a day up to 60 days ahead and a window. It is forecast when you plan it, again the day before and on the day, then checked live every half hour. Each check uses only the requests your commutes leave free that day.

Several people can share one instance: each has their own commutes, report and API tokens. The admin adds accounts on the Users page, or opens sign-up (off by default); single sign-on (OIDC) creates an account for each allowed person at their first sign-in.

![Roadworks: the routes on a map, the roadworks on them with the delay they cause](docs/roadworks.jpg)

To look around before you have a key, fill an empty database with made-up data and sign in as `admin` / `demo-password`:

```sh
docker compose run --rm wannlos demo
```

The screenshots show that demo data.

On a phone, add the page to your home screen to use it like an app.

More docs can be found in [docs/](docs/).

## AI assistance disclaimer

This project was developed with assistance from AI/LLMs (including Claude Code and related tools), supervised by humans who occasionally knew what they were doing.
