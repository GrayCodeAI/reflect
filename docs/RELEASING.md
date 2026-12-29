# Releasing reflect

Reflect releases are cut by hand: a maintainer merges a release PR
that sets `VERSION` and the `CHANGELOG.md` section, then pushes the matching
`v<VERSION>` tag. The tag triggers
[`.github/workflows/release.yml`](../.github/workflows/release.yml), which
builds, signs and publishes the GitHub release. There is no release-please or
other bot: nothing bumps `VERSION` or writes `CHANGELOG.md` automatically.

The next release version comes from [`VERSION`](../VERSION). `@latest`
currently resolves to `v0.0.1`; pin an explicit tag for reproducible Go
installs.

## Tag protection

Only repository admins can create, move or delete release tags. The
repository ruleset **`protect-release-tags` (id 24053191)** is active for
tags matching `refs/tags/v*` and restricts creation, update, deletion and
non-fast-forward updates, with the repository admin role as the only bypass
actor. A push of a `v*` tag by anyone else is rejected, so a write-access
account cannot trigger a signed release. Inspect it with:

```bash
gh api repos/GrayCodeAI/reflect/rulesets/24053191
```

The `main` branch is separately protected (required status checks, no force
pushes).

## Release checklist

1. **Release PR** (conventional title, e.g. `chore(release): vX.Y.Z`):
   - `VERSION` holds `X.Y.Z` (no leading `v`).
   - `CHANGELOG.md`: rename `## [Unreleased]` to `## [X.Y.Z] — YYYY-MM-DD`
     and add a new, empty `## [Unreleased]` above it. This section becomes the
     GitHub release notes verbatim.
   - `testdata/compatibility-matrix.json`: set the `stable` matrix to reflect
     `X.Y.Z` and the relay version pinned in `go.mod`.
   - `README.md` install section: point the `install.sh` URL at the new tag.
   - Run locally:

     ```bash
     make release-check TAG=vX.Y.Z   # tag == v$(cat VERSION), CHANGELOG section present
     make release-snapshot           # goreleaser check + all archives into dist/, no publish/sign
     ```

2. **Merge** the PR and wait for CI on `main` to pass.
3. **Tag** the merge commit (admins only, see above):

   ```bash
   git fetch origin
   git tag -s vX.Y.Z -m "reflect vX.Y.Z" <merge-commit-sha>
   git push origin vX.Y.Z
   ```

4. **Watch** the `release` workflow run to completion (next section).
5. **Verify** the published release as a user would (see
   [Verifying a release](#verifying-a-release)), including
   `curl -fsSL https://raw.githubusercontent.com/GrayCodeAI/reflect/vX.Y.Z/install.sh | REFLECT_REQUIRE_COSIGN=1 sh`
   and `go install github.com/GrayCodeAI/reflect/cmd/reflect@vX.Y.Z`.

`make release` deliberately refuses to publish from a workstation: releases are
signed with the workflow's GitHub OIDC identity, which a local run cannot have.

## What the release workflow does

On a pushed `v*` tag, with `permissions: contents: write, id-token: write`:

1. `scripts/check-release-tag.sh` refuses the run unless the tag is exactly
   `v` + `VERSION` and `CHANGELOG.md` has a non-empty `## [<VERSION>]`
   section; that section is extracted as the release notes.
2. `scripts/check-no-replace-directives.sh` refuses local `replace`
   directives. The job sets `GOWORK=off`, so dependencies (including relay)
   come only from `go.mod`/`go.sum` via the public proxy.
3. syft (`anchore/sbom-action/download-syft`) and cosign
   (`sigstore/cosign-installer`) are installed; both actions are pinned by
   commit SHA.
4. GoReleaser v2.17.0 (`.goreleaser.yml`) builds and publishes:
   - `reflect_<version>_<os>_<arch>.tar.gz` for linux and darwin and `.zip` for
     windows, each on amd64 and arm64 (six archives, `-trimpath`, `CGO_ENABLED=0`);
   - `reflect_<version>_source.tar.gz`;
   - one SPDX SBOM per archive (`<archive>.spdx.sbom.json`);
   - `checksums.txt` (SHA-256 of every asset above);
   - `checksums.txt.sigstore.json`, a cosign keyless Sigstore bundle
     (certificate, signature and transparency-log proof) over `checksums.txt`.
5. The workflow re-downloads `checksums.txt` and the bundle from the published
   release and verifies them with the exact certificate identity, so a broken
   signature fails the run visibly.

## Verifying a release

```bash
tag=vX.Y.Z
gh release download "$tag" --repo GrayCodeAI/reflect \
  --pattern checksums.txt --pattern checksums.txt.sigstore.json \
  --pattern "reflect_${tag#v}_linux_amd64.tar.gz"
cosign verify-blob --bundle checksums.txt.sigstore.json \
  --certificate-identity "https://github.com/GrayCodeAI/reflect/.github/workflows/release.yml@refs/tags/$tag" \
  --certificate-oidc-issuer https://token.actions.githubusercontent.com \
  checksums.txt
sha256sum --ignore-missing -c checksums.txt
```

`install.sh` performs the same checks: it always verifies the SHA-256, verifies
the bundle when cosign (v2.4 or later; v3 recommended) is installed, says so
plainly when it is not, and refuses to install without cosign when
`REFLECT_REQUIRE_COSIGN=1`.

## Distribution channels

| Channel | Status |
|---|---|
| GitHub release archives | Published for v0.0.1: six `reflect_<version>_<os>_<arch>` archives (linux/darwin/windows × amd64/arm64), `reflect_<version>_source.tar.gz`, one SPDX SBOM per archive, `checksums.txt` and `checksums.txt.sigstore.json`. |
| `install.sh` | Available: downloads and verifies the published archives; refuses known hawk-era tags. |
| `go install github.com/GrayCodeAI/reflect/cmd/reflect@latest` | Available; `@latest` resolves to v0.0.1. Pin an explicit version for reproducible installs. |
| GitHub Action (`.github/actions/reflect`) | Requires Reflect release archives; installs through `install.sh` with cosign required. |
| systemd unit (`packaging/systemd/reflect-daemon.service`) | Template for running `reflect daemon`; see the troubleshooting guide. |
| Homebrew | Available via `brew install GrayCodeAI/tap/reflect` (`GrayCodeAI/homebrew-tap`, updated from Cosign-verified `checksums.txt` via `packaging/homebrew/generate-formula.py`). |
| Nix | Available via `nix run github:GrayCodeAI/reflect` (`flake.nix` fetches verified GitHub release archives pinned by SRI SHA-256 via `packaging/nix/update-flake-hashes.py`). |
| npm | **Not yet published.** Tested platform wrapper packages live under `npm/` (`packaging/test_npm_packages.mjs`); publishing requires an npm org token under `@graycodeai`. |

Add a channel to the README only after it has worked end to end for a real
release.

## Historical tags and the reset version series

- Tags `v0.1.0`, `v0.1.1` and `v0.2.0` were published under the previous
  module path `github.com/GrayCodeAI/hawk`; their assets are `hawk_*` archives
  containing a `hawk` binary. None of them is an ancestor of `main`, and
  `v0.1.1` has no GitHub release. The Go proxy keeps serving them, so the current
  `go.mod` retracts `[v0.1.0, v0.2.0]`.
- Version numbering restarted at `v0.0.1` after `v1.3.1`. `go.mod` retracts
  `[v1.0.0, v1.3.2]`. `v1.3.2` exists only so that Go reads that retraction; it
  has no GitHub release. Never reuse a retracted number: after the `0.0.x`
  releases, the next minor version is `0.3.0`.
- Because no earlier tag is reachable from `main`, the release notes come only
  from the `CHANGELOG.md` section and the "Full changelog" compare link is
  omitted.
- The historical hawk releases must not be confused with the reset Reflect
  series. `@latest` now resolves to `v0.0.1`; pin an explicit tag for
  reproducible installs, and never rewrite existing tags.
