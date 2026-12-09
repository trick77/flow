# flow

Self-hosted: runs Claude Code and OpenCode sessions in sandboxes on a Linux server, operated from the browser.

## Components
- `backend/cmd/flow`: server. JSON API, later auth, projects, sessions; serves the embedded UI.
- `backend/cmd/flowd`: supervisor inside the sandbox's Linux system container (one sandbox for all
  projects), owns the agent processes. Same module as the server; the image carries it for linux/amd64 + arm64, the server pushes the matching one in.
- `ui/`: React SPA, built into `backend/web/dist`, embedded in the server binary.
- `sidecar/`: Node package, hosts the Claude Agent SDK and translates its messages into Flow's event stream.
  Not in Dependabot: its deps are bumped by hand.

## Contracts
- `docs/architecture.md` (processes, failures, credentials), `docs/events.md` (event model, provider mappings),
  `docs/ownership.md` (who edits what, build order).
- `docs/schema.md` = `TestSchemaDoc` golden (in `backend/`: `SCHEMADOC_UPDATE=1 go test ./... -run TestSchemaDoc`);
  regen after a migration or model.go change. model.go holds only row types, each with its `Table:` line.
- Event model source `contract/events.schema.json`, API source `backend/api/openapi.json`; `*.gen.go`/`*.gen.ts`
  come from `internal/contractgen` (`CONTRACTGEN_UPDATE=1 go test ./internal/contractgen/`), never by hand.
  The generator reads a JSON Schema subset and refuses the rest on purpose.
- Every API route is registered in `internal/httpapi/routes.go`, checked against the spec; areas implement their
  interface in `areas.go` in their own package. Unwired areas and an unwired Guard answer `not_implemented`.

## Working conventions
- Commit subjects + PR titles: Go style `area: what` (`server: …`, `flowd: …`, `ui: …`, `sidecar: …`), gated by ship; release notes list them by area.
- Fresh clone: `make hooks` before the first push (no Makefile: `go run github.com/trick77/ship@master hooks`; check, conform and init install it too); without the pre-push hook a push skips the gate.
- No hook → no gate at all: CI skips own PRs. In a Flow sandbox the push's gate takes ~4 min (measured 3m53s):
  `git push` with a 10 min timeout, never `--no-verify`.
- Anything that runs longer than a few minutes, in the sandbox or on the host, is a transient systemd unit like
  Flow's own (architecture.md "Decision", `supervisor/units.go`): measurements, host scripts and test runs too. ssh
  and `incus exec` only start and ask; never a long run in the foreground or held on an exec.
- Env vars: `BACKEND_*`, never the project name (a rename then touches no config). Host-only names Flow never reads (`PROXY_NETWORK`, `DOCKER_NETWORK`, `INCUS_CERT_DIR`, `CONTAINER_ADDRESS`, host-setup's) stay unprefixed. llmwire's `LLMWIRE_*` (helper model's key) too: llmwire reads them, same names in every app on it.
- UI strings only through i18next, one namespace per UI area (`ui/src/i18n/locales/en/<area>.ts`), English only.
  Locale `en-CH`: numbers, dates, times via `ui/src/i18n/format.ts` (1'234.5, 26.11.2026, 14:05).
- MCP tool text and the MCP note are budgeted per tool (`mcp/budget_test.go`, note tests): a new tool, a higher ceiling or a size beyond its slack only on the owner's word.
