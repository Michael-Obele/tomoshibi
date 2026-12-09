#!/usr/bin/env bash
set -euo pipefail

SCRIPT_DIR="$(cd "$(dirname "${BASH_SOURCE[0]}")" && pwd)"
REPO_ROOT="$(cd "${SCRIPT_DIR}/../.." && pwd)"

# Must match the x/mobile pin in packages/api/go.mod (tool directives).
PIN=v0.0.0-20260821151724-5c0595f4cdbb
export ANDROID_NDK_HOME="${ANDROID_NDK_HOME:-$HOME/Android/Sdk/ndk/29.0.14206865}"
# Install the pinned tools and put them first on PATH, never trust a stale copy.
export PATH="$HOME/go/bin:$PATH"
go install "golang.org/x/mobile/cmd/gomobile@${PIN}"
go install "golang.org/x/mobile/cmd/gobind@${PIN}"

# First run creates the gomobile cache; harmless on later runs.
gomobile init

cd "${REPO_ROOT}/packages/api"
# libs/ is gitignored generated output; a fresh checkout does not have it.
mkdir -p "${SCRIPT_DIR}/app/libs"
gomobile bind -target=android/arm64,android/amd64 -androidapi=24 -javapkg dev.tomoshi -o ../android/app/libs/tomoshi.aar ./mobile

cd "${REPO_ROOT}/packages/android"
MODE="${1:-debug}"
if [ "${MODE}" = "release" ]; then
  ./gradlew assembleRelease bundleRelease -x test
  APK="${SCRIPT_DIR}/app/build/outputs/apk/release/app-release.apk"
  AAB="${SCRIPT_DIR}/app/build/outputs/bundle/release/app-release.aab"
else
  ./gradlew assembleDebug -x test
  APK="${SCRIPT_DIR}/app/build/outputs/apk/debug/app-debug.apk"
  AAB=""
fi

echo "APK: ${APK}"
echo "Size: $(stat -c%s "${APK}") bytes"
echo "SHA256: $(sha256sum "${APK}" | awk '{print $1}')"
if [ -n "${AAB}" ] && [ -f "${AAB}" ]; then
  echo "AAB: ${AAB}"
  echo "Size: $(stat -c%s "${AAB}") bytes"
  echo "SHA256: $(sha256sum "${AAB}" | awk '{print $1}')"
fi
