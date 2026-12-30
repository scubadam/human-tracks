#!/usr/bin/env bash
set -euo pipefail

REPO_ROOT="$(cd "$(dirname "${BASH_SOURCE[0]}")/.." && pwd)"
cd "$REPO_ROOT"

if [[ -n "${NODE_BIN:-}" && -d "${NODE_BIN}" ]]; then
  export PATH="${NODE_BIN}:${PATH}"
fi

TASK="${1:-all}"

run_hygiene() {
  echo "=== [hygiene] PII/secrets scan & version parity ==="
  ./scripts/check-no-pii-secrets.sh

  if [[ -f ".devcontainer/.env" ]]; then
    # shellcheck disable=SC1091
    source .devcontainer/.env
    if ! grep -q "${GO_DEV_IMAGE}" Dockerfile; then
      if [[ "${GITHUB_ACTOR:-}" == "dependabot[bot]" ]]; then
        echo "WARN: Dockerfile bumped ahead of GO_DEV_IMAGE=${GO_DEV_IMAGE} in .devcontainer/.env; remember to sync .devcontainer/.env when merging."
      else
        echo "FAIL: Dockerfile does not match GO_DEV_IMAGE=${GO_DEV_IMAGE} in .devcontainer/.env"
        exit 1
      fi
    fi
    if [[ "${ANDROID_COMPILE_SDK}" == *.* ]]; then
      local sdk_major="${ANDROID_COMPILE_SDK%%.*}"
      local sdk_minor="${ANDROID_COMPILE_SDK#*.}"
      if ! grep -q "compileSdk = ${sdk_major}" android/app/build.gradle.kts || ! grep -q "compileSdkMinor = ${sdk_minor}" android/app/build.gradle.kts; then
        echo "FAIL: android/app/build.gradle.kts compileSdk/compileSdkMinor does not match ANDROID_COMPILE_SDK=${ANDROID_COMPILE_SDK}"
        exit 1
      fi
    elif ! grep -q "compileSdk = ${ANDROID_COMPILE_SDK}" android/app/build.gradle.kts; then
      echo "FAIL: android/app/build.gradle.kts compileSdk does not match ANDROID_COMPILE_SDK=${ANDROID_COMPILE_SDK}"
      exit 1
    fi
    echo "Version parity check PASSED (${GO_DEV_IMAGE}, Android SDK ${ANDROID_COMPILE_SDK})."
  fi
}

run_backend() {
  echo "=== [backend] Go unit/E2E tests (-race), static builds, Web UI JS tests, Helm lint ==="
  go test -v -race ./...

  CGO_ENABLED=0 GOOS=linux GOARCH=amd64 go build -trimpath -ldflags="-s -w" -o /tmp/human-tracks-amd64 ./cmd/human-tracks
  CGO_ENABLED=0 GOOS=linux GOARCH=arm64 go build -trimpath -ldflags="-s -w" -o /tmp/human-tracks-arm64 ./cmd/human-tracks
  CGO_ENABLED=0 GOOS=linux GOARCH=amd64 go build -trimpath -ldflags="-s -w" -o /tmp/mock-ecosystem-amd64 ./cmd/mock-ecosystem
  ls -lh /tmp/human-tracks-amd64 /tmp/human-tracks-arm64 /tmp/mock-ecosystem-amd64
  rm -f /tmp/human-tracks-amd64 /tmp/human-tracks-arm64 /tmp/mock-ecosystem-amd64

  node --test web/static/app_test.mjs
  helm lint charts/human-tracks
}

run_integration() {
  echo "=== [integration] Live multi-service ecosystem integration tests ==="
  go test -tags=integration -v -race ./tests/integration/...
}

detect_java_home() {
  if [[ -n "${JAVA_HOME:-}" && -x "${JAVA_HOME}/bin/javac" ]]; then
    echo "$JAVA_HOME"
    return
  fi
  for candidate in \
    /usr/lib/jvm/temurin-21* \
    /usr/lib/jvm/java-21* \
    /usr/lib/jvm/java-17*; do
    if [[ -d "$candidate" && -x "$candidate/bin/javac" ]]; then
      echo "$candidate"
      return
    fi
  done
  if command -v javac >/dev/null 2>&1; then
    dirname "$(dirname "$(readlink -f "$(command -v javac)")")"
  fi
}

detect_android_home() {
  for candidate in \
    "${ANDROID_HOME:-}" \
    "${ANDROID_SDK_ROOT:-}" \
    "/opt/android-sdk" \
    "${HOME}/.local/share/android-sdk"; do
    if [[ -n "$candidate" && -d "$candidate" ]]; then
      echo "$candidate"
      return
    fi
  done
}

run_android() {
  echo "=== [android] Kotlin unit tests, Robolectric tests, Lint & Debug APK ==="
  local jh ah
  jh="$(detect_java_home)"
  if [[ -z "$jh" ]]; then
    echo "FAIL: No JDK containing bin/javac found."
    exit 1
  fi
  ah="$(detect_android_home)"
  if [[ -z "$ah" ]]; then
    echo "FAIL: No Android SDK directory found."
    exit 1
  fi
  export JAVA_HOME="$jh"
  export PATH="${JAVA_HOME}/bin:${PATH}"
  export ANDROID_HOME="$ah"
  export ANDROID_SDK_ROOT="$ah"

  (cd android && ./gradlew --no-daemon testDebugUnitTest lintDebug assembleDebug assembleDebugAndroidTest)
  ls -lh android/app/build/outputs/apk/debug/app-debug.apk
}

run_android_emulator() {
  echo "=== [android-emulator] Instrumented tests on real Android emulator ==="
  local jh ah
  jh="$(detect_java_home)"
  if [[ -z "$jh" ]]; then
    echo "FAIL: No JDK containing bin/javac found."
    exit 1
  fi
  ah="$(detect_android_home)"
  if [[ -z "$ah" ]]; then
    echo "FAIL: No Android SDK directory found."
    exit 1
  fi
  export JAVA_HOME="$jh"
  export ANDROID_HOME="$ah"
  export ANDROID_SDK_ROOT="$ah"
  export PATH="${JAVA_HOME}/bin:${ANDROID_HOME}/emulator:${ANDROID_HOME}/platform-tools:${ANDROID_HOME}/cmdline-tools/latest/bin:${PATH}"

  EMU_PID=""
  cleanup_emulator() {
    if [[ -n "${EMU_PID:-}" ]] && kill -0 "${EMU_PID}" 2>/dev/null; then
      adb emu kill >/dev/null 2>&1 || kill "${EMU_PID}" >/dev/null 2>&1 || true
      wait "${EMU_PID}" >/dev/null 2>&1 || true
    fi
  }
  trap cleanup_emulator EXIT

  local connected
  connected="$(adb devices | awk 'NR>1 && $2=="device" {print $1}' | head -n 1 || true)"
  if [[ -z "$connected" ]]; then
    if [[ ! -e /dev/kvm ]]; then
      echo "FAIL: No connected Android device/emulator found and /dev/kvm is unavailable."
      exit 1
    fi
    local avd="${AVD_NAME:-human-tracks-api35}"
    echo "Starting headless emulator AVD=${avd}..."
    emulator -avd "$avd" -no-window -gpu swiftshader_indirect -no-snapshot -noaudio -no-boot-anim -wipe-data >/tmp/human-tracks-emulator.log 2>&1 &
    EMU_PID=$!

    adb wait-for-device
    local deadline=$((SECONDS + 180))
    while true; do
      local booted
      booted="$(adb shell getprop sys.boot_completed 2>/dev/null | tr -d '\r' || true)"
      if [[ "$booted" == "1" ]]; then
        break
      fi
      if (( SECONDS >= deadline )); then
        echo "FAIL: Timed out waiting for emulator boot."
        tail -n 50 /tmp/human-tracks-emulator.log || true
        exit 1
      fi
      sleep 2
    done
    adb shell settings put global window_animation_scale 0 || true
    adb shell settings put global transition_animation_scale 0 || true
    adb shell settings put global animator_duration_scale 0 || true
  else
    echo "Using already-connected Android device/emulator: ${connected}"
  fi

  (cd android && ./gradlew --no-daemon connectedDebugAndroidTest)
}

run_android_screenshots() {
  echo "=== [android-screenshots] Capture Android doc screenshots via am instrument ==="
  local jh ah
  jh="$(detect_java_home)"
  if [[ -z "$jh" ]]; then
    echo "FAIL: No JDK containing bin/javac found."
    exit 1
  fi
  ah="$(detect_android_home)"
  if [[ -z "$ah" ]]; then
    echo "FAIL: No Android SDK directory found."
    exit 1
  fi
  export JAVA_HOME="$jh"
  export ANDROID_HOME="$ah"
  export ANDROID_SDK_ROOT="$ah"
  export PATH="${JAVA_HOME}/bin:${ANDROID_HOME}/platform-tools:${PATH}"

  local connected
  connected="$(adb devices | awk 'NR>1 && $2=="device" {print $1}' | head -n 1 || true)"
  if [[ -z "$connected" ]]; then
    echo "FAIL: No connected Android device/emulator found."
    exit 1
  fi

  local out_dir="${ANDROID_SCREENSHOTS_OUT:-build/doc-screenshots-android}"
  (cd android && ./gradlew --no-daemon installDebug installDebugAndroidTest)
  local instr_out
  instr_out="$(adb shell am instrument -w -e class io.github.scubadam.humantracks.DocScreenshotInstrumentedTest io.github.scubadam.humantracks.test/androidx.test.runner.AndroidJUnitRunner)"
  printf '%s\n' "${instr_out}"
  if ! printf '%s\n' "${instr_out}" | grep -q "OK (1 test)"; then
    echo "FAIL: DocScreenshotInstrumentedTest did not report OK (1 test)"
    exit 1
  fi
  rm -rf "${out_dir}" && mkdir -p "${out_dir}"
  adb pull /sdcard/Android/data/io.github.scubadam.humantracks/files/doc-screenshots/. "${out_dir}/"
  ls -la "${out_dir}/"
}

run_web_screenshots() {
  echo "=== [web-screenshots] Capture Web UI screenshots via mock-ecosystem & headless Chrome ==="
  local pw_dir="${PLAYWRIGHT_DIR:-/tmp/ht-playwright}"
  local out_dir="${WEB_SCREENSHOTS_OUT:-build/doc-screenshots-web}"
  if [[ ! -d "${pw_dir}/node_modules/playwright-core" ]]; then
    mkdir -p "${pw_dir}"
    npm --prefix "${pw_dir}" install --no-save playwright-core@1.51.0
  fi
  PLAYWRIGHT_MODULE_DIR="${pw_dir}/node_modules/playwright-core" \
    node scripts/capture-web-screenshots.mjs --out-dir "${out_dir}"
}

run_live_canary_go() {
  echo "=== [live-canary-go] Live community feeds & MusicBrainz contract canary (Go) ==="
  go test -tags=live -count=1 -v -timeout 5m ./tests -run TestLiveUpstreamCanary
}

run_live_canary_android() {
  echo "=== [live-canary-android] Live community feeds & MusicBrainz contract canary (Android) ==="
  local jh ah
  jh="$(detect_java_home)"
  if [[ -z "$jh" ]]; then
    echo "FAIL: No JDK containing bin/javac found."
    exit 1
  fi
  ah="$(detect_android_home)"
  if [[ -z "$ah" ]]; then
    echo "FAIL: No Android SDK directory found."
    exit 1
  fi
  export JAVA_HOME="$jh"
  export PATH="${JAVA_HOME}/bin:${PATH}"
  export ANDROID_HOME="$ah"
  export ANDROID_SDK_ROOT="$ah"

  (cd android && HUMAN_TRACKS_LIVE_TESTS=1 ./gradlew --no-daemon :app:testDebugUnitTest --rerun --tests io.github.scubadam.humantracks.LiveUpstreamCanaryTest)
}

case "$TASK" in
  hygiene)
    run_hygiene
    ;;
  backend)
    run_backend
    ;;
  integration)
    run_integration
    ;;
  android)
    run_android
    ;;
  android-emulator)
    run_android_emulator
    ;;
  android-screenshots)
    run_android_screenshots
    ;;
  live-canary-go)
    run_live_canary_go
    ;;
  live-canary-android)
    run_live_canary_android
    ;;
  web-screenshots)
    run_web_screenshots
    ;;
  live-canary)
    run_live_canary_go
    run_live_canary_android
    ;;
  all)
    run_hygiene
    run_backend
    run_integration
    run_android
    ;;
  *)
    echo "Usage: $0 {hygiene|backend|integration|android|android-emulator|android-screenshots|web-screenshots|live-canary|live-canary-go|live-canary-android|all}"
    exit 2
    ;;
esac
