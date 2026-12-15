# Homebrew Formula Packaging for Reflect

Reflect publishes verifiable archives and Cosign-signed `checksums.txt` on GitHub Releases,
and ships its Homebrew formula via [`GrayCodeAI/homebrew-tap`](https://github.com/GrayCodeAI/homebrew-tap).

Users install with:

```bash
brew install GrayCodeAI/tap/reflect
```

To regenerate `Formula/reflect.rb` after a release, download the Cosign-verified
`checksums.txt` and run:

```bash
python3 packaging/homebrew/generate-formula.py \
  --version "$(cat VERSION)" \
  --checksums checksums.txt \
  --output Formula/reflect.rb
```

> Note: Automated tap push is kept out of `.goreleaser.yml` (enforced by
> `internal/testaudit/release_workflow_test.go`) so release workflows require no
> cross-repo write PAT.
