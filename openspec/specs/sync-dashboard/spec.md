# sync-dashboard Specification

## Purpose

Macht im Browser sichtbar, was der Sync-Dienst wann getan hat und wo Fehler auftraten, und erlaubt Login und manuelle Sync-Läufe.

## Requirements

### Requirement: Dashboard-Seite
Der Dienst MUST auf `LISTEN_ADDR` (Standard `:8080`) unter `/` eine Seite ausliefern, die zeigt: Verbindungsstatus von MyWhoosh und Garmin, Zeitpunkt und Ergebnis des letzten Laufs, Zeitpunkt des nächsten geplanten Laufs und ob gerade ein Lauf aktiv ist. Die Seite MUST ohne externe Ressourcen (CDN) auskommen.

#### Scenario: Seite aufrufen
- **WHEN** der Nutzer `http://<host>:8080/` öffnet
- **THEN** sieht er beide Verbindungsstatus, den letzten und den nächsten Lauf

#### Scenario: Offline-Betrieb
- **WHEN** der Browser keinen Internetzugang hat, den Dienst aber erreicht
- **THEN** wird die Seite vollständig dargestellt

### Requirement: Sync-Verlauf
Der Dienst MUST je verarbeiteter Aktivität einen Verlaufseintrag speichern: Zeitpunkt, Aktivitätsname und -datum, Ergebnis (`hochgeladen`, `duplikat`, `fehler`) und bei Fehlern die Meldung. Fehler auf Lauf-Ebene (z. B. „Login erforderlich“) MUST ebenfalls als Eintrag erscheinen. Der Verlauf MUST Neustarts überdauern und auf die neuesten 500 Einträge begrenzt sein.

#### Scenario: Verlauf ansehen
- **WHEN** der Nutzer das Dashboard öffnet
- **THEN** sieht er die Einträge neueste zuerst, Fehler optisch hervorgehoben, mit Fehlermeldung

#### Scenario: Begrenzung
- **WHEN** ein neuer Eintrag den Verlauf über 500 Einträge bringen würde
- **THEN** wird der älteste Eintrag verworfen

#### Scenario: Lauf ohne neue Aktivitäten
- **WHEN** ein Lauf keine neue Aktivität findet
- **THEN** entsteht kein Aktivitäts-Eintrag, der Zeitpunkt des letzten Laufs wird aber aktualisiert

### Requirement: Automatische Aktualisierung
Das Dashboard MUST Status und Verlauf regelmäßig (höchstens alle 10 Sekunden) neu laden, ohne dass der Nutzer die Seite neu lädt.

#### Scenario: Lauf endet bei offener Seite
- **WHEN** ein Lauf endet, während das Dashboard offen ist
- **THEN** erscheinen die neuen Einträge innerhalb von 10 Sekunden

### Requirement: Manueller Sync
Das Dashboard MUST einen Button „Jetzt syncen“ anbieten, der sofort einen Lauf startet. Ein laufender Lauf MUST am Button erkennbar sein.

#### Scenario: Sync auslösen
- **WHEN** der Nutzer „Jetzt syncen“ klickt und kein Lauf aktiv ist
- **THEN** startet ein Lauf, und der Button zeigt, dass ein Lauf aktiv ist

### Requirement: JSON-API
Der Dienst MUST Status und Verlauf als JSON unter `GET /api/status` und `GET /api/history` bereitstellen, einen Lauf über `POST /api/sync` auslösen und unter `GET /healthz` ohne Authentifizierung mit HTTP 200 antworten, solange der Prozess läuft.

#### Scenario: Healthcheck
- **WHEN** Docker `GET /healthz` aufruft
- **THEN** antwortet der Dienst mit HTTP 200, auch wenn ein Zugriffstoken konfiguriert ist

#### Scenario: Lauf bereits aktiv
- **WHEN** `POST /api/sync` kommt, während ein Lauf aktiv ist
- **THEN** antwortet der Dienst mit HTTP 409

### Requirement: Optionaler Zugriffsschutz
Ist `WEB_TOKEN` (oder `WEB_TOKEN_FILE`) gesetzt, MUST der Dienst alle Seiten und API-Aufrufe außer `/healthz` nur mit diesem Token beantworten, per HTTP Basic Auth (beliebiger Benutzername, Token als Passwort) oder als `Authorization: Bearer <token>`. Ohne `WEB_TOKEN` MUST der Dienst beim Start eine Warnung ausgeben, dass die UI ungeschützt ist.

#### Scenario: Falsches Token
- **WHEN** `WEB_TOKEN` gesetzt ist und eine Anfrage ohne oder mit falschem Token kommt
- **THEN** antwortet der Dienst mit HTTP 401

#### Scenario: Zugriff per Bearer
- **WHEN** ein Skript `GET /api/status` mit `Authorization: Bearer <WEB_TOKEN>` aufruft
- **THEN** antwortet der Dienst mit HTTP 200 und dem Status als JSON

#### Scenario: Schreibende Anfrage von fremder Seite
- **WHEN** ein `POST` mit einem `Origin`-Header kommt, der nicht zum Host des Dienstes passt
- **THEN** antwortet der Dienst mit HTTP 403
