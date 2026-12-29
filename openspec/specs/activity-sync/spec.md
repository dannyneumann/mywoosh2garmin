# activity-sync Specification

## Purpose

Synct MyWhoosh-Aktivitäten ohne Benutzereingriff zu Garmin Connect, so dass jede Fahrt genau einmal mit korrigierter FIT-Datei bei Garmin landet.

## Requirements

### Requirement: Periodischer Sync
Der Dienst MUST nach dem Start einen Sync-Lauf ausführen und danach in einem konfigurierbaren Intervall (`SYNC_INTERVAL`, Go-Duration, Standard `30m`) weitere Läufe starten. Es MUST nie mehr als ein Lauf gleichzeitig aktiv sein.

#### Scenario: Erster Lauf beim Start
- **WHEN** der Dienst mit gültigen Sessions für MyWhoosh und Garmin startet
- **THEN** beginnt sofort ein Sync-Lauf, und der nächste Lauf wird für Startzeit plus `SYNC_INTERVAL` geplant

#### Scenario: Überlappender Auslöser
- **WHEN** ein Lauf aktiv ist und ein weiterer Lauf ausgelöst wird (Timer oder manuell)
- **THEN** startet kein zweiter Lauf, und der Auslöser meldet, dass bereits ein Lauf aktiv ist

#### Scenario: Ungültiges Intervall
- **WHEN** `SYNC_INTERVAL` nicht parsebar oder kürzer als 5 Minuten ist
- **THEN** beendet sich der Dienst beim Start mit einer verständlichen Fehlermeldung und einem Exit-Code ungleich 0

### Requirement: Zeitfenster der Aktivitäten
Ein Lauf MUST nur Aktivitäten berücksichtigen, deren Startzeit innerhalb der letzten `SYNC_DAYS` Tage liegt (Standard 10).

#### Scenario: Ältere Aktivität
- **WHEN** eine Aktivität älter als `SYNC_DAYS` Tage ist
- **THEN** wird sie im Lauf weder heruntergeladen noch hochgeladen

### Requirement: Genau-einmal-Upload
Der Dienst MUST jede Aktivität, die erfolgreich hochgeladen wurde oder von Garmin als Duplikat gemeldet wird, dauerhaft als gesynct markieren und in späteren Läufen überspringen. Die Markierung MUST einen Neustart des Containers überdauern.

#### Scenario: Neue Aktivität
- **WHEN** eine Aktivität im Zeitfenster noch nicht als gesynct markiert ist
- **THEN** lädt der Dienst die FIT-Datei von MyWhoosh, korrigiert sie (Durchschnittswerte, Temperatur, Geräte-Identität) und lädt sie zu Garmin Connect hoch
- **AND** markiert die Aktivität als gesynct

#### Scenario: Duplikat bei Garmin
- **WHEN** Garmin den Upload als Duplikat ablehnt
- **THEN** wird die Aktivität als gesynct markiert und im Verlauf als „Duplikat“ protokolliert, nicht als Fehler

#### Scenario: Neustart
- **WHEN** der Container neu startet und dasselbe Volume `/data` nutzt
- **THEN** werden zuvor gesyncte Aktivitäten nicht erneut hochgeladen

### Requirement: Fehler-Isolation je Aktivität
Scheitert eine Aktivität (Download, FIT-Korrektur oder Upload), MUST der Lauf mit den übrigen Aktivitäten weitermachen. Die gescheiterte Aktivität MUST unmarkiert bleiben, damit der nächste Lauf sie erneut versucht.

#### Scenario: Upload-Fehler
- **WHEN** der Upload einer Aktivität mit einem Fehler ungleich Duplikat scheitert
- **THEN** wird der Fehler im Verlauf mit Aktivität und Meldung gespeichert, die Aktivität bleibt unmarkiert, und der Lauf verarbeitet die nächste Aktivität

### Requirement: Lauf ohne gültige Session
Fehlt eine gültige Session für MyWhoosh oder Garmin und lässt sie sich nicht erneuern, MUST der Lauf ohne Upload enden und als Fehler „Login erforderlich“ mit dem betroffenen Dienst protokolliert werden. Der Dienst MUST weiterlaufen.

#### Scenario: Garmin nicht verbunden
- **WHEN** ein Lauf startet und es kein Garmin-Token gibt
- **THEN** endet der Lauf mit dem Fehler „Garmin: Login erforderlich“, der Prozess läuft weiter, und der nächste Lauf ist geplant

### Requirement: Protokollierung auf stdout
Der Dienst MUST Start, Ende und Ergebnis jedes Laufs sowie jeden Fehler je Aktivität zeilenweise auf stdout ausgeben, damit `docker logs` sie zeigt. Passwörter und Tokens MUST NOT ausgegeben werden.

#### Scenario: Lauf-Zusammenfassung
- **WHEN** ein Lauf endet
- **THEN** steht auf stdout eine Zeile mit der Zahl der hochgeladenen, übersprungenen, doppelten und gescheiterten Aktivitäten
