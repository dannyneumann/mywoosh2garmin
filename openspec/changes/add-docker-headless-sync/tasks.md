# Tasks

## 1. FIT-Korrektur als Paket

- [x] 1.1 `fixFitFile` nach `internal/fitfix` verschieben als `Fix(io.Reader, io.Writer) (Stats, error)` mit setzbarer Log-Funktion; ungenutzte Dateisuch-Helfer (`findMyWhooshDir`, `findUnsyncedFitFiles`, `markSynced` …) entfernen. Prüfen: `go vet ./...` ohne Fehler
- [x] 1.2 Bestehende FIT-Tests aus `main_test.go` nach `internal/fitfix` umziehen (Durchschnittswerte, Temperatur, Spoofing). Prüfen: `go test ./internal/fitfix` grün, und `CGO_ENABLED=0 go build ./internal/...` gelingt

## 2. Garmin-Upload ohne Temp-Datei

- [x] 2.1 `garmin.Client.UploadFITBytes(name, data)` ergänzen; `UploadFIT(path)` ruft sie auf; Duplikat als eigener Fehlertyp (`garmin.ErrDuplicate`) statt String-Vergleich. Prüfen: Unit-Test für `parseUploadResult` (Erfolg, Duplikat, Fehler) grün
- [x] 2.2 `fmt.Println` in `garmin/` durch eine setzbare Log-Funktion ersetzen, damit keine unkontrollierten Ausgaben entstehen. Prüfen: `grep -n "fmt.Print" garmin/` findet nichts mehr

## 3. Gemeinsame Sync-Logik

- [x] 3.1 `internal/syncer`: `Store` (synced.json, atomares Schreiben, 0600) und `History` (history.json, Ring mit 500 Einträgen). Prüfen: Tests für Persistenz über Neuladen, Begrenzung auf 500 und Dateirechte
- [x] 3.2 `Syncer.RunOnce(ctx)` über die Interfaces `ActivitySource`/`Uploader`: Zeitfenster, Überspringen gesyncter Aktivitäten, Duplikat → markiert, Fehler je Aktivität isoliert, Lauf-Fehler „Login erforderlich“, Zusammenfassung. Prüfen: tabellengetriebene Tests mit Fakes decken jedes Szenario aus `specs/activity-sync` ab
- [x] 3.3 Session-Verwaltung `internal/syncer/auth.go`: Resume aus `DATA_DIR`, Login aus Umgebung (inkl. `*_FILE`) nur ohne gültiges Token, MyWhoosh-Re-Login bei 401/403, Logout löscht Token-Dateien. Prüfen: Tests mit temporärem Verzeichnis für Resume, Env-Login übersprungen bei vorhandenem Token, Logout
- [x] 3.4 (durch 8.1 überholt) GUI (`main.go`) auf `syncer.SyncActivity` umstellen und die doppelte Upload-Logik entfernen. Prüfen: `go build .` gelingt und Einzel- und Gesamt-Upload rufen denselben Code

## 4. Server-Binary

- [x] 4.1 `cmd/server`: Konfiguration aus der Umgebung mit Validierung (Intervall ≥ 5m, `SYNC_DAYS` ≥ 1), Warnung ohne `WEB_TOKEN`, Subcommand `healthcheck`. Prüfen: Test für Config-Parsing (Standardwerte, ungültige Werte → Fehler)
- [x] 4.2 Scheduler mit Sofortlauf beim Start, Intervall, manuellem Auslöser und Sperre gegen parallele Läufe; sauberes Beenden bei SIGTERM. Prüfen: Test mit kurzem Intervall und blockierendem Fake-Lauf zeigt kein Überlappen und „läuft bereits“
- [x] 4.3 HTTP-API: `/healthz`, `GET /api/status`, `GET /api/history`, `POST /api/sync` (409 bei aktivem Lauf), `POST /api/login/{svc}`, `POST /api/logout/{svc}`; Auth-Middleware (Basic/Bearer, Constant-Time-Vergleich), Origin-Prüfung und Pflicht `application/json` für POST. Prüfen: `httptest`-Tests für 200/401/403/409 und dafür, dass das Passwort in keiner Antwort und keiner Log-Zeile steckt
- [ ] 4.4 Web-UI `web/index.html` (eingebettet, früher `cmd/server/web`): Status-Karten, nächster Lauf, Button „Jetzt syncen“, Verlaufstabelle mit hervorgehobenen Fehlern, Login/Logout-Formulare, Polling alle 5 s, keine externen Ressourcen. Prüfen: Server lokal starten, Seite im Browser laden, Login- und Sync-Ablauf gegen die echten Konten durchspielen
- [x] 4.5 Statischer Build. Prüfen: `CGO_ENABLED=0 go build ./cmd/server` gelingt, und `go list -deps ./cmd/server` enthält kein `fyne.io`

## 5. Container und Release

- [x] 5.1 `Dockerfile` (Multi-Stage, distroless static nonroot, `HEALTHCHECK` über `/server healthcheck`, `VOLUME /data`) und `.dockerignore`. Prüfen: `docker build` lokal gelingt, und der Container meldet in `docker ps` den Status healthy
- [x] 5.2 `docker-compose.yml` mit Volume, Port an `127.0.0.1:8080`, `WEB_TOKEN`, auskommentierten Secrets für die Zugangsdaten. Prüfen: `docker compose up -d`, UI erreichbar, nach `docker compose restart` sind Tokens und Verlauf noch da
- [x] 5.3 Eigener GitHub-Workflow `docker.yml`: Tests bei jedem Push/PR, Multi-Arch-Image (amd64/arm64) nach GHCR, `:edge` bei Push auf `main`, `:X.Y.Z`/`:latest` bei `v*`-Tags; `release.yml` baut weiter nur die GUI-Binaries. Prüfen: `docker buildx build --platform linux/amd64,linux/arm64 .` gelingt lokal und der Workflow validiert ohne Fehler (actionlint oder Probelauf)
- [x] 5.4 README: Abschnitt „Docker / Server“ mit Schnellstart, Variablen-Tabelle, Hinweis „Tokens statt PAT“, Umzug aus der GUI, MFA-Einschränkung. Prüfen: Schnellstart Schritt für Schritt auf einem sauberen Volume durchspielen

- [x] 5.5 Startfehler statt stillem Überschreiben, wenn `synced.json`/`history.json` nicht lesbar oder beschädigt sind (z. B. nach `docker cp` mit falschem Besitzer); README-Umzug mit tar-Stream und UID 65532. Prüfen: Unit-Test für unlesbare/beschädigte Datei und Umzug ins Volume mit erhaltenem Verlauf
- [x] 5.6 Homelab-Deployment-Repo `~/Development/git.dcld.dev/homelab/mywoosh2garmin` per `ci-common/scripts/scaffold_external_compose_app.sh` anlegen und anpassen (gepinntes GHCR-Image, Volume, Env aus Dopbase, `image-pull` vor `prod-rebuild`, README). Prüfen: `docker compose config`, `make -n prod-rebuild` und lokaler Probelauf mit Overlay und `public`-Netz (healthy, 401 ohne Token)

## 7. Vollständige Testabdeckung

- [x] 7.1 MyWhoosh-Client gegen einen lokalen Fake-Server testen: Login (Erfolg, Ablehnung, HTTP-Fehler), Token speichern/wiederherstellen/löschen, Aktivitätsliste mit Paginierung, Zeitfenster, 401/403 → `ErrUnauthorized`, FIT-Download über die vorab signierte URL, Formatierungs-Helfer. Prüfen: `go test -cover ./mywhoosh` ≥ 90 %
- [x] 7.2 Garmin-Client gegen einen lokalen Fake-Server testen: kompletter SSO-Login bis OAuth2, MFA-Abfrage, falsche Zugangsdaten, Token speichern/laden/löschen, Resume mit Refresh, Upload (Erfolg, Duplikat, 401 → Refresh → Wiederholung). Prüfen: `go test -cover ./garmin` ≥ 90 %
- [x] 7.3 Restliche Pfade in `internal/syncer` und `cmd/server` testen, einschließlich `run()` als Integrationstest (echter Port, Login per API gegen Fake-Dienste, Sync-Lauf, sauberes Beenden) und `healthcheck`. Prüfen: `go test -cover` ≥ 90 % für beide Pakete
- [x] 7.4 Web-UI im Headless-Browser testen (Status, Login-Formular, Fehleranzeige, „Jetzt syncen“, Filter „nur Fehler“). Prüfen: Test läuft lokal und in GitHub Actions grün
- [x] 7.5 Coverage-Schwelle in GitHub Actions erzwingen (Gesamt ohne GUI-Paket ≥ 90 %). Prüfen: Workflow schlägt bei Unterschreitung fehl (lokal mit dem Prüfskript nachgestellt)

## 8. Nur noch Container und Web-UI

- [x] 8.1 Desktop-GUI entfernen: `main.go`, `build.sh`, `.github/workflows/release.yml`, `cmd/inspect`, GUI-Screenshot; nur von der GUI genutzte Helfer (`DownloaderFunc`/`UploaderFunc`, `fitfix.LogFn`, `mywhoosh.SetDebugFn`) entfernen; Fyne per `go mod tidy` aus `go.mod`. Prüfen: `grep -r fyne go.mod` leer, `CGO_ENABLED=0 go build ./...` gelingt
- [x] 8.2 Server aus `cmd/server` ins Hauptverzeichnis verschieben; Dockerfile, Workflow und `scripts/coverage.sh` anpassen. Prüfen: `go build .`, `scripts/coverage.sh 90` grün, `docker build` gelingt, `actionlint` ohne Befund
- [x] 8.3 README des App-Repos und des Homelab-Repos auf „nur Container + Web-UI“ umschreiben (keine Desktop-Downloads, keine GUI-Anleitung). Prüfen: `grep -i -E "fyne|desktop|gui|\.exe" README.md` findet nichts Veraltetes

## 9. MyWhoosh-Gerätebestätigung

- [x] 9.1 Geräte-ID einmal erzeugen und in `mywhoosh_device.json` (0600) speichern, beim Login wiederverwenden, beim Logout behalten. Prüfen: Test sendet bei zwei Logins mit Logout dazwischen dieselbe ID
- [x] 9.2 `LoginType` 6 / „device trust“ und `LoginType` 4 / „already logged in“ auf verständliche Fehler abbilden. Prüfen: Tests je Fall, kein Token geschrieben
- [ ] 9.3 Release `v0.1.1`, Homelab auf `0.1.1`, Gerät per E-Mail bestätigen, Login in der Web-UI gelingt

## 10. Garmin-MFA

- [x] 10.1 Garmin-SSO: bei MFA-Seite `MFAError` mit offener Sitzung zurückgeben, `Complete(code)` über `/sso/verifyMFA/loginEnterMfaCode`, falscher Code wiederholbar. Prüfen: Fake-Garmin-Tests (richtig, falsch dann richtig, leer, Endpunktfehler)
- [x] 10.2 Sessions halten die offene Anmeldung 10 Minuten (`mfa_pending` im Status), auch beim Login über Umgebungsvariablen; Abmelden bricht sie ab. Prüfen: Session-Tests inkl. Ablauf
- [x] 10.3 API `POST /api/login/garmin/mfa` und Code-Formular in der Garmin-Karte. Prüfen: API-Test und Browser-Test (falscher, dann richtiger Code)
- [x] 10.4 MyWhoosh-Login schickt den Gerätenamen `mywhoosh2garmin` mit
- [ ] 10.5 Release `v0.1.2`, Rollout, echter Garmin-Login mit MFA

## 6. Integration

- [ ] 6.2 Erstes Release: Tag `v0.1.0` pushen, GitHub-Actions-Lauf grün, GHCR-Package öffentlich, Homelab-Repo nach Gitea pushen und Deploy auf apps01 grün. Prüfen: `https://mywoosh2garmin.int.dcld.dev` antwortet mit 401 ohne Token
- [ ] 6.1 End-to-End auf dem Mac: Container über Docker Desktop (arm64), Login per UI, echter Sync einer MyWhoosh-Aktivität, Eintrag „hochgeladen“ im Verlauf, Aktivität mit Training Effect in Garmin Connect, zweiter Lauf überspringt sie. Prüfen: Screenshot des Dashboards und Ausgabe von `docker logs`

## Workflow follow-up

- Nach Review und Merge den Change mit `openspec archive add-docker-headless-sync` archivieren und prüfen, dass `openspec/specs/` die drei neuen Capabilities enthält.
