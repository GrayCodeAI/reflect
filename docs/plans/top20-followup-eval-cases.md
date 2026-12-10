# Top20 follow-up: expanded evalloop repair cases

Status: Implemented (credential-free verification only; see Verification)
Base: `main` at `ead63a6d`, branch `feat/eval-cases`
Existing: 3 built-in cases in `internal/features/evalloop/cases/`
(`normalize-label`, `page-window`, `stable-unique`), loaded by
`internal/features/evalloop/cases.go` and graded by `grade.go`.

## Scope delivered

Five new single-file Go repair cases were added under
`internal/features/evalloop/cases/`, taking the built-in catalog from
3 to 8 cases. Each case follows the format in
`docs/architecture/reflect-harness.md` ("Adding a task"): a unique
`id`, a `prompt` naming the starter file, a starter `source` file, one
exported target `function` taking one JSON-decodable argument and
returning one JSON-encodable result, and `inputs`/`expected` arrays
paired by index. No case approaches the limits (64 KiB starter source,
1 MiB per JSON vector array); the largest new starter is 351 bytes.

| ID | File | Function | What it tests |
| --- | --- | --- | --- |
| `clamp-int` | `clamp.go` | `ClampInt` | Inclusive clamping to `[Min, Max]` on a struct input, including the upper bound the starter forgets and the `Min > Max` rule (return `Min`). |
| `parse-cents` | `money.go` | `ParseCents` | Decimal-string to integer-cents parsing without floats: trimming, `"12"`/`"12.3"`/`"12.34"`/`".5"` forms, truncation beyond two fraction digits, and `0` for empty/negative/non-numeric input. The starter's `float64` path loses a cent on values such as `"1.15"`. |
| `window-sums` | `windows.go` | `WindowSums` | Contiguous sliding-window sums over a struct input; the starter drops the final window. Nonpositive or oversized `Size` must return an empty slice, not null. |
| `count-words` | `words.go` | `CountWords` | Lowercasing (including Unicode) and whitespace-run tokenization (`strings.Fields` semantics) with word frequencies as a map. The starter splits on single spaces and keeps case. Empty input must return an empty map, not null. |
| `run-length` | `rle.go` | `RunLengthEncode` | Run-length encoding of *consecutive* duplicates only, preserving order, case and empty strings, returning `{Value, Count}` runs. The starter counts globally per distinct value and returns null for empty input. |

## Catalog count in `--list` and summary

- `reflect eval loop --list` still prints one `id<TAB>prompt` line per
  case and now appends a final `# N cases` line, where `N` is the
  loaded catalog size (built-in cases plus any `--task-file` cases).
  The `#` trailer keeps it distinct from case lines.
- The JSON summary (`evalLoopSummary` in `cmd/eval_loop.go`) gained a
  `cases` field: the loaded catalog size before selection. `requested`
  remains the number of trials this invocation runs, so a `--smoke`
  run reports `"cases": 8, "requested": 1`. Persisted `summary.json`
  carries the same field. `results.md` trial counts are unchanged.

## Verification (credential-free only)

No provider was configured or contacted and no model scores are
claimed. The scripted smoke client is fixed to `normalize-label`, so
the new cases are validated by listing plus the catalog test, which
drives the same wazero grader (`Grade`: candidate compiled to
`wasip1/wasm`, run in the sandbox with no mounted files) used by real
trials.

- `go run ./cmd/reflect eval loop --list` — lists all 8 cases and ends
  with `# 8 cases`.
- `go test ./internal/features/evalloop/ -run TestCatalog -v` — pass.
  `TestCatalogSeparatesStarterAndSolution` runs every case (including
  the five new ones) through `Grade`: each starter source fails and
  each reference solution in the test passes. The new
  `TestCatalogIncludesExpandedRepairCases` pins the 8 IDs, uniqueness,
  per-case `validate()` limits, and equal-length input/expected pairs.
- `go run ./cmd/reflect eval loop --smoke` — exit 0; summary reports
  `"cases": 8, "requested": 1, "passed": 1` for the scripted
  `normalize-label` trial.
- `go build ./...` — clean.
- `go test ./internal/features/evalloop/ ./cmd/ -count=1` — pass
  (`evalloop` 12.209s, `cmd` 164.826s), including the new
  `TestEvalLoopListIncludesCaseCount` and the `cases` assertion in
  `TestEvalLoopSmokeSavesGradedTrial`.

## Risks / follow-ups

- Measuring any model on the five new cases requires a configured
  Relay provider (`reflect eval loop --task all --model MODEL`);
  scripted smoke results are not model scores and must not be
  published as such.
- Prompts state edge-case rules explicitly (for example `Min > Max`,
  fraction truncation, empty-slice-vs-null) because the grader compares
  JSON values exactly; ambiguous vectors would grade spec guesses
  rather than repairs.
- Starter bugs are deliberately plausible one-line/one-concept errors
  (missing upper clamp, float money, off-by-one window loop,
  single-space split, global counting). Harder multi-file or
  dependency-bearing tasks remain out of scope for this format.
