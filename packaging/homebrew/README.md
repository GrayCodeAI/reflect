# Homebrew Formula Packaging for Reflect

Reflect releases verifiable archives and Cosign-signed `checksums.txt` on GitHub Releases.
To publish or update a Homebrew tap (`GrayCodeAI/homebrew-tap`), download the release's
`checksums.txt` (verified with `cosign verify-blob`) and generate `Formula/reflect.rb`:

```bash
python3 packaging/homebrew/generate-formula.py \
  --version "$(cat VERSION)" \
  --checksums checksums.txt \
  --output Formula/reflect.rb
```

Once pushed to a `GrayCodeAI/homebrew-tap` repository, users install with:

```bash
brew tap GrayCodeAI/tap
brew install reflect
```

> Note: Automated tap push is intentionally kept out of `.goreleaser.yml` until a dedicated
> `GrayCodeAI/homebrew-tap` repository and fine-grained tap token are provisioned (enforced by
> `internal/testaudit/release_workflow_test.go`).
