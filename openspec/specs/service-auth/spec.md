# service-auth Specification

## Purpose

Ermöglicht dem headless Dienst dauerhaften Zugriff auf MyWhoosh und Garmin Connect über Session-Tokens aus einem einmaligen Login, ohne Passwörter dauerhaft zu speichern.

## Requirements

### Requirement: Token-Persistenz im Datenverzeichnis
Der Dienst MUST alle Session-Tokens im Datenverzeichnis (`DATA_DIR`, Standard `/data`) mit Dateirechten 0600 speichern und beim Start daraus wiederherstellen. Das Dateiformat MUST zu dem der früheren Desktop-Version (`~/.mywhoosh2garmin/`) kompatibel sein.

#### Scenario: Neustart mit vorhandenen Tokens
- **WHEN** der Dienst startet und im Datenverzeichnis gültige Tokens liegen
- **THEN** sind beide Verbindungen ohne erneute Passworteingabe aktiv

#### Scenario: Übernahme aus der früheren Desktop-Version
- **WHEN** der Inhalt von `~/.mywhoosh2garmin/` in das Datenverzeichnis kopiert wird
- **THEN** nutzt der Dienst die vorhandenen Tokens und die Liste der gesyncten Aktivitäten

### Requirement: Stabile Geräte-ID für MyWhoosh
Der Dienst MUST sich bei MyWhoosh immer mit derselben Geräte-ID anmelden. Er MUST sie beim ersten Login erzeugen, im Datenverzeichnis speichern und auch nach einem Logout behalten. Verlangt MyWhoosh eine Gerätebestätigung oder meldet eine aktive Sitzung auf einem anderen Gerät, MUST der Dienst das mit einer verständlichen Handlungsanweisung melden.

#### Scenario: Gerätebestätigung per E-Mail
- **WHEN** MyWhoosh den ersten Login mit „Device trust verification required“ ablehnt
- **THEN** zeigt die Web-UI, dass der Link in der E-Mail von MyWhoosh zu öffnen ist
- **AND** gelingt der nächste Login nach der Bestätigung mit derselben Geräte-ID

#### Scenario: Neustart nach bestätigtem Gerät
- **WHEN** der Container neu startet oder der Nutzer sich ab- und wieder anmeldet
- **THEN** nutzt der Dienst die gespeicherte Geräte-ID, und MyWhoosh verlangt keine erneute Bestätigung

### Requirement: Login über die Web-UI
Der Dienst MUST je ein Login-Formular für MyWhoosh und Garmin anbieten. Nach erfolgreichem Login MUST er die Tokens speichern und das Passwort verwerfen. Das Passwort MUST NOT auf Platte geschrieben, protokolliert oder in API-Antworten zurückgegeben werden.

#### Scenario: Erfolgreicher Garmin-Login
- **WHEN** der Nutzer in der Web-UI gültige Garmin-Zugangsdaten absendet
- **THEN** wird die Garmin-Verbindung als aktiv angezeigt, die Tokens liegen im Datenverzeichnis, und das Passwort ist nirgends gespeichert

#### Scenario: Fehlgeschlagener Login
- **WHEN** die Zugangsdaten falsch sind
- **THEN** zeigt die Web-UI die Fehlermeldung des Dienstes, und vorhandene Tokens bleiben unverändert

#### Scenario: Garmin verlangt MFA
- **WHEN** das Garmin-Konto Zwei-Faktor-Authentifizierung verlangt
- **THEN** fragt die Web-UI den Code ab, und der Login wartet bis zu 10 Minuten darauf

#### Scenario: Falscher MFA-Code
- **WHEN** der Nutzer einen falschen Code eingibt
- **THEN** zeigt die Web-UI „Code abgelehnt“, und der Login wartet weiter auf einen Code

### Requirement: Login über Umgebungsvariablen
Sind beim Start `MYWHOOSH_EMAIL`/`MYWHOOSH_PASSWORD` bzw. `GARMIN_EMAIL`/`GARMIN_PASSWORD` gesetzt (direkt oder als `*_FILE` mit Pfad zu einer Secret-Datei) und gibt es für den Dienst kein gültiges Token, MUST der Dienst damit einloggen. Mit gültigem Token MUST er die Variablen ignorieren.

#### Scenario: Erster Start per Compose-Secret
- **WHEN** der Container ohne Tokens startet und `GARMIN_PASSWORD_FILE` auf eine lesbare Datei zeigt
- **THEN** loggt der Dienst bei Garmin ein und speichert die Tokens

#### Scenario: Token bereits vorhanden
- **WHEN** ein gültiges Token existiert und zusätzlich Zugangsdaten gesetzt sind
- **THEN** findet kein Login mit Passwort statt

### Requirement: Token-Erneuerung
Ist das Garmin-OAuth2-Token abgelaufen, MUST der Dienst es über das gespeicherte OAuth1-Token erneuern, ohne Passwort. Lehnt MyWhoosh das Token ab und sind MyWhoosh-Zugangsdaten per Umgebung verfügbar, MUST der Dienst sich neu einloggen. Sonst MUST er den Dienst als „Login erforderlich“ markieren.

#### Scenario: Garmin-Access-Token abgelaufen
- **WHEN** ein Lauf startet und das OAuth2-Token abgelaufen ist, das OAuth1-Token aber gültig
- **THEN** wird ein neues OAuth2-Token geholt und gespeichert, und der Upload läuft

#### Scenario: MyWhoosh-Token ungültig ohne Zugangsdaten
- **WHEN** MyWhoosh das gespeicherte Token ablehnt und keine Zugangsdaten per Umgebung gesetzt sind
- **THEN** zeigt die Web-UI MyWhoosh als „Login erforderlich“

### Requirement: Abmelden
Der Dienst MUST je Dienst ein Abmelden anbieten, das die gespeicherten Tokens dieses Dienstes löscht.

#### Scenario: Garmin abmelden
- **WHEN** der Nutzer in der Web-UI Garmin abmeldet
- **THEN** sind die Garmin-Token-Dateien gelöscht, und Garmin wird als „Login erforderlich“ angezeigt
