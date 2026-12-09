# Tomoshi Android shell

A minimal plain-framework Android app that runs the real Tomoshibi API
on-device. The Go server (`packages/api/internal/app`, wrapped by
`packages/api/mobile`) is compiled into `tomoshi.aar` with gomobile bind and
loaded via JNI; `TomoshiService` starts it in a foreground service and
`MainActivity` is the start/stop/dashboard shell. No AndroidX, no Compose.

## Build

Prerequisites: JDK 21, Go 1.25.x, Android SDK platform 36 + build-tools 36,
NDK `29.0.14206865` (`$HOME/Android/Sdk/ndk/29.0.14206865` by default), and
gomobile/gobind installed **from the pin in `packages/api/go.mod`**:

```bash
PIN=v0.0.0-20260821151724-5c0595f4cdbb   # newest x/mobile with go <= 1.25
go install golang.org/x/mobile/cmd/gomobile@$PIN
go install golang.org/x/mobile/cmd/gobind@$PIN
```

Then one command binds the AAR and builds the debug APK:

```bash
packages/android/build-apk.sh
# -> packages/android/app/build/outputs/apk/debug/app-debug.apk
```

`build-apk.sh` runs `gomobile bind -target=android/arm64,android/amd64
-androidapi=24 -javapkg dev.tomoshi` from `packages/api` (gobind appends the
Go package name, yielding `dev.tomoshi.mobile.Mobile`), then
`./gradlew assembleDebug -x test`, and prints the APK path, size and SHA-256.
The AAR and build outputs are gitignored; the APK is debug-signed.

## Security defaults

- **Loopback by default.** The server binds `127.0.0.1` unless LAN-necessary.
- **LAN requires a key.** `bindLAN` on `0.0.0.0` is refused by `internal/app`
  without an API key. The mobile wrapper never sets the desktop-only
  `AllowUnauthenticatedLAN` opt-in; the activity keeps the LAN switch
  disabled until the API-key field is non-empty.
- **API key storage gap.** The key is persisted in MODE_PRIVATE prefs and is
  NOT encrypted yet; see the `TODO[security]: Keystore-wrap` comments in
  `MainActivity.java`. Treat anyone with the app-private prefs as holding
  the key.
- The foreground service runs as `specialUse` with the user-visible subtype
  text, and its notification carries a Stop action. Nothing auto-starts on
  boot.

## Known gaps

- **Static-only scraping on device.** The mobile wrapper sets
  `EnableChromedp=false` (there is no Chrome binary an Android app may exec),
  so dynamic rendering, screenshots and stealth search are unavailable;
  smart mode stays on the static Colly path.
- **arm64 device unproven.** Stage 2 is a host-build proof only: the AAR
  binds for arm64+amd64 and the APK assembles, but no emulator/device run
  has happened in this stage (the lead runs the device stage next).
- **Keystore TODO** above.
- No Redis-backed crawl/batch/monitor on device (worker and crawl are off);
  cache is in-process only via the nil-Redis path.
