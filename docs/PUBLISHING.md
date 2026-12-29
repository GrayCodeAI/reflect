# Publishing checklist (Reflect + Relay)

Code-side publish jobs are gated and skip cleanly until the external
accounts below exist. Nothing in this repo can publish until the
corresponding step is done by an org admin.

## Reflect npm (`@graycodeai/reflect`)

1. Create the `@graycodeai` npm organization.
2. On npm, configure **Trusted Publishing** for the org: repository
   `GrayCodeAI/reflect`, workflow `.github/workflows/release.yml`.
   No token is stored anywhere.
3. Set repository variable `NPM_TRUSTED_PUBLISHING=1` (Settings →
   Variables → Actions).
4. Tag `v*` and push: GoReleaser builds, the `npm` job downloads the
   archives, assembles the six platform packages, and publishes them
   plus the meta package with `--provenance`.

Validate locally first: `bash scripts/validate-npm.sh` (builds all 6
targets, assembles on a copy, `npm pack --dry-run`).

## Reflect VS Code Marketplace

1. Create the `graycodeai` publisher in the VS Code Marketplace.
2. Create a Personal Access Token with Marketplace publish scope for
   that publisher; add it as repository secret `VSCE_PAT`.
3. Set repository variable `VSCE_PUBLISH=1`.
4. Tag `v*`: the `vscode` job publishes `editors/vscode`
   (`@vscode/vsce@3.9.0`, pinned).

## Relay SDKs (PyPI `graycode-relay`, npm `@graycodeai/relay`)

Workflow: `.github/workflows/publish-sdks.yml` (Relay repo), on `v*` tags.

1. Create the PyPI project `graycode-relay` and register a **Trusted
   Publisher**: repository `GrayCodeAI/relay-go`, workflow
   `publish-sdks.yml`. No API token.
2. Add npm Trusted Publishing for `@graycodeai/relay`
   (`GrayCodeAI/relay-go`, `publish-sdks.yml`), **or** add repository
   secret `NPM_TOKEN` with publish rights. The workflow uses the token
   if present and OIDC otherwise.
3. Bump `VERSION` and both SDK package versions together
   (`sdk/python/pyproject.toml`, `sdk/typescript/package.json`); the
   workflow fails the build if either does not match the tag.
4. Tag `v*`: the Python job builds wheel + sdist, runs `twine check`,
   and publishes via OIDC; the TS job runs `npm pack --dry-run` then
   publishes with `--access public`.

Verify locally without publishing:

```bash
cd relay/sdk/python && uv run --with build python -m build --wheel --sdist --outdir dist
uv run --with twine python -m twine check dist/*
cd ../typescript && npm pack --dry-run
```

## Notes

- All publish jobs use `skip-existing` / `--provenance` where supported
  so a re-run on a tag is safe.
- Do not flip the `vars.*` switches until the underlying account
  (npm org / Marketplace publisher / PyPI project) exists — a flipped
  switch with no account fails the release instead of skipping.
