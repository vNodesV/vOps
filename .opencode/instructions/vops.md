# vOps Project Instructions

## Build Commands

```bash
# Build (from ~/gitHub/vOps)
make build-vops          # Build vOps binary
make build-vprox         # Build vProx reverse proxy
make build               # Build both
make install             # Build + restart services locally
make deploy              # git pull + make install on DEPLOY_HOST

# Test
go test -race -count=1 ./...                    # Full suite with race detector
go test ./internal/vops/db -run TestSQLiteInit -v # Single test
go test -coverprofile=coverage.out ./...         # Coverage

# Lint
golangci-lint run        # Uses .golangci.yml
gofmt -w ./...
go vet ./...

# Frontend (embedded SPA)
cd internal/vops/frontend && npm run build       # Build SPA → dist/
cd internal/vops/frontend && npm run dev          # Dev server

# Version
make bump-patch          # 1.0.0 → 1.0.1 (cmd/vops/VERSION is source of truth)
make bump-minor          # 1.0.x → 1.1.0
make bump-major          # 1.x.y → 2.0.0
```

## Critical Gotchas

### go:embed Staleness
After rebuilding the frontend (`npm run build`), you MUST run `go clean -cache` before `go build`. Otherwise Go serves stale embedded assets. Symptom: blank page or old UI after a frontend change.

### SQLite WAL Mode
vOps uses `modernc.org/sqlite` (pure Go, no CGO). Database is at `~/.vOps/data/vops.db`. WAL mode is enabled — always close DB connections properly. The `Migrate()` function is idempotent — check if columns exist before ALTER TABLE.

### Config Loading Order
Defaults → global config (`~/.vOps/config/vops.toml`) → per-chain overrides (`~/.vOps/chains/*.toml`). The `*bool` tri-state pattern: `nil` = unset (use default), `true`/`false` = explicitly set. `IsChainTOML()` detects whether a TOML is a chain config vs global config.

### SSH Non-Interactive
All SSH commands must use `-o BatchMode=yes -o ConnectTimeout=10`. Never use interactive SSH. Fleet VMs are defined in `~/.vOps/config/infra/*.toml`.

### execSync Safety
Never use `execSync` with interpolated variables. Use `execFileSync` with argument arrays. SSH commands need `['-o', 'flag', 'host', 'command', ...args]` construction.

## Security Patterns

- **SSH injection**: All SSH commands must use argument arrays, never string interpolation
- **SSRF**: Proxy endpoints must validate target URLs against allowlists
- **Error sanitization**: Never leak internal IPs, hostnames, or file paths in HTTP error responses
- **SQL injection**: Always use parameterized queries (`?` placeholders), never string concatenation
- **Auth**: PAM via SSH gateway, legacy bcrypt fallback, brute-force lockout, session cookies, CSRF tokens
- **Allowed groups**: Config-driven group-based access control

## Architecture

```
cmd/vops/          # vOps binary entry point
cmd/vprox/         # vProx binary entry point
internal/vops/     # vOps internal packages
  db/              # SQLite database layer
  api/             # HTTP API handlers
  auth/            # Authentication (PAM, bcrypt, sessions)
  fleet/           # SSH fleet management
  config/          # TOML config loading
  logs/            # Log ingestion pipeline
  frontend/        # React 19 SPA (embedded via go:embed)
    src/
    dist/          # Build output (embedded)
internal/vprox/    # vProx reverse proxy
  proxy/           # HTTP/TCP/P2P proxy logic
  ratelimit/       # Rate limiting
config/            # Default configs
  chains/          # Chain TOML templates
  infra/           # Infrastructure TOML templates
```

## Data Paths

```
~/.vOps/
  data/
    vops.db        # SQLite database
    logs/          # vProx JSONL logs
      archives/    # Compressed log archives
  config/
    vops.toml      # Global vOps config
  chains/
    *.toml         # Per-chain configs
  internal/
    *.toml         # Infrastructure (VM) configs
```

## Frontend Stack

- React 19 + TypeScript + Vite
- TanStack Query for data fetching
- Tailwind CSS 4 (CSS-first config via @theme)
- go:embed for production (dist/ embedded in binary)
- BASE_URL and CSRF token patterns for API calls
- SettingsDrawer for global settings
- SSE (Server-Sent Events) for real-time updates