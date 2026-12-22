#!/usr/bin/env bash
# Builds NoodleSetup.exe (x64 and ARM64) from source. Needs only Go (1.21+).
# Cross-compiles from any OS. REPO=owner/name sets which GitHub repository the app checks for updates.
set -euo pipefail
cd "$(dirname "$0")"
VERSION="${VERSION:-0.11.3}"
REPO="${REPO:-$(git remote get-url origin 2>/dev/null | sed -E 's#.*github\.com[:/]+([^/]+/[^/.]+)(\.git)?$#\1#' || true)}"

echo "== tests (portable parts)"
go test -count=1 ./internal/hooks ./internal/engine ./internal/store ./internal/webui ./internal/update ./internal/settingsapi ./internal/achievements

mkdir -p dist cmd/noodle-setup/payload
LD="-s -w -H windowsgui -X main.version=$VERSION -X noodle/internal/update.Repo=$REPO"
for ARCH in amd64 arm64; do
  echo "== windows/$ARCH"
  export GOOS=windows GOARCH=$ARCH CGO_ENABLED=0
  go build -trimpath -ldflags "$LD" -o "dist/noodle-$ARCH.exe" ./cmd/noodle
  cp "dist/noodle-$ARCH.exe" cmd/noodle-setup/payload/noodle.exe
  OUT="dist/NoodleSetup-$ARCH.exe"
  [ "$ARCH" = amd64 ] && OUT="dist/NoodleSetup.exe"
  go build -trimpath -ldflags "$LD" -o "$OUT" ./cmd/noodle-setup
  (cd dist && sha256sum "$(basename "$OUT")" > "$(basename "$OUT").sha256")
  ls -la "$OUT"
done
unset GOOS GOARCH CGO_ENABLED
: > cmd/noodle-setup/payload/noodle.exe
echo "done: dist/"
