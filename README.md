<p align="center">
  <img src="docs/images/logo.svg" width="280" alt="human-tracks — Real Artists, Zero AI Slop">
</p>

# human-tracks

Open-source, local-first AI music filter and auto-skipper for **Android Auto**, **YouTube Music**, **Google Home / Nest Cast speakers**, and **Home Assistant**.

Keep using the **official YouTube Music app** with your paid Premium account—no unofficial API clients, no ads, no closed-source notification listeners, no telemetry, and no PII collection.

---

## Why `human-tracks`? (Motivation & Alternatives Considered)

Autoplay and radio mixes are a great way to discover new bands—until algorithmic queues slip in mass-uploaded, fully AI-generated tracks. Skipping flagged tracks within the first couple of seconds (well before the 30-second streaming royalty threshold) keeps discovery human-first across **both** your car (**Android Auto**) and home (**Google Home / Nest Cast speakers** and **Home Assistant**), while letting you keep your paid **YouTube Premium** subscription on the **official YouTube Music app**.

### Alternatives Considered

| Approach | Examples | Pros | Why `human-tracks` Instead |
| :--- | :--- | :--- | :--- |
| **Unofficial third-party YouTube Music clients** | [SimpMusic](https://github.com/maxrave-dev/SimpMusic) | Open-source, Android Auto support, built-in `AiSList` radio skip toggle | Replaces the official app using reverse-engineered `InnerTube` stream extraction (prone to periodic `poToken`/cipher breakage and unofficial-client ToS risk on paid Google accounts); requires Android Auto `Unknown sources` / Shizuku spoofing; static blocklists only; does not cover voice-started **Google Home / Nest** playback. |
| **Desktop browser extensions** | [YTM-AI-Artist-Song-Blocker](https://github.com/firemountainpeak-lang/YTM-AI-Artist-Song-Blocker), `spotify-ai-blocker` | Simple install for desktop web listening | Desktop browser only—cannot run on **Android Auto**, mobile apps, or **Google Home Cast** speakers. |
| **Closed-source Android sidecars** | *SkipIfFake* | Proves `NotificationListenerService` works smoothly alongside official streaming apps | Proprietary, ad-supported, and sends listening metadata to a closed cloud backend while holding Android's broad notification-listener permission. |
| **Community blocklist datasets** | [mankidev/aimusic-blocklist](https://github.com/mankidev/aimusic-blocklist), [Override92/AiSList](https://github.com/Override92/AiSList), [xoundbyte/soul-over-ai](https://github.com/xoundbyte/soul-over-ai) | Vital open, community-curated datasets of AI channels | Raw data feeds only—not end-user enforcement apps. **`human-tracks` consumes these feeds directly** and layers homonym protection and configurable heuristics on top. |

`human-tracks` fills that gap as a **purely additive FOSS sidecar**: you keep the official YouTube Music app and Premium experience untouched (zero unofficial stream scraping, zero Play Services, auditable no-op `onNotificationPosted`), while gaining an optional self-hosted Go server so **Android Auto and Google Home speakers share one configurable allow/block/heuristic engine** with pre-2023 MusicBrainz human-homonym protection.

---

## Architecture

```mermaid
flowchart LR
    subgraph Mobile["Android Phone & Android Auto"]
        YTM["Official YouTube Music App"]
        APK["human-tracks Android Sidecar<br/>(MediaSession Callback Only)"]
        YTM -->|"MediaMetadata"| APK
        APK -->|"skipToNext / Thumbs-Down"| YTM
    end

    subgraph Home["Optional Self-Hosted Go Server"]
        SRV["human-tracks Server<br/>(REST API + Embedded Web UI)"]
        CAST["CastV2 + mDNS Watcher"]
        HA["Home Assistant WS Bridge"]
        SPEAKER["Google Home / Nest Speakers"]
        CAST <-->|"TLS :8009 QUEUE_UPDATE"| SPEAKER
        HA <-->|"media_player.media_next_track"| SPEAKER
    end

    subgraph Sources["Public Metadata & Community Lists"]
        FEEDS["mankidev / soul-over-ai / AiSList"]
        MB["MusicBrainz API (Homonym Protection)"]
        YTMETA["Public YTMusic Metadata"]
    end

    APK -.->|"Optional /api/v1/check<br/>(auto-fallback on-device)"| SRV
    APK --> FEEDS
    APK --> MB
    SRV --> FEEDS
    SRV --> MB
    SRV --> YTMETA
```

### How Track Verification Works (Verdict Flow)

Every track passes through the same deterministic precedence order on Android and the self-hosted Go server:

```mermaid
flowchart TD
    START(["Track Metadata Event"]) --> ALLOW["User Allowlist / Verified-Human Feeds"]
    ALLOW -- "Match" --> V_ALLOW_1(["ALLOW (user_allowlist / community_allowlist_feed)"])
    ALLOW -- "No match" --> BLOCK["User Blocklist"]
    BLOCK -- "Match" --> V_SKIP_1(["SKIP (user_blocklist)"])
    BLOCK -- "No match" --> SRV["Optional Self-Hosted Server (/api/v1/check)"]
    SRV -- "Reachable" --> V_SRV(["Server Verdict (caches verified humans locally)"])
    SRV -- "Blank / Offline" --> DISC["AI Disclosure Pattern Check (RE2)"]
    DISC -- "Match" --> V_SKIP_2(["SKIP (ai_disclosure_tag)"])
    DISC -- "No match" --> CHAN["Exact Channel ID Blocklist"]
    CHAN -- "Match" --> V_SKIP_3(["SKIP (community_blocklist_channel)"])
    CHAN -- "No match" --> V_CACHE["Permanent verified_humans SQLite Cache"]
    V_CACHE -- "All artists cached" --> V_ALLOW_2(["ALLOW (verified_human_cached)"])
    V_CACHE -- "Cache miss" --> ARTIST["Community AI Blocklist Artist Name"]
    ARTIST -- "Match" --> HOM["Homonym Guard: pre-2023 and non-AI on MusicBrainz?"]
    HOM -- "Yes" --> V_ALLOW_3(["Cache & ALLOW (protected_human_homonym)"])
    HOM -- "No / Disabled" --> V_SKIP_4(["SKIP (community_blocklist_artist)"])
    ARTIST -- "No match" --> MODE{"Detection Mode"}
    MODE -- "blocklist_only" --> V_ALLOW_4(["ALLOW (blocklist_only_allow_unlisted)"])
    MODE -- "conservative" --> V_ALLOW_5(["ALLOW immediately + async background MusicBrainz enrich"])
    MODE -- "strict" --> MB_SYNC["MusicBrainz Check (pre-2023 or trusted music/touring links, non-AI)"]
    MB_SYNC -- "Verified" --> V_ALLOW_6(["Cache & ALLOW (verified_human_footprint)"])
    MB_SYNC -- "Unverified / AI-tagged" --> V_SKIP_5(["SKIP (strict_unverified_artist)"])
```

---

## Key Features

- **Works natively with Android Auto:** The Android APK runs as a lightweight sidecar alongside the official YouTube Music app—no Android Auto developer hacks or Shizuku installer spoofing required.
- **Privacy-first by construction:**
  - Zero telemetry, zero analytics, zero Google Play Services (`com.google.android.gms`) dependencies.
  - `onNotificationPosted` is an intentional no-op: the Android app **never** reads chat, email, or system notification text. It only binds `MediaController` callbacks to your explicitly selected music packages (default: `com.google.android.apps.youtube.music`).
- **Google Home / Nest Speaker support (Go Server):**
  - Direct LAN **CastV2 + mDNS** watcher discovers speakers automatically (`_googlecast._tcp.local.`) and sends `QUEUE_UPDATE (jump: 1)` when an AI track starts playing.
  - Optional **Home Assistant WebSocket** bridge monitors `media_player.*` entities and invokes `media_player.media_next_track`.
- **Configurable lists & detection logic:**
  - Modes: `conservative` (default: skip only on positive AI signals), `strict` (require MusicBrainz human footprint or allowlist), and `blocklist_only` (100% offline checks).
  - Actions: `skip_only` (default) or opt-in `thumbs_down_and_skip` on Android (invokes YouTube Music's `PlaybackState.CustomAction` dislike button with automatic `skipToNext()` fallback).
  - Built-in **human homonym protection**: prevents skipping established pre-2023 human bands that happen to share a name with a newly created AI channel.
  - **Loop protection (`SkipGuard`)**: per-device track deduplication and rapid consecutive-skip circuit breaker.
  - Real-time community feed sync (`mankidev/aimusic-blocklist`, `xoundbyte/soul-over-ai`, `Override92/AiSList`), plus custom feed URLs, user allow/block artists, channel IDs (`UC...`), `@handles`, and regex patterns.
  - Optional pluggable **webhook classifier** (`WEBHOOK_VERDICT_URL`) if you want to connect your own local LLM or script.

---

## Screenshots

Screenshots automatically adapt to your GitHub light or dark theme.

### Android Sidecar (Phone & Android Auto)

| Dashboard | Lists & Feeds | Policy & Server |
| :---: | :---: | :---: |
| <picture><source media="(prefers-color-scheme: dark)" srcset="docs/images/screenshots/android-dashboard-dark.png"><source media="(prefers-color-scheme: light)" srcset="docs/images/screenshots/android-dashboard-light.png"><img src="docs/images/screenshots/android-dashboard-dark.png" width="250" alt="Android Dashboard"></picture> | <picture><source media="(prefers-color-scheme: dark)" srcset="docs/images/screenshots/android-lists-dark.png"><source media="(prefers-color-scheme: light)" srcset="docs/images/screenshots/android-lists-light.png"><img src="docs/images/screenshots/android-lists-dark.png" width="250" alt="Android Lists and Feeds"></picture> | <picture><source media="(prefers-color-scheme: dark)" srcset="docs/images/screenshots/android-policy-dark.png"><source media="(prefers-color-scheme: light)" srcset="docs/images/screenshots/android-policy-light.png"><img src="docs/images/screenshots/android-policy-dark.png" width="250" alt="Android Policy and Server"></picture> |

### Self-Hosted Web UI (Google Home Cast & Home Assistant)

<p align="center">
  <picture>
    <source media="(prefers-color-scheme: dark)" srcset="docs/images/screenshots/web-dashboard-dark.png">
    <source media="(prefers-color-scheme: light)" srcset="docs/images/screenshots/web-dashboard-light.png">
    <img src="docs/images/screenshots/web-dashboard-dark.png" width="820" alt="Self-Hosted Web UI Dashboard">
  </picture>
</p>

> *Generated deterministically from automated tests using mock data (zero PII) via the `Refresh Docs Screenshots` workflow (`./scripts/ci-run.sh android-screenshots` and `./scripts/ci-run.sh web-screenshots`).*

---

## Quick Start

### 1. Android APK (Standalone — Android Auto & YouTube Music)

1. Download the signed `human-tracks-android.apk` from **GitHub Releases** (or grab a development `human-tracks-debug-apk` artifact from **GitHub Actions**, or build locally with `cd android && ./gradlew assembleDebug`).
2. Install the APK on your Android phone and open **human-tracks**.
3. Tap **Grant Notification Access** and enable **human-tracks Media Session Guard**. *(On Android 13+/14+, if the toggle is greyed out for a sideloaded APK, first open **Settings → Apps → human-tracks → ⋮ → Allow restricted settings**.)*
4. Open **Lists & Feeds → Sync Feeds Now** to pull the latest community AI blocklists onto your device.
5. Play YouTube Music normally in your car via **Android Auto**!
6. *(Optional)* Under **Policy & Server**, enter your self-hosted Go server URL (e.g., `http://192.0.2.10:8080`) to share cache, policies, and speaker history. When driving away from home, the app seamlessly falls back to on-device evaluation.

### 2. Go Server (Google Home Speakers, Web UI & Shared Cache)

Copy `.env.example` / `config.example.yaml` and run via binary, Docker, or Helm:

```bash
# Run from source
go run ./cmd/human-tracks --config config.example.yaml

# Or run the container (with --network host for LAN Cast mDNS discovery)
mkdir -p data && chown 65532:65532 data
docker run -d --name human-tracks \
  --network host \
  -v $(pwd)/data:/data \
  ghcr.io/scubadam/human-tracks:latest
```

Open `http://localhost:8080` to test any artist, inspect verdict reasoning, edit allow/block lists, change policy modes, sync community feeds, or view/clear history.

### 3. Home Assistant Bridge (Optional)

Set `HA_URL` and `HA_TOKEN` (a Home Assistant Long-Lived Access Token) in your environment or `config.yaml`:

```bash
HA_URL=http://homeassistant.example.local:8123 \
HA_TOKEN=replace-with-home-assistant-long-lived-token \
./human-tracks
```

---

## REST API Reference

When `HUMAN_TRACKS_API_TOKEN` is set, include `Authorization: Bearer <token>` on all `/api/v1/*` requests (`/healthz` stays open).

| Method | Endpoint | Description |
| :--- | :--- | :--- |
| `GET` | `/healthz` | Liveness/readiness check |
| `POST` | `/api/v1/check` | Evaluate a track (`artist`, `title`, `album`, `channel_id`, `source`, `device_name`) |
| `GET` | `/api/v1/status` | Active policy, feed counts, cache size, Cast & HA status |
| `GET` / `PUT` | `/api/v1/policy` | Read or update detection mode, action, thresholds, and disclosure rules |
| `GET` | `/api/v1/lists` | View user allowlist and blocklist |
| `POST` / `DELETE` | `/api/v1/lists/allow` | Add or remove `{ "kind": "artist\|channel_id\|pattern", "value": "..." }` |
| `POST` / `DELETE` | `/api/v1/lists/block` | Add or remove `{ "kind": "artist\|channel_id\|pattern", "value": "..." }` |
| `POST` | `/api/v1/feeds/sync` | Force immediate community feed refresh |
| `GET` / `DELETE` | `/api/v1/history` | View or wipe bounded detection history |

---

## Development, DevContainers & Mock Ecosystem Testing

All local builds, DevContainers, and GitHub Actions CI jobs share the exact same image versions from [`.devcontainer/.env`](.devcontainer/.env) and execute through [`scripts/ci-run.sh`](scripts/ci-run.sh).

### DevContainer Profiles

| Profile | Config | Includes |
| :--- | :--- | :--- |
| **Full-Stack (default)** | `.devcontainer/devcontainer.json` | Go 1.27, JDK 21, Android SDK 37.2, Node 22, Helm 3.17 + `mock-ecosystem` |
| **Backend** | `.devcontainer/backend/devcontainer.json` | Go 1.27, Node 22, Helm 3.17 + `mock-ecosystem` |
| **Android** | `.devcontainer/android/devcontainer.json` | JDK 21, Android SDK 37.2 + `mock-ecosystem` |
| **Android Emulator** | `.devcontainer/android-emulator/devcontainer.json` | JDK 21, Android SDK 37.2, headless API 35 `aosp_atd` AVD (`/dev/kvm`) |

### Built-In `mock-ecosystem` Service

Every DevContainer starts [`cmd/mock-ecosystem`](cmd/mock-ecosystem/main.go), a self-contained mock stack with:
- **HTTP upstream & test control API (`:8081`):** deterministic `mankidev_json`, `soul_over_ai_json`, and `aislist_txt` feeds, MusicBrainz v2 API, YouTube Music `WEB_REMIX` metadata, verdict webhook, plus `/mock/reset`, `/mock/cast/play`, `/mock/cast/skips`, `/mock/ha/play`, and `/mock/ha/skips`.
- **TLS CastV2 mock speaker (`:8009`):** accepts TLS CastV2 frames, answers `PING`/`PONG`, broadcasts live `MEDIA_STATUS` tracks, and records `QUEUE_UPDATE (jump: 1)` skip commands.
- **Mock Home Assistant WebSocket server (`:8123`):** implements `/api/websocket` auth, pushes live `state_changed` events, and records `media_player.media_next_track` service calls.

### Running the Unified Runner

```bash
# Run everything (hygiene, backend, live integration, android)
./scripts/ci-run.sh all

# Or run individual stages
./scripts/ci-run.sh hygiene
./scripts/ci-run.sh backend
./scripts/ci-run.sh integration
./scripts/ci-run.sh android
./scripts/ci-run.sh android-emulator
./scripts/ci-run.sh android-screenshots
./scripts/ci-run.sh web-screenshots
```

To run the exact CI Compose stack locally:

```bash
docker compose --env-file .devcontainer/.env -f .devcontainer/docker-compose.dev.yml up -d --build mock-ecosystem backend
docker compose --env-file .devcontainer/.env -f .devcontainer/docker-compose.dev.yml exec backend ./scripts/ci-run.sh integration
```

---

## Privacy & Security

- **No analytics, tracking, crash reporting, or remote backend operated by this project.**
- Outside `blocklist_only` mode, the server and Android app send the currently playing artist name directly to `musicbrainz.org` (and, on the server, unauthenticated `music.youtube.com` `WEB_REMIX` public metadata endpoints) to protect human homonyms and detect release-farm channels. Switch to `blocklist_only` mode for 100% offline per-track checks.
- Brand assets (SVG + PNG) are generated deterministically via [`scripts/generate-brand-assets.py`](scripts/generate-brand-assets.py): `docs/images/logo.{svg,png}`, `docs/images/icon.svg`, `docs/images/social_preview.{svg,png}` (`1280x640` GitHub social preview), and `web/static/icons/*`.
- Track verdicts and history stay strictly inside your local `data/human-tracks.db` SQLite database (server, with automatic one-time migration from legacy `state.json`) or app-private SQLite database `human_tracks.db` (Android, with optional 24-hour background auto-sync via `JobScheduler` and automatic migration from legacy JSON caches), with one-click clearing and a `keep_history: false` option.
- The Go server defaults to listening on `127.0.0.1:8080` and enforces Go's `CrossOriginProtection` plus `Content-Type: application/json` checks; when running on a LAN/container (`HUMAN_TRACKS_LISTEN=:8080`), set `HUMAN_TRACKS_API_TOKEN` or enable optional OIDC SSO (`OIDC_ISSUER_URL`, `OIDC_CLIENT_ID`, `OIDC_REDIRECT_URL`, optional `OIDC_CLIENT_SECRET`) with self-service revocable API keys stored as SHA-256 hashes in SQLite.
- Android's `network_security_config.xml` forces HTTPS for `musicbrainz.org`, `github.com`, `githubusercontent.com`, and `youtube.com`, while allowing plaintext HTTP only so users can connect to a local LAN server; use a TLS reverse proxy if exposing the server outside your home network.
- Official release APKs (`human-tracks-android.apk`) are signed with Subject DN `CN=human-tracks, OU=Open Source, O=scubadam, C=XX` and public SHA-256 certificate fingerprint `C1:2F:6D:28:C4:D1:47:31:B5:8B:B9:A8:6B:C5:5B:CA:DE:CC:74:2F:A4:AE:13:93:9A:6B:42:27:EE:5F:70:D4`. Verify downloaded APKs offline with `apksigner verify --print-certs human-tracks-android.apk`.
- See [CONTRIBUTING.md](CONTRIBUTING.md) before opening a pull request.

## License

Released under the [GNU Affero General Public License v3.0 (AGPL-3.0)](LICENSE).
