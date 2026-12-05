# Upstream synchronization policy

This working tree integrates Bifrost upstream commit
`2d04dd26324768085e5041a316dd912c3641861d` (Go `1.27.4`, synced on 2026-12-05),
on top of Elygate `284a5a1cfc41da23a726c2de8040e4db72a6fa52`.

- Only panel-facing labels, titles, and visual assets use the **Elygate** display name.
- Gateway, CLI, Helm, environment variables, protocol names, storage identifiers,
  container examples, and documentation retain the **Bifrost** name to keep upstream
  synchronization low-conflict.
- Go module paths, `x-bf-*` protocol headers, and Bifrost storage identifiers remain
  internal compatibility boundaries with upstream. They are not product branding and
  are changed only in a deliberately versioned protocol migration.
- The Apache-2.0 `LICENSE`, copyright notices, and upstream attribution remain intact.
- This branch intentionally removes the prior Bun/Elysia product tree. It does not
  preserve its API, schema, or management-console compatibility layer.
- Semantic caching is intentionally disabled in the default configuration. Do not add
  a vector store or enable the `semantic_cache` plugin without a separately reviewed,
  scoped use case.
- Virtual keys follow the upstream exclusive Team/Customer/BusinessUnit ownership
  contract. The independent panel preserves unchanged ownership by omission and
  submits explicit clearing only when the operator removes the owner. No legacy
  dual-owner compatibility or data migration is added.

## Enterprise source boundary

The public Bifrost source tree does not include Bifrost Enterprise modules. Features
whose implementation is not present in this repository must not be represented as
implemented merely because an upstream Enterprise documentation page or UI fallback
exists. They require licensed source access or a fork-owned implementation.

## Local Validation On 2026-11-14

- Panel: 473 tests, zero Svelte errors/warnings, isolated production build and
  20 browser fixture checks passed. The independent panel was not replaced.
- Targeted Go tests passed for core, agent, schemas, provider utilities,
  OpenAI, Starlark, config tables, Warp, governance/ownership/authentication,
  signed audit and employee sessions.
- Budget integration tests use real SQLite transactions. The shared upstream
  reconciler still refuses a nil transaction, and that refusal is tested to
  leave persisted budget limits and usage unchanged.
- Obsolete dual-owner hierarchy validators are removed. Create and update
  reject every combination of multiple named owners before any database work.
- Mock-backed Weaviate regression tests and the gateway binary build passed.
- Validation remains **PARTIAL**: upstream Anthropic tests
  `TestInlinedSystemReminder_TrimsTheUserTextItJoins` and
  `TestInlinedSystemReminder_TrimIsStableAsTheBreakpointMoves` fail on Claude
  5 cases after native mid-conversation system support changed. The Anthropic
  directory and model-capability implementation match upstream; no legacy
  behavior override or weakened assertions are added here.
- No live provider calls, production acceptance, deployment or publication
  is implied by these local results.

## Local Validation On 2026-12-05

- Integrated upstream `maximhq/bifrost` `dev` at
  `2d04dd26324768085e5041a316dd912c3641861d` (Go `1.27.4`), aligned
  `.github/workflows/panel-tests.yml` to Go `1.27.4`, and verified OpenAPI
  invariants (`docs/openapi/spec_invariants_test.py`) with zero merge conflict
  markers remaining.
- Aligned live-store mutation error handling with upstream `#10793`
  (`saved_not_applied` / `loaded`), updated Go transport/guardrail tests, and
  implemented Online Routing Shadow Evaluation
  (`GET`/`PUT`/`DELETE /api/control-plane/routing/shadow`) end-to-end across
  `plugins/routing`, `transports/bifrost-http/{controlplane,server}`, and `panel/`.
- Upgraded the independent panel to `@svadmin/core@0.84.5` and
  `@svadmin/ui@0.139.0`, migrated all confirmation prompts to a centralized
  `@svadmin/ui` `ConfirmDialog` (zero `window.confirm` remaining), completed MCP
  Governance Log filters and verdict details alongside Kill Switch
  confirmations, added CEL governance quick-insert templates, removed hardcoded
  vendor model assumptions from Dashboard metrics, and neutralized CSV formula
  injection.
- Verified single-node preflight, backup, and restore shell syntax and unit
  test suites (`scripts/production/single-node-{preflight,backup}.test.sh`).
- Live PostgreSQL 18 acceptance could not execute locally because Docker /
  OrbStack daemon and local PostgreSQL binaries (`initdb`, `pg_ctl`,
  `postgres`) are unavailable in this environment; local results remain scoped
  and do not imply live provider, production cluster, or release acceptance.
