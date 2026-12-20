# npm packaging

Reflect ships as `@graycodeai/reflect` on npm. The meta package's
`postinstall.js` copies the binary from the matching platform package into
`~/.reflect/bin` using the same versioned-file-plus-symlink layout as
`install.sh`. Platform packages hold brotli-compressed binaries, assembled
from GoReleaser's `dist/` output by
`reflect/scripts/assemble-platform-packages.js` and stamped with the
repository `VERSION` file.

## Publishing

The `npm` job in `.github/workflows/release.yml` publishes after GoReleaser
on a `v*` tag. It is skipped until the repository variable
`NPM_TRUSTED_PUBLISHING=1` is set and the `@graycodeai` npm org has trusted
publishing (GitHub OIDC) configured for this repository's release workflow.
No token is stored: publishing uses OIDC + `--provenance`. The six platform
packages publish first, then the meta package.

## Validate locally (never publishes)

```bash
bash scripts/validate-npm.sh   # builds all 6 targets, assembles on a copy, npm pack --dry-run
```
