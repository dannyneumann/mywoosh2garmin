# MyWhoosh2Garmin

A small container that syncs your [MyWhoosh](https://www.mywhoosh.com/) indoor cycling activities to [Garmin Connect](https://connect.garmin.com/) automatically, with full Training Effect, VO2max and performance stats support. A web dashboard shows what was synced when, and any errors.

It runs anywhere Docker runs (`linux/amd64` and `linux/arm64`): Docker Desktop on a Mac, a NAS or a home server. It doesn't need to run on the same machine as MyWhoosh, because it downloads activities directly from your MyWhoosh account.

## Why?

MyWhoosh exports FIT files, but they have issues that prevent Garmin from fully processing them:

- **Missing averages**: average power, heart rate and cadence are not set in the session data
- **Bogus temperature**: every record contains a fake temperature reading
- **Unknown device**: Garmin ignores Training Effect and VO2max from unknown manufacturers

MyWhoosh2Garmin fixes all of this automatically:

| Problem | Fix |
|---|---|
| Missing avg power / HR / cadence | Calculated from ride records |
| Fake temperature data | Stripped from all records |
| MyWhoosh device identity | Spoofed to Garmin Fenix 6S Pro |

The result: your indoor rides show up on Garmin Connect just like a native Garmin recording, complete with **Training Effect**, **VO2max updates**, **Training Load** and **Training Status**.

## Quick start

```bash
mkdir mywhoosh2garmin && cd mywhoosh2garmin
curl -O https://raw.githubusercontent.com/dannyneumann/mywoosh2garmin/main/docker-compose.yml
echo "WEB_TOKEN=$(openssl rand -hex 24)" > .env
docker compose up -d
```

1. Open <http://localhost:8080>. Your browser asks for a login: any user name, and the `WEB_TOKEN` from `.env` as the password.
2. Log in to **MyWhoosh** and **Garmin Connect** in the two cards.
3. Done. The first sync starts right away (or click **Jetzt syncen**). Further syncs follow every `SYNC_INTERVAL` (30 minutes by default).

Or without Compose:

```bash
docker run -d --name mywhoosh2garmin --restart unless-stopped \
  -p 127.0.0.1:8080:8080 -e WEB_TOKEN=change-me \
  -v mywhoosh2garmin-data:/data \
  ghcr.io/dannyneumann/mywhoosh2garmin:latest
```

## What a sync run does

Every run looks at the activities of the last `SYNC_DAYS` days. For each one that was not synced yet, it:

1. Downloads the FIT file from MyWhoosh
2. Fixes averages, strips temperature and spoofs the device identity
3. Uploads it to Garmin Connect
4. Marks it as synced, so it is never uploaded twice (also after a restart)

If Garmin already has the activity, it is marked as a duplicate, not as an error. If one activity fails, the others still sync, and the failed one is retried in the next run.

## Tokens instead of passwords

MyWhoosh offers no personal access tokens. Garmin's personal API keys (since 2026) are read-only, so they cannot upload activities. The server uses the session tokens you get from logging in once instead. That login runs in the web UI, or through environment variables on first start.

- **Garmin**: if your account uses two-factor authentication, the Garmin card asks for the code after the password. The OAuth1 token lasts about a year and renews the short-lived access token by itself, without a password.
- **MyWhoosh**: on the first login, MyWhoosh may answer "confirm this device" and send you an e-mail. Open the link in it, then click **Verbinden** again. The server keeps its device ID in `/data`, so this happens only once. If MyWhoosh rejects the token later, the server logs in again with `MYWHOOSH_EMAIL`/`MYWHOOSH_PASSWORD` if they are set. Otherwise the dashboard shows "Login erforderlich".

Only the tokens are stored, in the `/data` volume (mode 0600). Passwords are never written to disk or to the log.

## Configuration

| Variable | Default | Purpose |
|---|---|---|
| `WEB_TOKEN` | *(none)* | Protects the dashboard and API (Basic auth with any user name, or `Authorization: Bearer <token>`). Without it, the UI is open and the server logs a warning. |
| `SYNC_INTERVAL` | `30m` | Time between sync runs (Go duration, minimum `5m`) |
| `SYNC_DAYS` | `10` | Only activities from the last N days are synced |
| `DATA_DIR` | `/data` | Tokens, `synced.json`, `history.json` |
| `LISTEN_ADDR` | `:8080` | Address of the web UI and API |
| `TZ` | `UTC` | Time zone for log timestamps |
| `MYWHOOSH_EMAIL`, `MYWHOOSH_PASSWORD` | *(none)* | Optional: first login and automatic re-login |
| `GARMIN_EMAIL`, `GARMIN_PASSWORD` | *(none)* | Optional: first login when no Garmin token exists |

Every variable can also be read from a file through `<NAME>_FILE`, for example `GARMIN_PASSWORD_FILE=/run/secrets/garmin_password` for Docker secrets.

## API

| Endpoint | Description |
|---|---|
| `GET /healthz` | Liveness check, no auth (used by the container `HEALTHCHECK`) |
| `GET /api/status` | Connection status, last and next run |
| `GET /api/history` | Sync history, newest first (at most 500 entries) |
| `POST /api/sync` | Start a run now (`409` while one is running) |

```bash
curl -H "Authorization: Bearer $WEB_TOKEN" http://localhost:8080/api/status
```

## Images

GitHub Actions builds the image on every push and publishes it to GHCR:

| Tag | Built from |
|---|---|
| `:edge`, `:sha-<commit>` | `main` |
| `:X.Y.Z`, `:X.Y`, `:latest` | `vX.Y.Z` tags |

New GHCR packages are private by default. Make the package public in its settings, or `docker login ghcr.io` before pulling.

## Limitations

- Garmin can block SSO logins from data-center IPs. Do the first login from your home network.
- MyWhoosh and Garmin Connect APIs are unofficial and can change. Errors show up in the dashboard history and in `docker logs`.

<details>
<summary>Coming from the old desktop version</summary>

Earlier versions were a desktop app that stored its data in `~/.mywhoosh2garmin/`. The server reads the same files, so you can copy them into the volume and nothing is uploaded twice. The files must belong to the container user (UID 65532), so copy them as a tar stream with that owner:

```bash
# macOS (bsdtar)
tar -C ~/.mywhoosh2garmin --no-xattrs --uid 65532 --gid 65532 -cf - . \
  | docker compose cp - mywhoosh2garmin:/data/
# Linux (GNU tar)
tar -C ~/.mywhoosh2garmin --numeric-owner --owner=65532 --group=65532 -cf - . \
  | docker compose cp - mywhoosh2garmin:/data/

docker compose restart
```

A plain `docker compose cp` keeps your own UID. The server then cannot read the files, and it stops with a clear error instead of starting over.

</details>

## Development

Requires Go 1.24+. No CGO.

```bash
go run .                  # server on :8080 (set DATA_DIR to a local folder)
docker build -t mywhoosh2garmin .
go test ./...             # all tests, incl. a headless-Chrome test of the dashboard (skipped without Chrome)
scripts/coverage.sh 90    # race detector + coverage gate, as in CI
```

The MyWhoosh and Garmin clients, the sync service and the web server are tested against local fake APIs (`internal/fakeapi`), so no real accounts are needed. CI fails below 90 % statement coverage.

| Path | Content |
|---|---|
| `*.go`, `web/` | Server: configuration, scheduler, HTTP API, embedded dashboard |
| `internal/syncer` | Sync run, sessions/tokens, `synced.json`, history |
| `internal/fitfix` | FIT repair (averages, temperature, device identity) |
| `mywhoosh`, `garmin` | API clients |
| `openspec/` | Specs and change proposals ([OpenSpec](https://github.com/Fission-AI/OpenSpec)) |

## How it works

```
  ┌─────────────────────┐
  │  MyWhoosh Web API   │
  │  Login + List       │
  │  Download FIT file  │
  └─────────┬───────────┘
            │
            ▼
  ┌─────────────────────┐
  │  Decode FIT (V2)    │
  │  Fix session avgs   │
  │  Strip temperature  │
  │  Spoof → Fenix 6S   │
  │  Encode FIT (V2)    │
  └─────────┬───────────┘
            │
            ▼
  ┌─────────────────────┐
  │  Garmin SSO Login   │
  │  OAuth1 → OAuth2    │
  │  Upload FIT file    │
  └─────────┬───────────┘
            │
            ▼
     Garmin Connect
  (Training Effect ✓)
  (VO2max ✓)
  (Training Load ✓)
```

## Credits

- [garth](https://github.com/matin/garth) by matin: Garmin SSO authentication reference
- [muktihari/fit](https://github.com/muktihari/fit): FIT SDK for Go

## License

GPLv3, see [LICENSE](LICENSE).
