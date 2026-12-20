# File Cloud

File Cloud ist ein eigenständiges Go-Modul für OldPC2Cloud. Es startet einen kleinen HTTP-Server und macht Ordner im Browser erreichbar – ähnlich wie OneDrive.

- **Gemeinsam** (`cloud/shared/`): Alle angemeldeten Personen dürfen Dateien sehen, herunterladen, hochladen, umbenennen und löschen.
- **Mein Ordner** (`cloud/private/<benutzername>/`): Jede Person hat einen eigenen privaten Ordner. Nur sie selbst und ein Administrator sehen den Inhalt.
- **Verwaltung** (`/admin`): Die Seite „Modul-Einstellungen“ in der Weboberfläche. Dort legt ein Administrator Benutzer an, setzt Passwörter und löscht Benutzer.
- **Ohne Anmeldung**: Niemand sieht Ordner oder Dateien. Nur wenn `public_read_only` in der Konfiguration `true` ist, darf jeder `shared/` lesen und Dateien herunterladen. Ändern darf dann nur, wer angemeldet ist.
- Keine externen Ressourcen, kein CDN, kein Tracking, keine Telemetrie.

## Nach der Installation

- Öffne die Weboberfläche im Browser eines Geräts im selben Netzwerk: `http://<Server-IP>` (Standard-Port 80).
- Der Port kommt aus `listen_addr` in `config.json` (Standard `":80"`). Bei einem anderen Port hängt er an die Adresse an, zum Beispiel `http://<Server-IP>:8080`.
- **Vm mit NAT:** Die IP der VM (zum Beispiel `10.0.2.15` bei QEMU) ist vom Host aus nicht erreichbar. Richte eine Portweiterleitung ein (QEMU: `hostfwd=tcp::8080-:80`, VirtualBox: NAT-Portweiterleitung Host 8080 auf Gast 80) und öffne `http://127.0.0.1:8080`. Alternativ stelle die VM auf Bridged-Netzwerk um.
- **Status und Logs im OldPC2Cloud-Menü:** Ältere OldPC2Cloud-Builds zeigen den Dienststatus als „Unbekannt“ und Protokolle in einer Zeile, weil `Manager.Status` und `Manager.Logs` `Runner.Run` statt `sysrun.RunRawOutput` nutzen. Neue OldPC2Cloud-Builds beheben das. Der File-Cloud-Dienst läuft auch mit alten Builds.
- Die Weboberfläche erscheint nicht in der Text-Oberfläche von OldPC2Cloud. Das Modul ist ein eigener HTTP-Server und wird im Browser geöffnet.

## Schnellstart lokal

Voraussetzung: Go 1.24 oder neuer.

```bash
go run . --listen 127.0.0.1:18080
```

Der Server legt `config.json` aus `defaults.json` an und nutzt `./data` als Datenordner. Im Start-Log steht die lokale Adresse, zum Beispiel `http://127.0.0.1:18080`.

Solange kein Benutzer existiert, zeigt die Startseite das Formular **„Ersten Administrator anlegen“**. Der erste Benutzer wird automatisch Administrator. Lege ihn sofort nach dem ersten Start an, denn in dieser Phase kann jede Person mit Zugriff auf den Port den ersten Administrator anlegen.

Auf Windows geht auch:

```bash
go build -o file-cloud.exe .
./file-cloud.exe --listen 127.0.0.1:18080
```

### Startoptionen

| Option | Bedeutung |
| --- | --- |
| `--config PFAD` | Pfad zur Konfigurationsdatei. Standard: `config.json` im Arbeitsverzeichnis. Fehlt sie, wird sie aus `defaults.json` erzeugt. |
| `--data-dir PFAD` | Überschreibt `data_dir` aus der Konfiguration für diesen Start. Der Wert hat Vorrang vor Änderungen an `data_dir`. |
| `--listen ADRESSE` | Überschreibt `listen_addr` für diesen Start. Wird nur beim Start gelesen. |

## Konfiguration

`defaults.json` enthält die Standardwerte. Der Server liest `config.json` bei jeder Anfrage neu. Änderungen an den live gelesenen Schlüsseln wirken ohne Neustart. Ist die Datei gerade ungültig, bleiben die letzten gültigen Werte aktiv.

| Schlüssel | Standard | Bedeutung |
| --- | --- | --- |
| `listen_addr` | `":80"` | Adresse und Port des HTTP-Servers. Wird nur beim Start gelesen. Die systemd-Einheit läuft als root und darf Port 80 binden. Startest du den Server ohne root-Rechte, nutze zum Beispiel `--listen 127.0.0.1:8080` oder setze `listen_addr` auf `":8080"`. |
| `data_dir` | `""` | Datenordner. Leer bedeutet `./data` relativ zum Arbeitsverzeichnis. Wird live gelesen. Wechselt der Ordner, werden bestehende Sitzungen ungültig, weil sie an den alten Datenordner gebunden sind. |
| `max_upload_mb` | `200` | Größte erlaubte Datei pro Upload in MiB. Erlaubt sind 1 bis 10240. Wird live gelesen. |
| `public_read_only` | `false` | Wenn `true`, darf jeder `shared/` sehen und Dateien herunterladen. Schreiben, Umbenennen und Löschen brauchen weiterhin eine Anmeldung. Wird live gelesen. |
| `admin_can_see_private` | `true` | Wenn `true`, darf ein Administrator private Ordner anderer ausdrücklich öffnen und ihre Größe in der Verwaltung sehen. Bei `false` sind sie für ihn ausgeblendet. Der eigene private Ordner bleibt sichtbar. Wird live gelesen. |

`config.json` wird beim ersten Start aus `defaults.json` erzeugt und danach nicht automatisch überschrieben.

## Daten und Updates

Der Datenordner enthält:

```text
<data_dir>/
  users.json                 Benutzer, Rollen und bcrypt-Hashes (Dateimodus 0600)
  sessions.json              Aktive Sitzungen, nur Token-Hashes (Dateimodus 0600)
  cloud/
    shared/                  gemeinsamer Ordner
    private/<benutzername>/  privater Ordner je Person
```

- `users.json` wird atomar geschrieben (Temporärdatei, `fsync`, Umbenennen). Klartext-Passwörter werden nie gespeichert und nie geloggt. Gehasht wird mit `golang.org/x/crypto/bcrypt` und Kosten 10.
- Der Server legt `cloud/` und die Unterordner bei Bedarf an. Es gibt keine Beispieldateien und keine Mock-Daten.
- Die systemd-Einheit setzt `WorkingDirectory=/var/lib/oldpc2cloud/modules/file-cloud`. Mit leerem `data_dir` liegen die Daten daher unter `/var/lib/oldpc2cloud/modules/file-cloud/data`.
- Neue OldPC2Cloud-Builds behalten beim Update das Zustandsverzeichnis `/var/lib/oldpc2cloud/modules/file-cloud`. Konfiguration, Benutzer, Dateien und Anmeldungen bleiben dann erhalten. Nach dem Update ist niemand abgemeldet.
- **Wichtig:** Ältere OldPC2Cloud-Builds löschen beim Update das Zustandsverzeichnis. Ein Entfernen des Moduls löscht es ebenfalls. Daten, die das überstehen sollen, müssen deshalb außerhalb dieses Verzeichnisses liegen. Setze dazu `data_dir` zum Beispiel auf `/var/lib/file-cloud-data`. Die mitgelieferte Einheit erlaubt mit `ProtectSystem=strict` nur Schreiben im Zustandsverzeichnis. Erlaube den zusätzlichen Pfad in einem systemd-Drop-in:

  ```bash
  sudo install -d -m 0700 /var/lib/file-cloud-data
  sudo systemctl edit oldpc2cloud-module-file-cloud.service
  ```

  Im Editor eintragen:

  ```ini
  [Service]
  ReadWritePaths=/var/lib/oldpc2cloud/modules/file-cloud /var/lib/file-cloud-data
  ```

  Danach `data_dir` in `config.json` auf `/var/lib/file-cloud-data` setzen und den Dienst neu starten:
  `sudo systemctl restart oldpc2cloud-module-file-cloud.service`.

  Nach einer Neuinstallation muss `data_dir` in der neuen `config.json` erneut gesetzt werden. Die Daten und `users.json` im externen Ordner bleiben erhalten.

### Benutzer löschen

Ein gelöschter Benutzer verliert sofort alle Sitzungen. Der Administrator entscheidet beim Löschen:

- **Ordner aufbewahren** (Standard): `private/<name>/` bleibt liegen. In der Verwaltung erscheint er unter „Aufbewahrte Ordner“ und kann von dort geöffnet oder endgültig gelöscht werden.
- **Ordner mitlöschen**: `private/<name>/` wird sofort mit Inhalt gelöscht.

Der letzte Administrator kann nicht gelöscht werden. Ein Administrator mit einem weiteren Administrator darf sich selbst löschen und wird danach abgemeldet.

## Anmeldung und Sitzungen

- Anmeldung mit Benutzername und Passwort.
- Benutzernamen: 2 bis 32 Zeichen, Kleinbuchstaben, Ziffern, `-`, `_`, `.`; nicht mit einem Punkt beginnen; nicht doppelt.
- Passwörter: mindestens 8 Zeichen, höchstens 72 Byte (Grenze von bcrypt).
- Sitzung über ein Cookie (`filecloud_session`) mit `HttpOnly` und `SameSite=Lax`. Bei HTTPS ist das Cookie `Secure`. Der Server spricht selbst HTTP; hinter einem TLS-Proxy wird `X-Forwarded-Proto: https` ausgewertet, damit das Cookie `Secure` erhält.
- Sitzungs-Tokens kommen aus `crypto/rand`. Der Server speichert nur ihren SHA-256-Hash in `sessions.json` im Datenordner (Dateimodus 0600). Das Token selbst steht nur im Cookie des Browsers. Nach 12 Stunden ohne Benutzung läuft eine Sitzung ab. Ein Neustart oder Modul-Update beendet keine Sitzung; die Anmeldung bleibt erhalten.
- Passwortänderung oder Löschen eines Benutzers beendet dessen Sitzungen sofort.
- **Schutz vor Passwort-Raten:** Nach 5 Fehlversuchen für dieselbe Kombination aus IP und Benutzername muss 30 Sekunden gewartet werden. Die Antwort ist dann HTTP 429 mit `Retry-After`. Die Fehlermeldung verrät nicht, ob der Benutzername existiert.
- **Upload-Limit:** standardmäßig 30 Upload-Anfragen pro Minute und Benutzer/IP (kurze Spitzen bis 30). Zusätzlich gilt `max_upload_mb` pro Datei und höchstens 20 Dateien pro Anfrage.
- **CSRF:** Jede Änderung über die API braucht den Header `X-CSRF-Token`. Das Token gehört zur Sitzung und steht in der Antwort von `/api/login`, `/api/setup` und `/api/me` sowie im HTML der Seite.

## JSON-API

Alle Fehler kommen als JSON: `{"error": "..."}` mit passendem HTTP-Status (400, 401, 403, 404, 409, 413, 429, 500). Interne Dateisystempfade werden nie an den Browser gemeldet. `scope` ist `shared`, `private` (eigener Ordner) oder `user:<name>` (nur Administrator, und nur bei `admin_can_see_private: true` oder für den eigenen Namen).

| Methode und Pfad | Bedeutung |
| --- | --- |
| `POST /api/setup` | Ersten Administrator anlegen. Geht nur, solange kein Benutzer existiert. Body: `{"username","password"}`. Setzt das Sitzungs-Cookie. |
| `POST /api/login` | Anmelden. Body: `{"username","password"}`. Antwort: `{"username","role","csrf_token"}` und Cookie. |
| `POST /api/logout` | Abmelden. Braucht CSRF-Header. |
| `GET /api/me` | Angemeldete Person: `{"username","role","csrf_token"}`. |
| `GET /api/files?scope=...&path=<rel>` | Liste `[{name, is_dir, size, modified}]`, Ordner zuerst, dann alphabetisch. |
| `GET /api/download?scope=...&path=<rel>` | Datei herunterladen. Immer `Content-Disposition: attachment` und `X-Content-Type-Options: nosniff`. |
| `POST /api/upload?scope=...&path=<ordner>` | Multipart-Upload, Feldname `file` (mehrfach erlaubt). Eine vorhandene Datei wird ersetzt; ein vorhandener Ordner mit demselben Namen führt zu 409. Antwort: `{"uploaded":[{"name","size"}],"count":N}`. |
| `POST /api/mkdir` | Body: `{"scope","path","name"}`. Legt `name` in `path` an. |
| `POST /api/rename` | Body: `{"scope","path","new_name"}`. Benennt eine Datei oder einen Ordner im selben Elternordner um. |
| `POST /api/delete` | Body: `{"scope","path"}`. Löscht Datei oder Ordner mit Inhalt. Der Wurzelordner selbst kann nicht gelöscht werden. |
| `GET /api/admin/users` | Nur Admin. Antwort: `{"users":[{"username","role","created_at","private_size","private_exists"}],"kept_folders":[{"username","size"}]}`. `private_size` ist `null`, wenn die Größe ausgeblendet ist. |
| `POST /api/admin/users` | Nur Admin. Body: `{"username","password","role"}`; `role` ist `user` oder `admin`. |
| `POST /api/admin/users/password` | Nur Admin. Body: `{"username","password"}`. |
| `POST /api/admin/users/delete` | Nur Admin. Body: `{"username","delete_folder"}`. |
| `POST /api/admin/kept-folders/delete` | Nur Admin. Body: `{"username"}`. Löscht einen aufbewahrten Ordner eines gelöschten Benutzers endgültig. |

Beispiel mit curl:

```bash
# Ersten Administrator anlegen (nur einmal, solange es keine Benutzer gibt)
curl -s -c cookies.txt -H 'Content-Type: application/json' \
  -d '{"username":"admin","password":"DEIN-PASSWORT"}' \
  http://127.0.0.1/api/setup

# Anmelden; csrf_token aus der Antwort in die Variable CSRF schreiben
curl -s -c cookies.txt -H 'Content-Type: application/json' \
  -d '{"username":"admin","password":"DEIN-PASSWORT"}' \
  http://127.0.0.1/api/login

CSRF='...'
curl -s -b cookies.txt -H "X-CSRF-Token: $CSRF" -F 'file=@bericht.pdf' \
  'http://127.0.0.1/api/upload?scope=shared&path='
```

## Sicherheit

- **Pfadprüfung:** Jeder Dateizugriff läuft über `internal/storage`. `CleanRel` reinigt relative Pfade mit `filepath.Clean`. Absolute Pfade, Laufwerksangaben, Backslashes, `..`-Ausbrüche sowie führende Punkte und Steuerzeichen werden abgelehnt. `SafeJoin` prüft danach, dass das Ziel im erlaubten Wurzelordner liegt, und lehnt Symlinks im Wurzelordner und in jeder vorhandenen Pfadkomponente ab.
- **Keine Symlinks:** Symlinks werden weder geöffnet noch gelistet, beschrieben, umbenannt oder gelöscht. Temporäre Upload-Dateien beginnen mit einem Punkt und werden in der Liste ausgeblendet.
- **Keine Ausführung:** Dateien werden nur gespeichert und als Anhang ausgeliefert. Downloads bekommen `Content-Type: application/octet-stream`, `Content-Disposition: attachment`, `X-Content-Type-Options: nosniff` und `Cache-Control: no-store`. Hochgeladenes HTML läuft nicht im Kontext der Seite.
- **XSS:** Seiten entstehen mit `html/template`. Dateinamen werden im Browser nur mit `textContent` und sicheren DOM-Aufrufen dargestellt, nie mit `innerHTML`.
- **Weitere Header:** `Content-Security-Policy` mit `default-src 'self'`, `X-Frame-Options: DENY`, `Referrer-Policy: no-referrer`.
- **Fehlermeldungen:** Interne Fehler werden nur serverseitig geloggt. Das Log enthält Methode, Pfad ohne Query, Status und Dauer – keine Cookies, Tokens oder Passwörter.
- **Kein TLS im Server:** Der Server spricht HTTP. Für HTTPS einen Reverse Proxy davorsetzen und `X-Forwarded-Proto: https` weitergeben.
- **Kein Virenscan:** Dateien werden nicht geprüft. Lädt nur Personen ein, denen du vertraust, oder nutze getrennte Netzwerke.

## Projektstruktur

```text
main.go                         Einstieg, Flags --config, --data-dir, --listen
internal/config/                Konfiguration, Live-Lesen, defaults.json einlesen
internal/users/                 Benutzer, bcrypt, users.json
internal/storage/               Dateioperationen, Pfadprüfung, Symlink-Schutz
internal/server/                HTTP, Handler, Sitzungen, Rate-Limits, Tests
web/                            Templates, CSS, JS (mit go:embed eingebettet)
module.json                     Modulbeschreibung (Schema-Version 1)
defaults.json                   Standardwerte der Konfiguration
systemd/oldpc2cloud-module-file-cloud.service
.github/workflows/release.yml   Tests, Linux-Build, Paket, SHA-256, Release
```

## Bauen und testen

```bash
go vet ./...
go test ./...
CGO_ENABLED=0 GOOS=linux GOARCH=amd64 go build -trimpath -ldflags "-s -w" -o file-cloud .
```

Das Linux-Binary ist statisch und läuft auf Debian amd64. Abhängigkeiten: nur die Standardbibliothek und `golang.org/x/crypto` (bcrypt). Kein Web-Framework.

## Veröffentlichen und im App Store installieren

Das Repository liegt unter `https://github.com/a043-source/File-Server` (Topics `module-os` und `oldpc2cloud`). Version 1.0.0 wurde als Release `v1.0.0` veröffentlicht, ebenso 1.0.1 (Standard-Port 80, Hinweis in der Beschreibung) und 1.0.2 (neues Design: Dateiliste mit persönlichem Ordner oben). Version 1.0.3 verhindert, dass der Browser altes CSS/JS aus dem Cache lädt. So veröffentlichst du eine neue Version:


1. Die Topics `module-os` und `oldpc2cloud` müssen im Repository gesetzt sein.
2. Lokal im Projektordner:

   ```bash
   git add .
   git commit -m "File Cloud 1.0.3"
   git push origin main
   ```

3. Tag passend zu `module.json` pushen:

   ```bash
   git tag v1.0.3
   git push origin v1.0.3
   ```

   `version` in `module.json`, Tag und Release-Name müssen zusammenpassen: `1.0.3` ↔ `v1.0.3`.

4. Der Workflow `.github/workflows/release.yml` läuft bei Tags `v*` (und manuell über „Run workflow“). Er prüft `go vet` und `go test`, baut das Linux-amd64-Binary, erzeugt `file-cloud-v1.0.3.tar.gz` und `file-cloud-v1.0.3.tar.gz.sha256` und legt ein Release an (kein Draft, kein Prerelease).
5. OldPC2Cloud starten, den App Store öffnen und höchstens 30 Sekunden warten. Dann bei File Cloud auf **Update** klicken.

### Inhalt des Modul-Pakets

```text
module.json
defaults.json
README.md
file-cloud                                  Kopie auf der obersten Ebene
bin/file-cloud                              gestartetes Binary (wird als 0755 installiert)
oldpc2cloud-module-file-cloud.service       systemd-Einheit
LICENSE                                     nur falls vorhanden
```

Der Installator macht nach den Modul-Regeln nur Dateien unter `bin/` oder `scripts/` und `.sh`-Dateien ausführbar; alle anderen werden als 0644 installiert. Deshalb startet die systemd-Einheit `/usr/share/oldpc2cloud/modules/file-cloud/bin/file-cloud`. Die Kopie `file-cloud` auf der obersten Ebene gehört zur geforderten Paketstruktur. Das Archiv enthält nur reguläre Dateien, keine Links, keine versteckten Dateien und keine Pfade, die den Ordner verlassen.

Die Einheit bindet standardmäßig an `:80` und läuft als root. Im Start-Log steht die Adresse, zum Beispiel `http://<server>`. Für einen anderen Port setze `listen_addr` in `config.json`, zum Beispiel `":8080"`, und starte den Dienst neu.
