# Benchmarks

Published, reproducible CPU benchmarks for reflect. These are TUI-independent
measurements (no latency theater) run with existing `go test -bench` targets; they
exist so performance is documented and regressions are visible, not to make
marketing claims.

## Method

- Runner: `go test -bench=. -benchmem -count=3` on the specific package.
- Every table reports the median of 3 runs.
- Repo map benchmark uses a synthetic 100-file Go tree (see
  `internal/intelligence/repomap/benchmark_test.go`).
- No benchmark gates releases; this is a reference snapshot.

> **Status: current (2026-12-20).** Re-measured on `main` at the commit below
> with the commands under "Reproducing"; medians of 3 runs. Agent-eval
> results are separate — see "Agent eval (evalloop)" below.

## Hardware & commit (measurement-time)

| Field | Value |
|---|---|
| Measurement commit | `165a0d17` (`main`) |
| Go | `go1.27.5 linux/amd64` |
| CPU | 13th Gen Intel(R) Core(TM) i7-13620H |
| OS | Linux (amd64) |

## Session save / load

Package: `internal/session` — `BenchmarkSessionSave_*` / `BenchmarkSessionLoad_*`.

| Benchmark | ns/op | B/op | allocs/op |
|---|---|---|---|
| Save 100 messages | ~899 µs | 49,191 | 384 |
| Save 1000 messages | ~1.44 ms | 402,910 | 3,085 |
| Load 100 messages | ~1.50 ms | 16,848,844 | 360 |
| Load 1000 messages | ~3.30 ms | 17,344,864 | 3,065 |

Saving is O(n) and cheap; loading allocates heavily (full JSON decode into the
session graph), which is the expected cost of materializing a full session.
Note: save cost rose and load allocs fell vs the previous (stale) snapshot;
both are within the same order of magnitude and neither was re-baselined
against a profiled change.

## Repo map generation (size / tokens)

Package: `internal/intelligence/repomap` — `BenchmarkRepoMapGenerate` over a
synthetic 100-file tree with 2,500 functions/types.

| Metric | Value |
|---|---|
| ns/op | ~5.9 ms |
| est_tokens | 21,600 |
| format_bytes | 12,451 |
| B/op | ~3.47 MB |
| allocs/op | ~75,550 |

The token estimate is the model-facing budget (`RepoMap.TokenEst`); the format
bytes are the rendered map text truncated to a 2,000-token budget.

## Reproducing

```bash
# Session save/load
go test ./internal/session/ -bench 'BenchmarkSessionSave|BenchmarkSessionLoad' -benchmem -count=3

# Repo map size/tokens
go test ./internal/intelligence/repomap/ -bench 'BenchmarkRepoMap' -benchmem -count=3

# Everything (slow; runs the whole repo)
make bench
```

Record the machine + commit alongside any new numbers before comparing.

## Agent eval (evalloop)

Task-quality harness scores are **not** CPU benchmarks and are not published
as numbers here — there are no task-quality results to publish yet, and no
SWE-bench claim is made. What P1-10 ships is the reproducible machinery:
`reflect eval loop` records model/provider/task-hash per trial in Harbor-style
trial dirs (`config.json`, ATIF-v1.8 `trajectory.json`, `artifacts/`,
`verifier-result.json`) and writes a commit-pinned `results.md` table next to
`summary.json`. Re-run with a configured Relay model and commit the resulting
`results.md` (with its header commit) to publish per-version scores; the
credential-free scripted smoke (`--smoke`) verifies the harness only and is
not a model score.
