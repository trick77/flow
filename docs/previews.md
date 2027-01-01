# Previews and screenshots

How the owner sees what an agent built: a dev server on its own host, a picture taken without a display.

## Previews

A dev server a session runs in the sandbox is reached at `preview-<short>-<port>.<preview domain>`
(`BACKEND_PREVIEW_DOMAIN`; `localhost` in dev mode, where the URL carries Flow's port and http). Unset in oidc mode,
previews are off. The expected setup is Flow's own FQDN (`preview-<short>-<port>.flow.example.com`). Flow's own host
is never a preview host, since it carries no label before the domain. The setup shares Flow's site, so the browser
sends the preview hosts, which serve code the agents wrote, every cookie set for the parent domain
(`Domain=example.com`), the identity provider's sign-in among them. The drop list (`BACKEND_PREVIEW_DROP_COOKIES`,
default `authelia_session`) keeps those out of the apps; any other app's parent-domain cookie must be added to it. A
preview domain on a site of its own avoids the issue entirely: no cookie of Flow's site reaches it. `short` is the last 12 hex digits of the
session id (a UUIDv7's random last group), the port is canonical 0-65535; exactly one label sits before the domain. Flow dispatches such hosts before anything else, so a
preview host never reaches `/api/*` or the UI; the request goes through flowd's `Port` reverse proxy (HTTP and
WebSocket) to localhost:<port> inside the sandbox. A host whose short id matches no session, or more than one, or an
archived one, is a 404 page; a sandbox that is not warm a 503 page: a preview never starts the sandbox. The cookie
is checked before the session is looked up, so a request without one costs no database query; a lookup is reused for
30 s (an archive takes effect within that). Each served request counts as activity of the session (`Touch`, at most
once a minute). Preview requests are not in the server log: an app's 502 or a dev server's every asset is its
session's traffic. Flow's own failed hop to flowd is a WARN `flowd proxy` (`target`, `err`), at most one per target
per 30 s (across re-dials); lines held back are counted in `suppressed=<n>` on the next line, or on one written when
the window closes; a browser that went away mid-request stays debug.

Instead, each request once its session is known (the 503 and other-session pages included) goes to that session's
request log in Flow's memory: method, path, port, status (101 for a WebSocket upgrade, its duration the socket's
life), duration. The path goes without the query, and an opaque segment or dot-separated part of one (32 or more of
`A-Za-z0-9_-` with a letter and a digit: a token, a JWT's parts or a signed id) reads `…`, as a query could carry one; at most 2048 bytes. Two rings: the last
5000 requests and, apart, the last 1000 with status 400 and up, so an asset flood never pushes a 5xx out;
`errors=true` reads that ring alone. Owner decision: no database; a restart empties it. `Forget` (the sessions area's
`Archived` hook: an archive, a failed create's delete) drops it with the rest; a request in flight takes its log inside
its `begin` window, so one that began before the archive never makes it again; a log unwritten for 24 h is dropped
too, the backstop for a session gone without the hook. Each log has a random `log` name:
a reader holding another one (a restart, a log made again) reads the tail again, as seqs start over. `readPreviewLog`
(`GET /api/sessions/{id}/preview-log`, `after`/`tail` as the setup log, an API token too) reads it without touching
the sandbox, for the agent's `preview` tool and API clients; the UI does not show it (owner decision). A request turned away before its session is known (not a
preview host, another site, signed out, no such session) is an INFO `preview refused` (`host`, `status`, `reason`,
`method`, `path` as stored); a refused ticket stays the WARN it was.

Previews open only in a browser tab of their own (the header's Preview button points it at a ticket); Flow frames
nothing (owner decision). The one exception: images of the session (`png`, `jpg`, `jpeg`, `gif`, `webp`) are shown
inside Flow through `readPreviewImage`, never an app or HTML.

- Port 0: the files of the session's directory, for HTML an agent wrote without a dev server. Served through flowd's
  `GET /v1/sessions/{id}/files/{path...}`; a first segment naming a worktree of the session makes that worktree the
  root (its directory missing: 404, no fall back), otherwise the root is the session directory and the whole path lies
  in it, the first segment not checked as a name. `/` itself is still a 404 page; a session that works in
  another one (a build forked from its spec session, an implementer) has an empty directory of its own, so its port 0
  serves the one it works in (`sharedCwd`), under its own host: the header's list, the cards and the request log know
  only that host. Read-only: GET and HEAD (else a 405 page), no `.git` segment, through a link neither, no listing, a directory
  redirects to its slash (a relative `./<name>/`) and serves its `index.html`, `Cache-Control: no-store`. flowd runs
  as root, while the agent owns the session directory and can rewrite spec.json: either root comes from the
  layout (session's validated project dir and name, + the first segment for a worktree), never the spec's path; it must be a real
  directory, not a symlink, owned by the agent uid (checked before and after opening); every open goes through an
  `os.Root` of it (no way out by `..` or a symlink), non-blocking (a planted FIFO cannot hold the request), regular
  files only, and the opened file's owner must be the agent uid, so a root-only file reachable by any trick (swapped
  directory, hard link) is refused; every refusal is the same 404 page. Same
  ticket, cookie and site rule as a port; the other-session port check does not apply, the host's short id already
  names the session. What the signed-in owner can read there: every agent-owned file of the session directory, not only
  the worktrees' (`.git` aside), untracked and ignored ones too, an `.env` among them. The agent reads them anyway; the cookie and the site rule keep everyone
  else out.
- Images inside Flow: `readPreviewImage` (`GET /api/sessions/{id}/preview-image?path=<path>`) serves an image of port 0
  on Flow's own origin, behind Flow's sign-in: an `<img>` in Flow's page cannot use the preview host, whose cookie only
  a ticket in a tab sets. `path` is the path of the port 0 address as it stands there (escaped, no query or fragment:
  `/.scratch/shot-1.png`, `/<worktree>/docs/x.png`), decoded once and cleaned as on the host; flowd's files route
  makes the same checks. Only the five extensions, any case, else `invalid_request`: no SVG, its script could run on
  Flow's origin. The type is fixed by the extension, never flowd's, with `nosniff` and CSP `default-src 'none';
  sandbox`; no other header of flowd's passes but `Content-Length`. `Cache-Control: private, no-cache` with an `ETag`
  of the file's time and size: an unchanged picture costs a 304. No `Last-Modified`, and `If-Modified-Since` does not
  reach flowd: a picture replaced by an older file, or within the same second, would stay the old one. A browser also
  keeps a picture its page already shows, whatever the headers say, so the UI adds `&v=<when the answer naming it was
  written>`, which the route ignores. Over 20 MB (or without a length): `invalid_request`. Any other answer of flowd's
  (404, a directory's redirect) is `not_found`; a sandbox not warm or a flowd that cannot be reached
  `sandbox_unavailable`, never started for it. No activity of the session (`Touch`) and not in its request log.
- Ticket: `createPreviewTicket` hands the UI `<preview origin>/__flow/ticket?t=<token>`: 32 random bytes, in memory,
  valid 60 s, one use, bound to that host. Optional `to`: the path (query allowed) the redeem lands on instead of `/`;
  a single leading slash, no `//`, no backslash (a browser may read it as a slash), no control characters, at most
  2048 bytes, else `invalid_request`. Redeemed, it sets the host's cookie and answers 303 with `to` as a relative
  `Location` (never `http.Redirect`, which would clean it; relative, it cannot leave the preview origin) and
  `Referrer-Policy: strict-origin` (the redirected request keeps the navigation's Referer, Flow's origin, which the
  site rule below needs; the token is never in a Referer, the referrer is the page that navigated) and
  `Cache-Control: no-store`; a failed redemption is a 403 page with `no-referrer` and logged, never the token (the
  access log never logs a query).
- Signed out (no valid cookie): a 403 page linking to Flow's origin with `?preview=<host label>&to=<path asked for>`,
  so the UI can open that preview from its session and land on the same path. Built before any session lookup: the
  label and path come from the request alone, a request without a cookie still costs no database query.
- Cookie: `__Host-flow-preview` (Secure, HttpOnly, Path=/, no Domain, SameSite=Lax), value
  `<expiry unix>.<HMAC-SHA256(key, host|expiry)>`, 12 h, so it holds for its host only. `__Host-` and the HMAC bind
  it to the exact host: one session's preview cannot read or reuse another's. The ticket is a top-level navigation,
  which a Lax cookie serves; nothing frames a preview. Other sites are kept out by the site rule below too. Dev mode
  (http) sets `flow-preview`, not Secure. The key is
  HKDF-SHA256 of `BACKEND_SESSION_SECRET` (info "flow preview cookie"), random per process in dev mode: a restart
  there signs previews out. Every request but the ticket needs it, else the signed-out page.
- Cookies to the app: the browser's cookies as it sent them (a dev app's login works), but for Flow's preview cookie
  and the drop list's names (exact, case-sensitive); `Authorization` never. A parent-domain cookie missing from the
  list reaches every preview app.
- Stripped from the answer: every `Set-Cookie` with a `Domain` attribute (it would reach every session's previews on
  the preview domain, or Flow's whole site) or naming Flow's preview cookie or a drop-list name; host-only ones pass.
  The WebSocket 101 included.
- Site rule: a request whose `Sec-Fetch-Site` is `same-site` or `cross-site` is admitted only when its `Origin`, or
  without one its `Referer`, is Flow's own origin (`https://<BACKEND_PUBLIC_FQDN>`; in dev mode any http origin on
  `localhost`, `127.0.0.1` or `[::1]`, whatever its port, so the UI on Vite's dev server counts) or a preview host
  of the same session; else 403. That refuses a no-cors GET from another
  session's preview page (no Origin, `referrerPolicy: 'no-referrer'`, the cookie riding along) and any other site.
  Navigations Flow starts (the new tab it points at the ticket) carry Flow's origin as Referer.
  `same-origin`, `none` or no fetch metadata: refused when `Origin`, or a `Referer` without `Sec-Fetch-Site`,
  names anything else than Flow's own origin, a preview host of the same session or the request's own host; neither
  sent passes. Previews of one session share its trust.
- Listing: `listPreviews` reads flowd's port scan (`Ports`) and holds only what listens: the session's own listeners
  and unattributed ones (`shared`). A stray (`Listener.stray`) is not `shared`: every
  session's list flags it `stray` until it was opened there, by a ticket for it or a request to its
  host (any session's host proxies it). The UI keeps a flagged one out of the Preview button, while the timeline's
  cards and links still open it. A ticket's or request's opening is kept in Flow's memory per session, only while the
  scan shows the stray. flowd's own error answer to the scan is `upstream`; a flowd that cannot be reached is
  `sandbox_unavailable`. The UI shows the list under the header's Preview button; a lone target (port or file)
  opens on the button's click without the list, unless a signed-out preview page asked for one (owner decision).
- Residual risk: a preview page's script can still set a cookie with `Domain=<preview domain>` through
  `document.cookie`, which Flow cannot strip. It reaches every session's previews (one session's app could plant a
  cookie in another's). Under Flow's FQDN that `Domain=<preview domain>` cookie reaches Flow itself as well; inside
  Flow's site a script can also set one for the parent domain, which Flow and the identity provider receive: it could
  fixate a cookie of the identity provider. Flow's own cookies are `__Host-` and immune; a preview domain on a site of
  its own closes the rest.

## Screenshots without a display

A Playwright screenshot in the sandbox needs no display: the browsers run headless. The image installs Playwright
with Chromium and WebKit into `/opt/ms-playwright` (`layout.PlaywrightDir`, owned by the agent user; the home
volume is not mounted when the image is built, so the browsers cannot live there), and every session unit's
environment points `PLAYWRIGHT_BROWSERS_PATH` at it (`host/claude/env.go`). The image check proves the way it
works: Chromium launches headless with its own sandbox (it refuses to start without a usable one), loads a page and
writes a screenshot; WebKit launches and renders (`deploy/image/check.sh`).

The file belongs to no repository, so it goes to the session's `.scratch/` (processes.md, Scratch directory): an
untracked file in a worktree would hold a push back. The owner opens it through `preview` (Flow's note names the
call): the scratch directory is served as part of the session directory's files, at `/.scratch/<name>` of the
session's preview address ("Previews" above).
