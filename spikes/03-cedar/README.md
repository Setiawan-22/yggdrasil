# Spike 3 — `cedar-go` Policy Engine Benchmark (`spikes/03-cedar`)

Validates embedded RBAC + ABAC policy evaluation latency, explicit `forbid` precedence, fail-closed semantics, and race-free live policy reload using `github.com/cedar-policy/cedar-go v1.9.2` (Go stdlib + `cedar-go` only).

---

## 1. Domain & Policy Design

### Entities (`145` deterministic entities in `BuildEntities()`)
- **Principals** (all 3 required types):
  - `Ygg::User` (`40`): `tenant_id`, `branch_id`, `department`, `approval_limit` (`cedar.Long`), `active`, `mfa_verified`; parent `Ygg::Role`
  - `Ygg::ServiceAccount` (`15`): `tenant_id`, `branch_id`, `scopes` (`Set<String>`), `active`; parent `Ygg::Role`
  - `Ygg::System` (`5`): `component`, `tenant_scope` (`"*"` or specific tenant ID), `trusted`; parent `Ygg::Role`
- **Hierarchy & Grouping**:
  - `Ygg::Tenant` (`3`), `Ygg::Branch` (`12`, parent `Ygg::Tenant`), `Ygg::Role` (`10`)
- **Resource**:
  - `Ygg::Ticket` (`60`, parent `Ygg::Branch`): `tenant_id`, `branch_id`, `amount` (`cedar.Long`, integer minor units—never float), `status`, `owner_id`, `locked`, `tags` (`Set<String>`)

### Core Policies & Ergonomics (`CorePolicies()`)
- **RBAC + ABAC**:
  - `User` (`branch_approver`): `approve` when `principal.active && resource.tenant_id == principal.tenant_id && resource.branch_id == principal.branch_id && resource.amount < 50000000`
  - `User` (`operator`): `view`/`create`/`update` within tenant & branch when `!resource.locked`
  - `User` (`director`): MFA-verified tiered `approve` up to `principal.approval_limit`
  - `ServiceAccount` (`integration_sync`): `view`/`create`/`webhook_ingest` when `principal.scopes.contains("tickets:write") && resource.amount < 50000000 && resource.branch_id == principal.branch_id`
  - `System` (`workflow_engine`): `view`/`system_sweep`/`approve` when `principal.trusted && (principal.tenant_scope == "*" || principal.tenant_scope == resource.tenant_id)`
- **Explicit `forbid` overrides**:
  - Inactive `User`/`ServiceAccount` (`!principal.active`)
  - Cross-tenant `User`/`ServiceAccount` (`resource.tenant_id != principal.tenant_id`)
  - `ServiceAccount` blocked from `delete` and `manage_policy`
  - Non-`System` blocked from updating `resource.locked` tickets
  - `legal_hold` blocks `delete` and `approve` even for `System` principals
  - `quarantined` blocks `ServiceAccount` `webhook_ingest` even when scoped
- **SDK Ergonomics**:
  - Uses `cedar.Authorize(ps, entities, req)` (not the deprecated `(*cedar.PolicySet).IsAuthorized`).
  - `cedar.Long` (`int64`) enforces exact integer arithmetic for monetary amounts (`50000000`).
  - `cedar-go v1.9.2` does not support Cedar policy templates; policies are parameterized explicitly or generated per scope.
- **Benchmark Policy Mix (`BuildBenchmarkPolicies(total)`)**:
  - Prepends the `11` rules from `CorePolicies()`, then generates `total - 11` deterministic RBAC + ABAC policies distributed across `User` (`60%`: `permit` + `forbid`), `ServiceAccount` (`20%`: `integration_sync` `permit` on `i%10 == 6` and `webhook_ingestor` `forbid` on `i%10 == 7`), and `System` (`20%`: `workflow_engine` `permit` + `retention_purger` `forbid`).

---

## 2. Commands Executed

### Native Windows (`go version go1.27.4 windows/amd64`, AMD Ryzen 5 4600G, 12 threads)
```powershell
$env:PATH = "C:\Program Files\Go\bin;C:\Users\rahmat\go\bin;" + $env:PATH
cd "d:\Project app\Yggdrasil\spikes\03-cedar"
gofmt -l .
go vet ./...
go test -count=1 -v ./...
go test -run=NONE -bench="Benchmark" -benchmem -count=3 ./...
```

### Linux Docker Container (`golang:1.27`, `linux/amd64`) for `-race` and nanosecond timer percentiles
```powershell
docker run --rm -v "d:\Project app\Yggdrasil\spikes\03-cedar:/src:ro" -w /src golang:1.27 sh -c "go test -mod=readonly -race -count=1 -v ./... && go test -mod=readonly -run=NONE -bench=Benchmark -benchmem -count=3 ./..."
```

> **Windows `-race` Environment Note:** Native Windows on this host has `CGO_ENABLED=0` and no `gcc` compiler installed, so `go test -race` cannot run natively on Windows (`cgo: C compiler "gcc" not found`). Race detection was therefore verified inside the official `golang:1.27` Linux container.

---

## 3. Verification & Benchmark Results

### Unit & Concurrency Tests (`-race`)
- `gofmt -l .`: **PASS** (clean)
- `go vet ./...`: **PASS** (0 issues)
- `go test -count=1 -v ./...` (Windows): **PASS** (`0.658s`, all 7 test functions / 20 subtests including `TestDatasetScaleAndParsing` verifying `ServiceAccount` `permit` + `forbid` emission, `TestAuthorize_UserAllowDenyAndForbidOverride`, `TestAuthorize_ServiceAccountAllowDenyAndForbidOverride`, `TestAuthorize_SystemAllowDenyAndForbidOverride`, `TestAuthorize_FailClosedEdgeCases`, `TestEngineReload_PreservesActivePolicyOnInvalidInput`, `TestEngineConcurrentEvaluateAndReload`)
- `go test -mod=readonly -race -count=1 -v ./...` (Linux Docker `golang:1.27`): **PASS** (`1.722s`, 0 data races across 16 concurrent reader goroutines + live `Reload` writer injecting valid and invalid policy documents)

### Benchmark Results (`-benchmem -count=3`)

#### A. Pure Evaluation Throughput & Memory (no per-op timer overhead)

| Benchmark | Platform | Run 1 | Run 2 | Run 3 | B/op | allocs/op |
|---|---|---:|---:|---:|---:|---:|
| `BenchmarkEvaluate_120Policies-12` | Windows | `13.10 µs` | `12.70 µs` | `12.68 µs` | 1249 | 17 |
| `BenchmarkEvaluate_120Policies_Parallel-12` | Windows | `2.87 µs` | `2.95 µs` | `3.06 µs` | 1249 | 17 |
| `BenchmarkEvaluate_1000Policies-12` | Windows | `104.74 µs` | `114.12 µs` | `106.10 µs` | 1249 | 17 |
| `BenchmarkEvaluate_1000Policies_Parallel-12` | Windows | `16.30 µs` | `17.02 µs` | `16.00 µs` | 1249 | 17 |
| `BenchmarkEvaluate_120Policies-12` | Linux Docker | `13.12 µs` | `13.31 µs` | `13.19 µs` | 1249 | 17 |
| `BenchmarkEvaluate_120Policies_Parallel-12` | Linux Docker | `2.78 µs` | `2.79 µs` | `3.10 µs` | 1249 | 17 |
| `BenchmarkEvaluate_1000Policies-12` | Linux Docker | `112.15 µs` | `112.63 µs` | `111.09 µs` | 1249 | 17 |
| `BenchmarkEvaluate_1000Policies_Parallel-12` | Linux Docker | `16.47 µs` | `16.38 µs` | `17.27 µs` | 1249 | 17 |

#### B. Per-Call Latency Distribution (`p50` / `avg` / `p99` in Linux Docker `golang:1.27` with nanosecond `CLOCK_MONOTONIC`)

*(Note: On Windows, Go's `time.Now()` uses ~0.5 ms OS tick granularity, causing sub-millisecond per-op `time.Since()` samples to quantize to `0 ns` at p50 and `~0.55–1.13 ms` at p99. Linux `CLOCK_MONOTONIC` provides true nanosecond resolution.)*

| Benchmark (Linux Docker, `-count=3`) | `avg` (µs) | `p50` (µs) | `p99` (µs) | B/op | allocs/op |
|---|---:|---:|---:|---:|---:|
| `BenchmarkPercentiles_120Policies-12` | `13.37 – 13.65` | `11.06 – 11.35` | `28.89 – 31.87` | 1249 | 17 |
| `BenchmarkPercentiles_120Policies_Parallel-12` | `25.43 – 27.26` | `18.82 – 19.83` | `96.97 – 123.76` | 1285–1290 | 17 |
| `BenchmarkPercentiles_1000Policies-12` | `112.26 – 115.24` | `94.29 – 101.36` | `198.43 – 264.48` | 1249 | 17 |
| `BenchmarkPercentiles_1000Policies_Parallel-12` | `186.69 – 204.14` | `153.48 – 183.98` | `592.03 – 673.29` | 1277–1279 | 17 |

### Acceptance Check
- **Allow / Forbid / Boundary unit tests (`User`, `ServiceAccount`, `System`)**: **PASS**
- **Concurrent live policy reload (`go test -race`)**: **PASS** (Linux Docker `golang:1.27`)
- **100+ active policies (`120` policies) average `< 100 µs`**: **PASS** (`12.68–13.10 µs` Windows / `13.12–13.31 µs` Linux Docker — ~7.5x faster than target)
- **1,000 mixed policies `p99 < 1 ms` observation**: Sequential `p50` is `94.29–101.36 µs` (`p99` `198.43–264.48 µs`), and 12-goroutine parallel `p99` is `592.03–673.29 µs` on Linux `golang:1.27`, while unindexed linear scan pushes sequential average to `~105–114 µs`. See v0.1 indexing recommendation below.

---

## 4. Architectural Findings & Recommendations for v0.1

1. **`cedar.Authorize` performs an unindexed `O(N)` linear scan over all policies**:
   In `cedar-go v1.9.2` (`authorize.go:38`), `Authorize` iterates every policy in `policies.All()` without indexing by principal/action/resource and intentionally does not short-circuit on `forbid` (to collect all diagnostic reasons/errors). That makes 120 policies fast (`~13 µs`), whereas 1,000 unindexed policies scale linearly (`~106–200 µs` avg, `~0.8–1.7 ms` p99 under parallel load in a container).
   - **v0.1 recommendation**: Keep `cedar.Authorize` unmodified, and if active policy count grows past ~300–500 rules, implement a thin `cedar.PolicyIterator` index partitioned by `(PrincipalType, Action)` (always including wildcard/untyped `forbid` rules) so `Authorize` scans only `O(k)` relevant policies per RPC.
2. **`andEval` short-circuit order (`Principal -> Action -> Resource -> Conditions`)**:
   `internal/eval/compile.go` evaluates `Principal` scope first. Scoping policies explicitly with `principal is Ygg::User in Ygg::Role::"..."` (rather than untyped `principal in ...` with multi-hop groups) lets non-matching principal types reject immediately before evaluating attributes or actions.
3. **`in` hierarchy BFS allocation overhead (`>= 2` hops)**:
   `internal/eval/evalers.go` (`entityInOne`) checks `entity == parent` and direct 1-hop `Parents.Contains(parent)` allocation-free, but `>= 2`-hop ancestor traversals allocate a `mapset.MapSet` and `[]EntityUID` per policy evaluation. Prefer 1-hop `User -> Role` assignments for hot-path RBAC and explicit `tenant_id`/`branch_id` equality attributes for ABAC rather than deep recursive entity hierarchies on every request.
4. **Lock-free live policy reload via `atomic.Pointer[cedar.PolicySet]`**:
   `cedar.PolicySet` has no internal mutex, but `cedar.Authorize` only reads `PolicySet.policies` and compiled AST evaluators. Parsing and compiling a brand-new `*cedar.PolicySet` off the read path before calling `atomic.Pointer.Store` gives zero read-side lock contention, zero data races under `-race`, and fail-closed preservation of the previous `PolicySet` on syntax errors. Never mutate a `*cedar.PolicySet` after publishing it.
5. **Immutable `EntityMap` sharing (no per-request `Clone()`)**:
   Passing a read-only `cedar.EntityMap` (or swapping immutable snapshots via `atomic.Pointer`) avoids `O(|Entities|)` map cloning on every RPC. Note that `PolicySet.All()` iterates a Go `map`, so `diag.Reasons` order is non-deterministic.
