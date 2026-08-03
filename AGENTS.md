# AGENTS.md

This file provides guidance to Codex (Codex.ai/code) when working with code in this repository.

---

## Repository Overview

**brain** (`github.com/vNodesV/brain`) is a private monorepo for the vNodesV infrastructure platform, containing multiple independent sub-projects:

| Directory | Language | Purpose |
|-----------|----------|---------|
| `vOps/` | Go 1.25+, React 18/Vite | Infra management dashboard + log analysis + vProx reverse proxy |
| `crypWatch/` | Go 1.25+, React 19/Vite | Blockchain explorer API and indexer |
| `cloudinit/` | Go 1.25+ | VM provisioning system (vPush binary) |
| `vnodesv.net/` | Go + HTML/CSS | Website server and static assets |
| `dataAnnotations/` | Node.js | Data labeling qualification harness and grader |
| `tools/nerve/` | Go | MCP message broker |
| `archives/` | Mixed | Historical snapshots — do not edit |

Each Go project has its own `go.mod`, `Makefile`, and binary targets under `cmd/`.

---

## Build & Test Commands

### Go Projects

`cd` into the sub-repo first — each has its own module:

```bash
# vOps (primary project)
cd vOps
make build-vops          # Build vOps binary (ldflags: version+build+commit)
make build-vprox         # Build vProx reverse proxy binary
make build               # Build both

go run ./cmd/vops --help
go test ./...            # Full suite
go test -race ./...      # With race detector
go test ./internal/vops/db -run TestSQLiteInit -v   # Single test
gofmt -w ./...
go vet ./...
golangci-lint run        # Uses .golangci.yml

make bump-patch          # 1.0.0 → 1.0.1  (cmd/vops/VERSION is source of truth)
make bump-minor          # 1.0.x → 1.1.0
make install             # Build + restart services locally
make deploy              # git pull + make install on DEPLOY_HOST=srvs.vnodesv.net
```

Same pattern applies to `crypWatch/` and `cloudinit/`.

### Frontend (vOps — React + Vite)

```bash
cd vOps/internal/vops/web/frontend
npm install
npm run build            # Production bundle (embedded via go:embed)
npm run dev              # Dev server with HMR
```

**Important:** After modifying only embedded files (templates, CSS, JS), run `go clean -cache` before `go build` — the Go build cache does not detect `go:embed` file changes.

### dataAnnotations (Node.js)

```bash
cd dataAnnotations
npm install
node tools/grade.js      # Run grader against sample_submission.jsonl
```

### CI gates (run locally to match CI)

```bash
gofmt -l .               # CI fails if any file is unformatted

# Coverage gate: CI requires ≥ 15% (floor reflecting actual coverage; ratchet up as tests are added)
go test -coverprofile=coverage.out -covermode=atomic ./...
go tool cover -func=coverage.out | grep '^total:'

# Benchmark smoke
go test -bench=. -benchtime=1x -run=^$ ./internal/...
```

---

## Architecture

### vOps — binary consolidation (v1.4.0+)

`vLog` (log dashboard) and `vOps` CLI merged into a single binary at `cmd/vops/`. The `cmd/vprox/` binary is a separate Cosmos SDK RPC/REST/gRPC/WebSocket reverse proxy.

- **Home directory**: `~/.vOps/` (migrated from `~/.vProx/` in v1.4.0)
- **Config**: `~/.vOps/config/vops/vops.toml` and `~/.vOps/config/vprox/vprox.toml`
- **Database**: `~/.vOps/data/vops.db` (SQLite WAL, `modernc.org/sqlite` — pure Go, no CGO)
- **HTTP**: `localhost:8889` by default; SPA at `GET /`; API at `GET|POST /api/v1/*`

Key internal packages:

| Package | Role |
|---------|------|
| `internal/vops/` | HTTP API, SPA, auth, dashboard |
| `internal/fleet/` | SSH-based VM control plane (was `push/` — never use that name) |
| `internal/vprox/` | Reverse proxy: rate limiting, geo-IP, WebSocket framing |
| `internal/chain/` | Cosmos SDK chain config loader |
| `internal/config/` | TOML config loading, `IsChainTOML()` skip list |
| `internal/cosmos/` | CometBFT RPC poller for validator monitoring |

**Data model — critical:**
- `units` table → Cosmos validator/node registry (source of truth for all UI)
- `services` table → used for manual service registration via the API (GET/POST `api/v1/services`); NOT the source of truth for Cosmos tracking (use `units` table instead)

### Config architecture (v1.3.0+)

- `config/chains/<chain>.toml` — chain identity, endpoints, `[management]`, `[ping]`; each file is self-contained
- `config/infra/<datacenter>.toml` — VM/host inventory (scanned via `LoadFromInfraFiles()`)
- `config/fleet/settings.toml` — fleet-wide SSH defaults and poll interval
- `config/push/` is **gone** — never recreate it
- Any new non-chain TOML added to `config/chains/` must be added to the `IsChainTOML()` skip list in `internal/config/config.go`

### Version embedding (all binaries)

Every binary embeds three fields via ldflags:

```makefile
VERSION := X.Y.Z
BUILD   := b0.0.$(shell git rev-list --count HEAD 2>/dev/null || echo 0)
COMMIT  := $(shell git rev-parse --short HEAD 2>/dev/null || echo unknown)
LDFLAGS := -X main.version=$(VERSION) -X main.build=$(BUILD) -X main.commit=$(COMMIT)
```

`cmd/vops/VERSION` is the single source of truth for vOps — never hardcode the version elsewhere.

### Module names

| Project | Module |
|---------|--------|
| vOps | `github.com/vNodesV/vOps` |
| crypWatch | `github.com/vNodesV/crypWatch` |
| cloudinit | `github.com/vNodesV/cloudinit` |

---

## Engineering Rules

### Decision priority stack (highest → lowest)

1. State safety / backward compatibility
2. Security correctness
3. Build/test reliability
4. Performance (benchmarked, statistically significant)
5. Operability / observability
6. Developer experience

### Security patterns (mandatory)

- **SSRF guard**: Any handler accepting a user-supplied IP that makes outbound connections must validate: `net.ParseIP(ip) != nil && !parsed.IsPrivate() && !parsed.IsLoopback() && !parsed.IsLinkLocalUnicast() && !parsed.IsUnspecified()`
- **Error response sanitization**: Never return `err.Error()` in HTTP responses. Return `{"error":"internal error"}`.
- **Admin server**: Admin HTTP servers bind to `127.0.0.1:<port>`, never `0.0.0.0`
- **Auth middleware**: Every state-mutating endpoint needs auth middleware
- **io.LimitReader**: `io.ReadAll(io.LimitReader(resp.Body, 1<<20))` on every external HTTP response body
- **Trusted proxy CIDR**: Rate limiter only honors proxy headers (`CF-Connecting-IP`, `X-Forwarded-For`) when `r.RemoteAddr` matches a configured trusted CIDR allowlist
- **WebSocket hardening**: After `upgrader.Upgrade()`, immediately set `conn.SetReadLimit(n)` on both sides

### Code patterns (prefer these over inventing new ones)

- **Goroutine shutdown**: `close(done)` done-channel, not direct `Close()` from another goroutine
- **TOML tri-state**: Use `*bool` to distinguish "not set" from "false"
- **Background batching**: dirty-flag + ticker, not per-request writes
- **sync.Map lifecycle**: Always pair with a sweeper goroutine to prevent unbounded growth
- **SSE keepalive**: Background goroutine sending `: ping\n\n` every 15s; use `context.Background()` not `r.Context()` (Apache `ProxyTimeout` cancels `r.Context()` before long ops finish)
- **SSE writer serialization**: `http.ResponseWriter` is not concurrent-safe — serialize all SSE writes with `sync.Mutex`
- **Go/JSON nil-vs-empty slice**: Use `make([]T, 0)` not `var s []T` for API response collections (`var` marshals to `null`, breaking frontend `.length` checks)
- **Soft migration**: When consolidating config files, load both old and new sources; new wins. Never hard-cut without at least one release cycle where both work.
- **Backup write order**: Never truncate/delete source files until AFTER `writeTarGz` returns `nil` AND the archive is `os.Stat`-verified

### Validation after any change

```bash
gofmt -w ./...
go vet ./...
go build ./...
go test ./...
```

After a full successful build (frontend `npm run build` + `go build ./...`), increment the patch version in `cmd/vops/VERSION`.

---

## Git & PR Workflow

- **Active branch**: `vOps_v1.5.5`; `main` is kept in sync (fast-forward only)
- **Required reviewer**: `jarvisBoss` on all PRs
- **Commit style**: conventional commits (`feat:`, `fix:`, `chore:`, `refactor:`, `perf:`, `build:`)
- **CI**: go-ci (build/test/lint/≥15% coverage floor) + golangci-lint (only-new-issues) — both must pass before merge
- **PR template**: `.github/PULL_REQUEST_TEMPLATE.md`

---

## Known Gotchas

- **`services` table is NOT orphaned** — it's used for manual service registration via the API. However, Cosmos tracking goes through the `units` table and `/api/v1/units`.
- **`~/.vProx` legacy path** — still exists on prod hosts; active runtime uses `~/.vOps` exclusively. Never add new refs to legacy paths.
- **ProxyJump auto-inference** — `LoadFromInfraFiles()` auto-sets `ProxyJumpParams` when `host.vrack_ip != ""` AND the VM dial IP shares the host `lan_ip /24`. No per-VM `proxy_jump_host` needed for RBX VMs; explicit `proxy_jump_host` always takes precedence.
- **React SPA base path** — Vite `base: '/vlog/'` must match the Apache mount point. All `fetch()` calls use `${BASE_URL}api/...`. If the proxy strips the path, the SPA breaks.
- **`hostToMap()` in configwizard/web.go** — must include ALL `fleetcfg.Host` fields or the UI won't reload them. When adding a field to the Host struct, update `hostToMap()` + save handler + UI form together.
- **Dashboard JS IIFEs** — cross-IIFE communication uses `window.fnName` exports. When deleting a JS function, always delete its `window.*` export — stale exports cause `ReferenceError` that silently crashes the entire IIFE.

---

## Infrastructure (fleet code context)

| Host | Mgmt IP | vRack IP | DC |
|------|---------|----------|----|
| qc.vnodesv.net | 149.56.240.152 | 10.1.0.2 | OVH BHS/QC |
| rbx.vnodesv.net | 141.94.162.127 | 10.1.0.3 | OVH RBX/FR |

- `144.217.215.213` → **www VM** failover on qc (macvtap) — NOT qc host itself
- `87.98.136.86` → **www.fr VM** failover on rbx (macvtap) — NOT rbx host itself
- All other VMs: NAT via `virbr0` (10.0.0.1/24)
- SSH fleet dial priority (enforced in fleet code): `VRackIP → LanIP → Name`

---

## Locked Decisions

| Decision | |
|----------|-|
| `cmd/vops/VERSION` is the single version source of truth | ✅ |
| `releaseVersion` const is gone — do NOT re-add | ✅ |
| Build with `make build-vops` (ldflags) — not bare `go build` | ✅ |
| `config/push/` is gone — never recreate it | ✅ |
| Fleet module is `internal/fleet/` — never use the old name `push` in new code | ✅ |
| `LogModal` uses `EventSource` GET — correct, not a bug | ✅ |
