#!/usr/bin/env bash
# Validate the npm channel without publishing: build every platform target
# from source, run the assemble script against a scratch copy, and
# `npm pack --dry-run` every package. Runs in CI (editors job) and locally.
# Requires: go, node >= 18. Refuses to publish — nothing here runs npm publish.
set -euo pipefail
cd "$(dirname "$0")/.."

VERSION="$(tr -d '[:space:]' < VERSION)"
if [[ ! "$VERSION" =~ ^[0-9]+\.[0-9]+\.[0-9]+(-[0-9A-Za-z.-]+)?$ ]]; then
  echo "invalid VERSION: $VERSION" >&2; exit 1
fi

work="$(mktemp -d)"
trap 'rm -rf "$work"' EXIT
dist="$work/dist"; mkdir -p "$dist"

build_one() { # goos goarch outpath
  CGO_ENABLED=0 GOOS="$1" GOARCH="$2" go build -trimpath -o "$3" ./cmd/reflect
}
# GoReleaser-style layout the assemble script expects:
# dist/reflect_<os>_<arch>_<level>/<binary>
declare -A levels=( [amd64]=v1 [arm64]=v8.0 )
for goos in linux darwin windows; do
  for goarch in amd64 arm64; do
    bin=reflect; [[ "$goos" == windows ]] && bin=reflect.exe
    mkdir -p "$dist/reflect_${goos}_${goarch}_${levels[$goarch]}"
    build_one "$goos" "$goarch" "$dist/reflect_${goos}_${goarch}_${levels[$goarch]}/$bin"
  done
done

# Assemble on a copy: the script rewrites package.json versions in place and
# reads VERSION from its parent (npmRoot/..), so copy that too.
cp -R npm "$work/npm"
cp VERSION "$work/VERSION"
(cd "$work/npm/reflect" && DIST_ROOT="$dist" node scripts/assemble-platform-packages.js)

# Every package must be packable and must not carry `private` (the publish
# gate is the npm-publish workflow's trusted-publishing config, not a
# committed flag).
for pkg in "$work"/npm/reflect "$work"/npm/reflect-*/; do
  if grep -q '"private"[[:space:]]*:[[:space:]]*true' "$pkg/package.json"; then
    echo "still private: $pkg" >&2; exit 1
  fi
  (cd "$pkg" && npm pack --dry-run >/dev/null)
done
echo "npm packaging validated for v$VERSION (6 targets, dry-run pack)"
