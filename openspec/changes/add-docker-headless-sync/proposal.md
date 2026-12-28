# Proposal

## Why

MyWhoosh2Garmin ist heute nur eine Desktop-GUI (Fyne, CGO) für Linux und Windows. Jeder Sync braucht einen Klick, und unter macOS gibt es keinen Build. Ein headless Dienst im Docker-Container läuft auf jedem Host, also auch auf dem Mac, auf dem NAS oder auf einem Server. Er synct neue MyWhoosh-Aktivitäten automatisch zu Garmin Connect. Eine kleine Web-UI zeigt, was wann gesynct wurde und wo Fehler auftraten.

## What Changes

- Neuer headless Server-Modus als eigenes Binary ohne CGO und ohne GUI-Abhängigkeiten, lauffähig im Docker-Container (linux/amd64 und linux/arm64, also auch Docker Desktop auf Apple Silicon).
- Automatischer Sync im festen Intervall (Standard 30 Minuten): Aktivitäten der letzten N Tage über die MyWhoosh-API laden, FIT-Datei korrigieren, zu Garmin Connect hochladen. Bereits gesyncte Aktivitäten werden übersprungen.
- Authentifizierung ohne dauerhaft gespeicherte Passwörter. Weder MyWhoosh noch Garmin bieten Personal Access Tokens an. Die Session-Tokens nach dem ersten Login übernehmen deshalb die Rolle eines PAT: Das Garmin-OAuth1-Token hält etwa ein Jahr und erneuert das kurzlebige OAuth2-Token selbst. Der erste Login läuft über die Web-UI oder einmalig über Umgebungsvariablen. Die Tokens liegen im persistenten Volume `/data`.
- Kleine Web-UI (eingebettet, ohne Build-Schritt): Status beider Verbindungen, Sync-Verlauf mit Zeitpunkt, Aktivität, Ergebnis und Fehlermeldung, nächster geplanter Lauf, Button „Jetzt syncen“, Login-Formulare für MyWhoosh und Garmin. Optional mit einem Zugriffstoken geschützt.
- Die Sync-Logik (Download → Fix → Upload → als gesynct markieren) wandert aus `main.go` in ein eigenes Paket.
- **BREAKING:** Die Fyne-Desktop-GUI und die Windows/Linux-Binary-Releases entfallen. Das Projekt besteht nur noch aus dem Docker-Server mit Web-UI. Die alten Releases auf GitHub bleiben verfügbar.
- Dockerfile (Multi-Stage, schlankes Runtime-Image), `docker-compose.yml`, Release-Workflow für ein Multi-Arch-Image in der GitHub Container Registry, README-Abschnitt zu Docker.

## Capabilities

### New Capabilities
- `activity-sync`: Automatischer, wiederholbarer Sync von MyWhoosh-Aktivitäten zu Garmin Connect. Umfasst Intervall, Zeitfenster, Deduplizierung und Fehlerbehandlung je Aktivität.
- `service-auth`: Einmaliger Login und dauerhafte Token-Sessions für MyWhoosh und Garmin im headless Betrieb, inklusive Ablauf und Erneuerung der Tokens.
- `sync-dashboard`: Web-UI und HTTP-API für Sync-Verlauf, Verbindungsstatus, manuellen Sync-Auslöser und Login, mit optionalem Zugriffsschutz.

### Modified Capabilities
<!-- Keine: Es gibt noch keine bestehenden Specs. -->

## Impact

- Code: `main.go` (Sync-Logik herausgelöst), `fitfix.go` (wandert in ein Paket ohne CGO), neues `internal/syncer`, Server im Hauptverzeichnis, eingebettete Web-Assets.
- Abhängigkeiten: zur Laufzeit keine neuen Go-Module (Standardbibliothek plus `muktihari/fit`, `dghubble/oauth1`). Für Tests kommt `chromedp` dazu. Fyne entfällt.
- Build/Release: neues `Dockerfile`, `docker-compose.yml`, zusätzlicher Job im GitHub-Workflow (GHCR, Multi-Arch).
- Daten: persistentes Volume `/data` mit Tokens (`oauth1_token.json`, `oauth2_token.json`, `mywhoosh_token.json`), `synced.json` und `history.json`. Das Format ist kompatibel mit dem bestehenden `~/.mywhoosh2garmin/`, Daten der früheren Desktop-Version lassen sich also übernehmen.
- Entfernt: `main.go` (GUI), `build.sh`, `release.yml`, `cmd/inspect`, Fyne und CGO aus Build und `go.mod`. Der Server liegt danach im Hauptverzeichnis.
- Garmin-MFA: Nach dem Passwort fragt die Web-UI den Code ab (nachträglich aufgenommen, weil MFA bei Garmin-Konten üblich ist).
- Nicht enthalten: Benutzerverwaltung oder mehrere Konten.
