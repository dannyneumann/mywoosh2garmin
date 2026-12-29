# Design

## Context

- `main.go` (Paket `main`) vermischt Fyne-GUI und Sync-Ablauf. Download, Fix und Upload sind dort zweimal ausprogrammiert (Einzel-Upload und „Upload All“).
- `fitfix.go` liegt ebenfalls in `main` und enthält neben `fixFitFile` noch Altlasten aus der Zeit, als die FIT-Dateien auf der Platte gesucht wurden (`findMyWhooshDir`, `findUnsyncedFitFiles`, `markSynced` …).
- `garmin/` und `mywhoosh/` sind bereits GUI-frei und ohne CGO baubar. Beide speichern Tokens in einem übergebenen Verzeichnis.
- Fyne braucht CGO und OpenGL. Jedes Binary, das `main.go` einbindet, ist deshalb nicht statisch baubar und läuft nicht in einem minimalen Container.
- Motivation: siehe proposal.md.

## Goals / Non-Goals

**Goals:**
- Ein statisches Server-Binary (`CGO_ENABLED=0`) für linux/amd64 und linux/arm64.
- Eine einzige Implementierung des Sync-Ablaufs; die Desktop-GUI entfällt (siehe proposal.md).
- Web-UI ohne Node-Build und ohne Frontend-Framework.

**Non-Goals:**
- Mehrere Konten, Benutzerverwaltung, TLS-Terminierung im Dienst (das macht ein Reverse Proxy).
- Benachrichtigungen (Mail, Push) bei Fehlern.

## Decisions

### Paketschnitt
- `internal/fitfix`: `Fix(in io.Reader, out io.Writer) (Stats, error)` plus eine Log-Funktion. Arbeitet auf Streams statt auf Pfaden, damit keine Temp-Dateien nötig sind. Die Altlasten zur Dateisuche fallen weg; die GUI nutzt sie nicht mehr.
- `internal/syncer`: Typ `Syncer` mit `RunOnce(ctx) RunResult`, gesteuert über Interfaces `ActivitySource` (List, Download) und `Uploader` (Upload). Dazu `Store` für `synced.json` und `History` für `history.json`. Die Interfaces erlauben Unit-Tests ohne Netz.
- Server im Hauptverzeichnis (Paket `main`, zunächst unter `cmd/server`): Konfiguration aus der Umgebung, Scheduler, HTTP-Server, eingebettete Assets (`embed`).
- `garmin.Client.UploadFIT` bekommt eine Variante `UploadFITBytes(name string, data []byte)`, damit Upload ohne Temp-Datei geht. Die Pfad-Variante bleibt als dünner Wrapper.

Alternative: Server als Flag `--headless` im bestehenden GUI-Binary. Verworfen, weil das Binary dann weiter Fyne und CGO linkt. Später entschieden: Die GUI entfällt ganz, das Repo enthält nur noch den Server.

### Scheduler
Eine Goroutine mit `time.Timer`. Ein Kanal `trigger` nimmt manuelle Auslöser an. Ein `atomic.Bool running` verhindert parallele Läufe; ein manueller Auslöser während eines Laufs liefert sofort „läuft bereits“ (HTTP 409), statt sich einzureihen. Nach jedem Lauf wird `next = now + interval` gesetzt. Untergrenze 5 Minuten, damit MyWhoosh und Garmin nicht gehämmert werden.

### Persistenz
JSON-Dateien im Datenverzeichnis, geschrieben atomar (Temp-Datei + `rename`), Rechte 0600. Kein SQLite: geringe Datenmenge, kein CGO, und das Format bleibt kompatibel zur GUI. `history.json` ist ein Ring aus höchstens 500 Einträgen.

### Authentifizierung („PAT“)
MyWhoosh und Garmin bieten keine Personal Access Tokens an. Die gespeicherten Session-Tokens übernehmen diese Rolle:
- Garmin: OAuth1-Token (~1 Jahr) plus OAuth2-Token (kurzlebig, wird per OAuth1 erneuert). Diesen Mechanismus gibt es in `garmin/` bereits.
- MyWhoosh: Access-Token aus dem Login. Die Laufzeit ist nicht dokumentiert. Wird es abgelehnt (HTTP 401/403 beim Listen), folgt ein Re-Login, wenn Zugangsdaten per Umgebung da sind, sonst der Status „Login erforderlich“.
- Secrets können als `*_FILE` übergeben werden (Docker/Compose Secrets), damit Passwörter nicht in `docker inspect` auftauchen.

### Web-UI
Eine statische `index.html` mit Vanilla-JS und CSS, eingebettet per `embed`. Sie pollt alle 5 Sekunden `/api/status` und `/api/history`. Login und Logout laufen über `POST /api/login/{mywhoosh|garmin}` und `POST /api/logout/{…}` mit JSON-Body. Schutz: optionales `WEB_TOKEN` per Basic Auth (Browser fragt nativ) oder Bearer. Gegen CSRF: schreibende Anfragen mit fremdem `Origin` bekommen 403, und schreibende Endpunkte akzeptieren nur `application/json` (kein einfaches HTML-Formular von fremden Seiten). Der Token-Vergleich läuft über `crypto/subtle.ConstantTimeCompare`.

### Container
Multi-Stage-Build: `golang:1.24` baut mit `CGO_ENABLED=0 -trimpath -ldflags "-s -w"`. Runtime-Image: `gcr.io/distroless/static-debian12:nonroot` (CA-Zertifikate und tzdata enthalten, User 65532). Der Healthcheck läuft über das Binary selbst (`/server healthcheck`), weil distroless kein `curl` hat. Das Volume `/data` gehört 65532. Image-Build: eigener Workflow `docker.yml` mit `docker/build-push-action`, Plattformen `linux/amd64,linux/arm64`, Ziel `ghcr.io/<owner>/mywhoosh2garmin`. Tests laufen bei jedem Push und PR; `main` veröffentlicht `:edge`, `v*`-Tags `:X.Y.Z` und `:latest`.

### Homelab-Betrieb
Deployment-Repo `homelab/mywoosh2garmin` (Gitea), angelegt mit dem ci-common-Template für externe Compose-Apps: Caddy unter `mywoosh2garmin.int.dcld.dev`, Secrets (`WEB_TOKEN` …) aus Dopbase über `.env.runtime`. Das Image ist auf eine Version gepinnt wie bei den übrigen Fremd-Images im Homelab. Ein Update heißt: Tag anheben und pushen, dann deployt Gitea. Keine Promotion-PRs von GitHub nach Gitea, weil der Build auf GitHub läuft und Gitea intern ist.

### Konfiguration
| Variable | Standard | Zweck |
|---|---|---|
| `DATA_DIR` | `/data` | Tokens, synced.json, history.json |
| `LISTEN_ADDR` | `:8080` | Web-UI/API |
| `SYNC_INTERVAL` | `30m` | Abstand der Läufe (min. 5m) |
| `SYNC_DAYS` | `10` | Zeitfenster |
| `WEB_TOKEN` / `_FILE` | – | Zugriffsschutz |
| `MYWHOOSH_EMAIL`, `MYWHOOSH_PASSWORD` / `_FILE` | – | optionaler Erst- und Re-Login |
| `GARMIN_EMAIL`, `GARMIN_PASSWORD` / `_FILE` | – | optionaler Erst-Login |
| `TZ` | `UTC` | Anzeige der Zeiten im Log |

### Tests
Die API-Clients testen gegen lokale `httptest`-Fakes; die Endpunkte sind dafür über `SetEndpoints` umstellbar. `internal/fakeapi` spielt MyWhoosh und Garmin gemeinsam für Integrationstests von `Sessions`, `Syncer` und `run()`. Das Dashboard läuft in einem Headless-Chrome-Test (`chromedp`, nur Test-Abhängigkeit, auf Go 1.24 gepinnt). CI erzwingt ≥ 90 % Abdeckung für das ganze Repo (ohne `internal/fakeapi`).

## Risks / Trade-offs

- [Inoffizielle APIs von MyWhoosh und Garmin können sich jederzeit ändern] → Fehler landen sichtbar im Verlauf und im Log. Ein Lauf bricht nie den Prozess ab.
- [Garmin-SSO kann Logins aus Rechenzentrums-IPs blocken oder Captchas verlangen] → Login über die Web-UI vom eigenen Netz aus. Alternativ die Tokens aus der GUI ins Volume kopieren.
- [Garmin-MFA] → Der Login hält die SSO-Sitzung (Cookies, CSRF) bis zu 10 Minuten im Speicher und schließt sie mit dem Code über `/sso/verifyMFA/loginEnterMfaCode` ab (wie garth). Ein Neustart in dieser Zeit verwirft die Anmeldung.
- [Garmin Personal API] → Seit 10/2026 gibt es persönliche API-Schlüssel, sie erlauben aber nur Lesen. Hochladen geht weiter nur über den Connect-Upload mit SSO-Tokens.
- [Web-UI ohne `WEB_TOKEN` im LAN offen] → Warnung beim Start, README empfiehlt `WEB_TOKEN`, Compose-Beispiel bindet standardmäßig an `127.0.0.1`.
- [Das gespoofte Geräteprofil gilt weiter] → unverändert gegenüber der GUI, kein neues Risiko.

## Migration Plan

- Die GUI ändert ihr Verhalten nicht. Für den Umzug in Docker kopiert man `~/.mywhoosh2garmin/*` ins Volume. Die Tokens und `synced.json` werden übernommen, es gibt keine Doppel-Uploads.
- Rollback: Container stoppen. Die GUI funktioniert weiter mit ihrem eigenen Verzeichnis.
