# Reflect Beast Mode — Wave 2 Spec & Plan

## Goal

Ship the Wave 2 capabilities on top of the 6-slice Wave 1 foundation, followed by synced documentation/skills and clean branch commits:

1. **Docs & Skills Sync**:
   - Update `graycode-skills/categories/workflow/spec-driven-build/SKILL.md` with CAPA clarification memory, `SpecMockup` `action="verify"`, `/spec run [--parallel]`, `sandbox="auto"`, `/children compare|diff|merge|drop`, and `/spec restart --stash`.
   - Update `reflect/README.md` covering `/spec` lifecycle commands, `/children` management, `reflect spec run`, and `reflect eval loop --suite`.
2. **Wave 2A — Parallel DAG Spec Loop (`/spec run --parallel`)**:
   - Use `spec.AnalyzeTaskGroups(tasks)` to split remaining unchecked tasks in `tasks.md` into parallel `[P]` disjoint-file batches vs sequential/dependent tasks.
   - When `Parallel` is true, fan out independent tasks concurrently in isolated temporary git worktrees (inheriting `--sandbox`), verify each slice inside its own worktree, merge passing branches sequentially back into the repo working tree, mark `- [x]`, and remove merged worktrees while preserving failed worktrees for inspection.
   - Expose `--parallel` and `--sandbox` on `/spec run` (TUI) and `reflect spec run` (CLI).
3. **Wave 2B — Interactive Child Diff/Merge/Drop & Mockup Preview in `reflect web`**:
   - Add `GET /v1/sessions/{id}/children/{childId}/diff`, `POST /v1/sessions/{id}/children/{childId}/merge`, `DELETE /v1/sessions/{id}/children/{childId}`, and `GET /v1/specs/mockups` to `internal/daemon/` and `api/openapi.yaml`.
   - Add interactive child action controls (View Diff, Merge/Squash/FF, Drop) and a safe separate-origin loopback Mockup launcher in `internal/daemon/web/chat.js`.
4. **Wave 2C — Multi-Language `Spec2Repo` + `ClarifyCodeBench` Suite & Scorecard**:
   - Add Python multi-file/clarification benchmark cases (`python3 -m unittest`) alongside Go cases under `internal/features/evalloop/spec_cases/`.
   - Add `BuildScorecard` / `FormatScorecardMarkdown` in `internal/features/evalloop/scorecard.go` (pass@1, `spec` pass rate, `clarify` pass rate, avg `early_question_score`, token cost, duration) and expose `--scorecard` on `reflect eval loop` + embed scorecard summary in `results.md`.
5. **Final Verification & Clean Feature Commits**:
   - Validate `graycode-skills` (`python3 tools/update_registry.py --check`, `unittest`) and commit on `feat/spec-driven-build-skill`.
   - Verify full `reflect` suite (`make fmt-check`, `make vet`, `make boundaries`, `make lint`, `make test-race`, static build, `eval loop --smoke`) and commit on `feat/spec-workflow-child-sessions`.
