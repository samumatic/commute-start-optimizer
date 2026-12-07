# Read-only API

A small JSON API for scripts and assistants. It only reads: the one thing it writes is a token's use (its last-used time and a count per day).

## Access

Create a token on your **Profile → API tokens**. It starts with `cso_`, is shown once, is stored only as a SHA-256 hash and can be revoked there. A token belongs to its account and sees only that account's commutes and samples, admins included. Send it as a bearer token:

```sh
curl -H "Authorization: Bearer $TOKEN" https://commute.example.com/api/v1/status
```

Without an `Authorization` header, a signed-in browser session works too. A wrong token gets `401`. Responses are sent with `Cache-Control: no-store`; errors are JSON: `{"error": "…"}`.

## Endpoints

| Endpoint | Returns |
| --- | --- |
| `GET /api/v1/status` | Settings without secrets (time zone, step, schedule, daily caps), providers with a key, commutes, sample counts per commute/provider/kind, request use of the last 14 days, the last 5 errors |
| `GET /api/v1/report?commute=ID&provider=tomtom` | The numbers behind a commute's report: per-weekday slot stats and best departure, months, seasons, latest prediction. Durations in minutes. Drives on public holidays (German states, at either end of the route) are left out; `holiday_samples` counts them. `commute` defaults to the first commute, `provider` to the one the page shows |
| `GET /api/v1/query?sql=SELECT…` or `POST /api/v1/query` with the SQL as body | Rows of one read-only `SELECT` |

## Query endpoint

```sh
curl -H "Authorization: Bearer $TOKEN" --data 'SELECT provider, COUNT(*) FROM samples GROUP BY 1' \
  https://commute.example.com/api/v1/query
```

- Readable tables: `samples`, `commutes`, `commute_days` (per-weekday times), `roadworks`, `roadwork_routes` (which roadwork lies on which commute), `slowdowns` (slow stretches TomTom reported per sample), `api_calls` (also listed as `query_tables` in `/status`). Each name is a view of your own rows: `samples` holds the samples of your commutes only. Roadworks and request counts are the same for everyone.
- Limits: query up to 64 KiB, result up to 10 000 rows, 15 s run time (`504` when exceeded).
- Guard: queries run on a separate read-only SQLite connection (`mode=ro`, `query_only`) with an authorizer that allows only `SELECT` (functions and CTEs included), and reads of the database's tables only through those per-account views. Writes, `PRAGMA`, `ATTACH`, `main.samples` and other tables are refused with `400`.

## What the API cannot see

Other people's commutes and samples, accounts, sessions, API tokens and settings, so no API keys or passwords. Your own commutes are visible, including their addresses and coordinates: treat a token like read access to your commute data.
