# GrayCodeAI Ecosystem Positioning

Reviewed 2026-11-29. This note summarizes how the GrayCodeAI repositories fit
together and how the ecosystem compares with the 20 popular open-source coding
agents reviewed in [`plans/toolbench-comparison-vs-top20.md`](plans/toolbench-comparison-vs-top20.md).

## Layers

| Layer | Repository | Role | Depends on siblings? |
| --- | --- | --- | --- |
| Product | `reflect` | Terminal AI coding agent (CLI + TUI) | Relay only (published module) |
| Provider engine | `relay` | Universal LLM provider runtime | No |
| Hosted platform | `graycode-platform` | Website, BFF identity, optional GrayCode Cloud | No |
| Brand | `graycode-logo` | Logos, icons, palette | No |
| Community | `graycode-skills` | Skill packages for Reflect | No |

Boundary rules:

- Reflect builds and tests independently against the published Relay version.
- Relay has no dependency on Reflect; any host can embed it.
- No GrayCode project imports `graycode-platform`; the only sanctioned edge is
  Reflect's opt-in Cloud client.
- A product does not own the registry of its siblings; the canonical inventory
  lives in `graycode-eco/ecosystem.yaml`.

## Positioning

- **Reflect** is the end-user product: local-first, single static binary,
  model-agnostic, privacy-first, extensible through MCP/hooks/skills/plugins.
- **Relay** is infrastructure: one interface for every model, with
  authentication, routing, streaming, retries, caching, usage, and telemetry.
- **GrayCode Platform** is optional hosted plumbing: identity, dashboard, and a
  control plane that Reflect can opt into without becoming dependent on it.
- **graycode-logo** is the shared visual system: deep navy background, muted
  blue-gray text, and a light highlight accent.

## Strengths versus the cohort

1. Independently versioned provider runtime that any application can embed.
2. Clean, enforced product boundaries between product, engine, and platform.
3. Optional, fail-open hosted control plane with a private service-token edge.
4. Deep safety stack: governance ceiling, never-allow rules, path pinning,
   symlink-safe resolution, and destructive-command hard-deny.
5. Broad typed tool surface with read-only batching and permission parity.
6. Rich terminal presentation: 20 themes, activity grouping, bounded details.
7. Durable sessions with JSONL + WAL + checkpoints + replayable journal.
8. Multi-agent orchestration, background agents, branching, and task runtime.
9. Strong extensibility: MCP, hooks, skills, plugins, project instructions.
10. Cross-platform single binary with no CGO.
11. Structured observability and audit surfaces.
12. Versioned contracts vendored for sibling consumers.
13. Operator-grade deploy tooling with migrations, dry runs, and smoke tests.

## Gaps and opportunities

1. Publish `internal/contracts` as a standalone module.
2. Add end-to-end task benchmarks comparable to SWE-bench-style cohorts.
3. Ship a first-party editor extension.
4. Add a browser session viewer to the platform.
5. Add team features: shared sessions, org policy UI, RBAC.
6. Automate model-catalog freshness.
7. Sandbox plugins with capability scopes.
8. Add OS-level sandboxing on all platforms.
9. Offer managed remote runners.
10. Add per-project/per-agent hard quotas and alerts.
11. Publish reproducible agent-quality evaluations.
12. Localize UI and docs.
13. Build a signed skill/plugin marketplace with provenance.

## References

- [`plans/toolbench-comparison-vs-top20.md`](plans/toolbench-comparison-vs-top20.md)
- [`../README.md`](../README.md)
- [`../../relay/README.md`](../../relay/README.md)
- [`../../graycode-platform/ARCHITECTURE.md`](../../graycode-platform/ARCHITECTURE.md)
- [`../../graycode-logo/README.md`](../../graycode-logo/README.md)
