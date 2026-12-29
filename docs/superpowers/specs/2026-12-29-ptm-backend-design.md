# Project Time Manager: Backend-Entwurf

Status: Entwurf freigegeben; ausdruecklich offene Fachfragen bleiben vor der jeweiligen Implementierung zu klaeren.

## Ziel und Rahmen

Ein Go-Dienst implementiert die Operationen aus `ProjectTimeManager2.Api/ptm-api.yaml` fuer die projektbezogene Zeiterfassung mehrerer Benutzer. Identitaeten und Passkeys verwaltet ein separater Pocket-ID-Dienst. Beide laufen in Containern; ihre Daten bleiben bei Neustarts erhalten.

Die REST-Schnittstelle nutzt `net/http`, die Datenbankanbindung `database/sql`. SQLite ist die erste Datenbank; ein zusaetzlicher SQLite-Treiber ist ausdruecklich zugelassen. Kein REST- oder Datenbank-Framework. Fuer die sicherheitskritische JWT-/OIDC-Pruefung wird eine etablierte, gepflegte Bibliothek verwendet. Eine neue Benutzeroberflaeche und die veraltete User-Manager-API sind nicht Teil dieses Vorhabens.

## Betrachtete Ansaetze

- SQLite ueber `database/sql` und einen Treiber: gewaehlt, weil Transaktionen und ein abgegrenzter Datenbankadapter damit direkt nutzbar sind. Ein externes SQLite-Kommando wuerde deren Handhabung erschweren.
- Pocket ID: gewaehlt als separater, vergleichsweise schlanker OIDC-Provider mit Passkeys und API-Access-Tokens. Keycloak bietet mehr Funktionen, verursacht hier aber mehr Betriebs- und Konfigurationsaufwand. Ein eigener Identity Provider ist nicht vorgesehen.
- Handgeschriebene HTTP-Handler statt generierter Server-Stubs: Vorschlag, da `net/http` ausreicht und generierter Code keine zusaetzliche Laufzeitarchitektur vorgeben muss. OpenAPI bleibt der massgebliche Vertrag und wird durch Vertragstests geprueft.

## Aufbau

- HTTP-Schicht: Routing, Eingabe- und Formatvalidierung, Authentifizierung, konforme Statuscodes und JSON- beziehungsweise ZIP-Ausgaben.
- Anwendungsschicht: benutzerbezogene Aktivitaeten, Buchungen, Pausen, Auswertungen und Backup/Restore. Sie kennt keine HTTP-Details und keine SQLite-Typen.
- Speicherung: fachliche Repository-Schnittstellen samt Transaktionsgrenzen; SQLite-Adapter mit `database/sql`, versionierten Migrationen, Fremdschluesseln und Indizes. SQL-Dialekt und Treiber bleiben im Adapter. Eine weitere Datenbank ist nicht Bestandteil der ersten Umsetzung.
- Startpunkt: Konfiguration, Datenbankmigrationen, Abhaengigkeiten, HTTP-Server und kontrolliertes Herunterfahren. Konfiguration erfolgt ueber dokumentierte Umgebungsvariablen.

Alle Datenzugriffe sind auf die gepruefte Benutzeridentitaet eingeschraenkt. Existierende Aktivitaeten und Buchungen gehoeren genau einem Benutzer; ein Zugriff auf fremde Daten folgt den in der API beschriebenen Statuscodes. Manipulationen, die mehrere Datensaetze aendern, erfolgen atomar.

## Identitaet und Zugriff

Pocket ID verwaltet Benutzer, Passkey-Registrierung und Anmeldung. Ein vorhandener oder separat erstellter Client fuehrt den OIDC-Authorization-Code-Flow aus, bei oeffentlichen Clients mit PKCE, und fordert ein Access-Token fuer die konfigurierte PTM-API-Ressource und Berechtigung an. Das Backend stellt keine eigene Login-Oberflaeche bereit und akzeptiert keine ID-Tokens als API-Access-Tokens.

Clients werden neu entwickelt und muessen die neue API sowie die Pocket-ID-Anmeldung unterstuetzen. Kompatibilitaet mit Clients des frueheren Projekts ist nicht erforderlich; die Entwicklung der neuen Clients ist nicht Teil dieses Backend-Entwurfs.

Das Backend prueft Signatur und erlaubte Algorithmen anhand der Pocket-ID-JWKS, Issuer, Audience, zeitliche Gueltigkeit, benoetigten Scope und eine gueltige Benutzerkennung (`sub`). Benutzergebundene Endpunkte akzeptieren keine reinen Client-Credentials-Identitaeten. Schluesselrotation und temporaere Nichterreichbarkeit des Providers sind zu behandeln; unbekannte oder nicht verifizierbare Tokens werden abgelehnt. `/licenses` bleibt wie spezifiziert ohne Authentifizierung zugaenglich.

Pocket-ID-Client, API-Ressource und Berechtigung muessen bei der Inbetriebnahme angelegt und dem Client fuer Benutzerzugriff zugeordnet werden. Die Anleitung beschreibt diese Schritte sowie Tokenbeschaffung und einen authentifizierten Beispielaufruf. Die gewaehlte Pocket-ID-Version muss die benoetigte API- und JWT-Funktionalitaet unterstuetzen.

## Fachlicher Umfang

Alle Operationen fuer Aktivitaeten und Buchungen einschliesslich Filter, Teilaktualisierung und Fehlerantworten werden gemaess OpenAPI implementiert. Die Pausenoperation veraendert betroffene Buchungen transaktional. Die drei spezifizierten Analysen `hours`, `activities` und `projects` liefern die vereinbarten Tabellen. Offene Buchungen mit fehlender Endzeit werden nicht als abgeschlossene Dauer ausgegeben.

Falls die neue OpenAPI-Spezifikation eine Fachregel offenlaesst, kann das fruehere Projekt als Orientierung dienen, jedoch nur nach vorheriger Rueckfrage beim Benutzer. Altes Verhalten wird nicht stillschweigend uebernommen; die neue Spezifikation hat Vorrang.

Wird fuer einen Benutzer am selben Tag eine neue Buchung mit einem spaeteren Beginn als dem der laufenden Buchung angelegt, wird die laufende Buchung zum Beginn der neuen Buchung beendet. Das Beenden und das Anlegen erfolgen gemeinsam in einer Transaktion. Eine nachtraeglich angelegte abgeschlossene Buchung, die vor Beginn der laufenden Buchung endet, laesst diese unveraendert offen; etwa bei `08:00-09:00` und einer laufenden Buchung ab `10:00`.

Buchungen sind auf einen Kalendertag im Bereich von `00:00` bis `24:00` begrenzt; Buchungen ueber Mitternacht sind nicht zulaessig. `24:00` ist als Endzeit erlaubt und bezeichnet das Tagesende beziehungsweise `00:00` des Folgetags. Eine Tagespause darf nicht in den naechsten Tag hineinreichen.

Aktivitaeten, die in einer Buchung verwendet werden, koennen nicht geloescht werden. Sie koennen stattdessen versteckt werden.

Buchungen sollen sich fachlich nicht ueberschneiden. Eine Buchung mit Ueberschneidung darf dennoch angelegt werden, damit der Benutzer sie nachtraeglich selbst korrigieren kann. Eine Ueberschneidung an mindestens einem Tag des angefragten Zeitraums macht die gesamte angeforderte Analyse fehlerhaft, auch bei einem Zeitraum mit mehreren Tagen. Ueberschneidungen ausserhalb des Zeitraums beeinflussen die Analyse nicht. Die Antwort hat HTTP-Status `200`; die Servicedaten enthalten statt unvollstaendiger Analyseergebnisse eine String-Tabelle mit einer Fehlerzeile. Beispiel: `[["Fehler", "2026-12-29: Buchungen 12 und 15 ueberschneiden sich."]]`. Datum, Ursache und betroffene Buchungs-IDs werden benannt. Die OpenAPI-Beschreibung wird um dieses Antwortverhalten ergaenzt.

Eine Tagespause entfernt ihr Zeitintervall aus allen ueberschneidenden Buchungen des ausgewaehlten Tages und Benutzers: Buchungen werden gekuerzt, geteilt oder bei vollstaendiger Ueberdeckung geloescht; bestehende Luecken bleiben unveraendert. Beispiel: Aus `11:00-12:00` und `12:00-13:00` werden bei einer Pause `11:45-12:15` die Buchungen `11:00-11:45` und `12:15-13:00`. Eine offene Buchung ab `11:00` wird durch dieselbe Pause in eine abgeschlossene Buchung `11:00-11:45` und eine weiterhin offene Buchung ab `12:15` geteilt.

Die drei Auswertungen folgen fachlich dem bestaetigten Verhalten des frueheren Projekts, soweit die neue OpenAPI-Spezifikation nichts anderes festlegt:

- `hours`: Je Tag mit Buchungen Beginn, Ende, Anwesenheit, Arbeitszeit, Pausenzeit, kumulierte Arbeitszeit, kumulierte Ueberstunden und Hinweis. Tage mit offenen Buchungen erhalten statt berechneter Zeiten einen Hinweis. Ueberlappende Buchungen machen wie oben beschrieben die gesamte Analyse fehlerhaft. An Tagen mit gueltigen Buchungen gelten montags bis freitags acht Sollstunden und am Wochenende null; Feiertage werden nicht gesondert behandelt. Hinweise erscheinen bei ueber zehn Stunden Arbeitszeit oder zu kurzer Pause: weniger als 30 Minuten bei ueber sechs Stunden beziehungsweise weniger als 45 Minuten bei ueber neun Stunden.
- `activities`: Pro Aktivitaet Name, Kennung, summierte gebuchte Dauer und Anteil an der Gesamtzeit; eine Summenzeile schliesst die Tabelle ab. Bei einer Tagesauswertung kommen Kommentare hinzu.
- `projects`: Dasselbe nach Projektkennung zusammengefasst. Bei beiden Auswertungen werden offene Buchungen nicht mitgerechnet; eine Umrechnung gebuchter Zeiten auf Acht-Stunden-Tage findet nicht statt.

Vorschlaege, soweit der bestehende Vertrag keine genaueren Regeln festlegt:

- Buchungsende muss, sofern vorhanden, nach dem Beginn liegen; Pausenlaenge muss positiv sein.
- Bei fehlendem `until` beziehungsweise `enddate` wird der jeweilige Starttag ausgewertet. Zeitintervalle mit Enddatum schliessen dieses wie in der Spezifikation beschrieben aus.
- Verbleibende Randfaelle der Pausen- und Analysefunktionen werden vor Implementierung in Beispielen und Tests konkretisiert; unbeschriebene Regeln duerfen nicht als bereits beschlossen gelten.

## Backup und Wiederherstellung

Das Backup enthaelt alle Aktivitaeten und Buchungen des authentifizierten Benutzers, nicht bloss Buchungen. Es ist ein ZIP-Archiv mit einem versionierten JSON-Dokument; IDs im Archiv dienen der Verknuepfung von Buchungen und Aktivitaeten. Es enthaelt keine Daten anderer Benutzer und keine Pocket-ID-Daten oder Geheimnisse.

Daten aus dem frueheren Projekt `https://github.com/lgblaumeiser/ProjectTimeManager` sollen mit einem separaten Konverter in das neue Format ueberfuehrt werden. Das Backend selbst unterstuetzt keine alten Formate. Umfang und Umsetzung des Konverters sind nicht Teil dieses Backend-Entwurfs.

Der Restore stellt den Benutzer vollstaendig wieder her: Die bisherigen Aktivitaeten und Buchungen des aktuellen Benutzers werden durch den Inhalt des Backups ersetzt und gehen verloren. Das Archiv wird vorher vollstaendig validiert; eine einzige Transaktion ersetzt anschliessend die Daten. Andere Benutzer bleiben unberuehrt. Interne IDs werden bei Bedarf neu vergeben und die Verweise entsprechend abgebildet. Fehlerhafte Archive, ungueltige Referenzen und Ressourcenlimits fuehren ohne Teilaenderungen zu `400`. Der Import kann auch auf einem leeren System erfolgen und ordnet die Daten dem aktuell authentifizierten Benutzer zu.

Die OpenAPI-Beschreibung von `/backup` wird im API-Repository angepasst: Umfang beider Operationen, Archivformat und Ersetzungsverhalten muessen den tatsaechlichen Vertrag beschreiben. Getrennt davon benoetigt Pocket ID ein eigenes Betriebsbackup seines Daten-Volumes und des Verschluesselungsschluessels nach Herstelleranleitung.

## Betrieb und Beobachtbarkeit

Docker Compose startet Backend und Pocket ID mit getrennten persistenten Volumes. Das Backend-Image wird reproduzierbar gebaut und startet ohne privilegierten Benutzer. SQLite-Datei und gegebenenfalls WAL-Dateien liegen im Volume; Einstellungen fuer Nebenlaeufigkeit, Timeouts und Backups werden dokumentiert. Startreihenfolge und Wiederanlauf duerfen keine dauerhafte Abhaengigkeit von einem zufaelligen Startzeitpunkt erzeugen.

Pocket ID benoetigt eine dauerhaft passende `APP_URL` und einen sicher verwalteten, gesicherten Verschluesselungsschluessel. Fuer entfernten Zugriff sind HTTPS und ein passender Reverse Proxy Voraussetzung; fuer lokale Entwicklung gelten die sicheren Localhost-Ausnahmen der Browser. Ein Beispiel fuer die lokale Inbetriebnahme, Umgebungsvariablen, Provisionierung, persistenten Speicher und Wiederherstellung ist zu dokumentieren. Geheimnisse gehoeren nicht ins Repository.

Der Dienst bietet getrennte Liveness- und Readiness-Endpunkte; Readiness prueft mindestens die Datenbank. Ein geschuetzter oder nur intern erreichbarer Metrikendpunkt stellt mindestens Anfrageanzahl, Fehler und Latenzen bereit. Strukturierte Logs auf Standardausgabe enthalten Zeit, Level, Request-ID, Route, Status und Dauer; Tokens, Passkey-Material, Geheimnisse und fachliche Inhalte werden nicht protokolliert. Sicherheitsereignisse und Betriebsfehler werden ohne sensible Daten erfasst.

## Pruefung und Abnahme

- Unit-Tests fuer Validierung, Fachregeln, Pausen und Auswertungen sowie SQLite-Integrationstests fuer Migrationen, Transaktionen und Benutzertrennung.
- HTTP-Vertragstests fuer alle Operationen, authentifizierte und nicht authentifizierte Aufrufe, Statuscodes, Inhalte und Randfaelle.
- Tests fuer alle drei Analysen: Ueberschneidungen innerhalb des angefragten Zeitraums machen das Gesamtergebnis fehlerhaft; HTTP `200` und die Fehlerzeile benennen Tag, Ursache und betroffene Buchungs-IDs. Ueberschneidungen ausserhalb des Zeitraums beeinflussen das Ergebnis nicht.
- Backup-Roundtrip auf leerer Datenbank, fehlerhafte Archive, ID-Zuordnung, atomarer Restore und Isolation zwischen Benutzern.
- Authentifizierungstests fuer gueltige und ungueltige Signaturen, Issuer, Audience, Zeit, Scope, Identitaet und Schluesselrotation; Integration mit der ausgewaehlten Pocket-ID-Version.
- Container-Smoke-Test einschliesslich Health, Neustart und persistenter Daten. Dokumentierte manuelle Passkey-Anmeldung ergaenzt die automatisierten Tests.
- OpenAPI-Validierung nach der Backup-Korrektur; Lizenzinformationen fuer eingebundene Software sind ueber `/licenses` verfuegbar.

Konkrete Treiber- und JWT-Bibliotheksauswahl, Paketnamen, Metrikformat und Testwerkzeuge sind Implementierungsentscheidungen innerhalb dieser Grenzen.

## Offene fachliche Entscheidungen

- Pausen: Verbleibende Randfaelle ausserhalb der bestaetigten Beispiele.
- Buchungsregeln: Verbleibende Randfaelle bei offenen Buchungen; die Vorschlaege oben sind noch nicht bestaetigt.