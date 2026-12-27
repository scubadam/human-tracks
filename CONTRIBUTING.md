# Contributing to human-tracks

Thank you for contributing!

## Rules & Hygiene

- **No secrets or PII:** Never commit tokens, API keys, private LAN IP addresses, personal email addresses, or local filesystem paths. Use RFC 5737 documentation IPs (`192.0.2.x`, `198.51.100.x`) and `.example.local` hostnames in examples and tests.
- **No telemetry or proprietary SDKs:** Keep the Android app 100% FOSS / free of `com.google.android.gms` dependencies.
- **Strict Notification Privacy:** `TrackGuardNotificationService.onNotificationPosted` must remain a no-op. Only bind `MediaController` callbacks to explicitly selected music packages.

## Running Checks Locally or in DevContainers

Open the repo in any DevContainer profile under `.devcontainer/` (Full-Stack, Backend, or Android) and run the same script used by GitHub Actions CI:

```bash
./scripts/ci-run.sh all
```

Or run individual stages:

```bash
./scripts/ci-run.sh hygiene
./scripts/ci-run.sh backend
./scripts/ci-run.sh integration   # Uses mock-ecosystem in Compose or spawns it on loopback locally
./scripts/ci-run.sh android
```

Keep `.devcontainer/.env` as the single source of truth for toolchain and base image versions across DevContainers, `Dockerfile`, `android/app/build.gradle.kts`, and CI.

## License

By submitting a pull request, you agree that your contribution will be licensed under the [AGPL-3.0](LICENSE) license.
