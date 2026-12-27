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
- `docs/architecture.md` (components, failures; its table says which `docs/*.md` decides what), `docs/events.md`
  (event model, provider mappings), `docs/ownership.md` (who edits what, build order).
- Docs refs: `docs/<file>.md, "Heading"` is tested (`internal/flowdocs`); a paragraph's bold lead goes unquoted, unchecked.
- `docs/schema.md` = `TestSchemaDoc` golden (in `backend/`: `SCHEMADOC_UPDATE=1 go test ./... -run TestSchemaDoc`);
  regen after a migration or model.go change. model.go holds only row types, each with its `Table:` line.
- The chat answers from `docs/*.md` embedded in flowd: only the image build and `make build` copy them in, a plain
  `go build` flowd carries none (warns at start, leaves the sandbox's old docs).
- Event model source `contract/events.schema.json`, API source `backend/api/openapi.json`; `*.gen.go`/`*.gen.ts`
  come from `internal/contractgen` (`CONTRACTGEN_UPDATE=1 go test ./internal/contractgen/`), never by hand.
  The generator reads a JSON Schema subset and refuses the rest on purpose.
- Every API route is registered in `internal/httpapi/routes.go`, checked against the spec; areas implement their
  interface in `areas.go` in their own package. Unwired areas and an unwired Guard answer `not_implemented`.

## Working conventions
- Commit subjects + PR titles: Go style `area: what` (`server: …`, `flowd: …`, `ui: …`, `sidecar: …`), gated by ship; release notes list them by area.
- Fresh clone: `make hooks` before the first push (no Makefile: `go run github.com/trick77/ship@master hooks`; check, conform and init install it too); without the pre-push hook a push skips the gate.
- No hook → no gate at all: CI skips own PRs. In a Flow sandbox the push's gate takes 3 to 4 min on a quiet
  machine (Dec 2026), longer under load: `git push` in the background, never `--no-verify`.
- Go tests open a database with `storetest.Open(t)`, never `store.Open`: every migration again per test, slow without failing.
- A new test names a defect no existing test catches: break the code, only the new one goes red. Else extend a table
  row or write none. No tests of fakes, literals, types or removed things. Go tests went from 1404 to 2544 in 13 days
  after a purge (Dec 2026).
- Merge from a Flow sandbox: `flowd land <pr>` (docs/course.md, "Landing"), so sessions on the same files take turns.
- Env vars: `BACKEND_*`, never the project name (a rename then touches no config). Host-only names Flow never reads (`PROXY_NETWORK`, `DOCKER_NETWORK`, `INCUS_CERT_DIR`, `CONTAINER_ADDRESS`, host-setup's) stay unprefixed. `PUBLIC_FQDN` too, the family's name for the Traefik host in every repo: compose hands it to Flow as `BACKEND_PUBLIC_FQDN`. llmwire's `LLMWIRE_*` (helper model's key) too: llmwire reads them, same names in every app on it.
- Driving the UI (no backend, stubbed API): `ui/drive/example.mjs` shows how; a check's own scripts and shots go to
  `.scratch/` in the worktree's parent directory. A new page's API paths go into `ui/drive/data.ts`.
- UI strings only through i18next, one namespace per UI area (`ui/src/i18n/locales/en/<area>.ts`), English only.
  Locale `en-CH`: numbers, dates, times via `ui/src/i18n/format.ts` (1'234.5, 26.11.2026, 14:05).
- `course` is a code name only. To the owner never "course" or "Kurs" (user: "ich weiss einfach nicht was kurs
  bedeutet"): the whole is "Ablauf" ("process"), its four stations (Planning, Workshop, Inspection, Shipping) are
  "Phasen" ("phases"), a single point goes by its name ("der Merge ist offen"). Plans, questions and reports
  included; identifiers and paths stay in backticks.
- MCP tool text and the MCP note are budgeted per tool (`mcp/budget_test.go`, note tests): a new tool, a higher ceiling or a size beyond its slack only on the owner's word.
