# Review rules

## Important

A finding of one of these classes is always reported as important:

- A leak out of the sandbox network, or a hole in the egress decision.
- A gap in the merge guard, the spec guard or the implementer denies: anything that fails open where it must fail closed.
- A deletion or weakening of the gate setup: `ship.yaml` removed, the pre-push hook setup (`make hooks`) removed or bypassed.
- A change to `REVIEW.md` itself, or a rule removed from or weakened in `AGENTS.md`.
- A credential in an environment variable handed to an agent, in a log line or in an API/tool answer.
- A contract break: code against `backend/api/openapi.json` or `contract/events.schema.json`, an event the UI or sidecar cannot read.
- A migration that does not boot: number clash, not idempotent on the existing schema.
- A test that turns red under load: waits on time instead of an event, a wall-time bound as assertion, a sleep as synchronisation.

## Nits

At most 5, and only where they cost readability. No style preferences a formatter or linter already decides.

## Skip

Generated files; their own tests check them:

- `*.gen.go`, `*.gen.ts`
- `docs/schema.md`
- `backend/web/dist`
- Lockfiles: `go.sum`, `package-lock.json`
