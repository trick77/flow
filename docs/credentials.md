# Credentials, one place in flowd

How a key or token gets from Flow to the process that needs it, and who keeps it on the way.

- **Decision.** Flow pushes the whole set with `PUT /v1/env` (`flowdproto.Env`, monotonic revision); flowd's
  credentials component is the only code that writes credentials anywhere in a sandbox. Nothing that rotates is
  ever a process environment variable:
  - git: flowd writes `/etc/gitconfig` at its start with `git config --file` (other entries stay):
    `credential.https://github.com.helper = /opt/flow/bin/flowd git-credential` (an absolute path: git runs it as
    written and appends `get`/`store`/`erase`), `push.default=current`, `push.autoSetupRemote=true`. System-wide,
    so session units, terminals, setup scripts (private submodules, Go modules fetched over git) and flowd's own
    clones all use it. The helper asks flowd over `flowd.sock` (0666 in root's 0711 `/run/flow`; its other
    requests are `flowd mcp`'s control (transport.md) and the hooks' admits; no part of the bearer API) on every `get` and stores nothing;
    username = the login, password = the token, `password_expiry_utc` set. A token with under a minute left is not handed out: the helper waits up to
    10 s for the push of the renewed one. Without a token it writes the reason to stderr and answers nothing, so
    git fails with its own error; public clones never ask. The URL form `x-access-token:<token>@` is never used (it
    would put the token into process arguments and `.git/config`). Go's private modules over https need only
    this, plus `GOPRIVATE`/`GONOSUMDB` naming them (environment, not git config: set per repository, e.g. in
    `.flow/setup.sh` or the repository's own config; Flow sets none).
  - push: session branches are made with `--no-track` (no upstream), so a bare `git push` publishes the branch
    under its own name and sets the upstream (`push.default=current` also keeps a branch that tracks the default
    branch from pushing to it). flowd's one push of its own: a repository without a single ref (just created on
    GitHub) gets an empty `Initial commit` on its default branch before the clone, authored with the profile's
    identity (none → the checkout fails, no stand-in author); otherwise nothing could be cut from the default branch,
    and the first session branch pushed would become the repository's default on GitHub.
  - gh: `GH_CONFIG_DIR=/run/flow/credentials/gh` (root 0755); flowd rewrites `hosts.yml` (root 0644; temp file +
    rename) on every newer push: `github.com: {users: {<login>: {oauth_token}}, oauth_token, user, git_protocol:
    https}`, the layout gh itself writes since multiple accounts, plus `config.yml` `version: "1"`. Removed when
    the set carries no token. gh reads the token from `hosts.<host>.oauth_token` when no `GH_TOKEN`/`GITHUB_TOKEN`
    is set ([go-gh auth](https://github.com/cli/go-gh/blob/trunk/pkg/auth/auth.go)), and every run is a new
    process that reads the file. Not `GH_TOKEN`: frozen at process start, stale after 8 hours. The spec still
    names `GH_TOKEN`; this follows the coordinator's later instruction.
  - git identity: `user.name`/`user.email` from the profile in `/etc/gitconfig` (both or neither), rewritten with
    `git config --file` (values as arguments) on every newer push, so running sessions follow a change at once; a
    push without an identity removes both. Serialized, from the set held at the time; a write that failed is owed
    and retried at the next push, same revision or not. Not `GIT_AUTHOR_*`/`GIT_COMMITTER_*` in the unit
    environment: agents check `git config user.email`, which ignores those variables, saw nothing and made up an
    identity, and a unit's environment reached only units started afterwards. Nothing in Flow sets those variables
    any more, and the host no longer passes them on (a stale one would override the live config). The system config
    is git's lowest level, and agents that found no identity wrote one with `git config --global`: so each push
    that carries an identity also removes `user.name`/`user.email` (only those keys, as the agent user) from the
    agent's global files `/home/flow/.gitconfig` and `$XDG_CONFIG_HOME/git/config`, which would outrank it; a push
    without one leaves them alone. A repository's own `user.*` (`.git/config`) still wins over it, git's precedence.
  - project list (no credential, same set): `Env.Projects`, every project with its repositories, none marked
    `current` (`flowd mcp` marks the caller's project from the project id in the session's environment); flowd rewrites `/run/flow/projects.json` (root 0644, temp file + rename) on every push that
    carries a list, an empty one included (no project left: the file then lists none). A push without one (the
    projects table unreadable, logged) leaves the file as it is: the list never fails a push, credentials and
    bring-ups do not depend on it. A failed write is retried at the next push, same revision or not. A project created, changed or deleted pushes the set to the warm sandbox only when the list
    (names, repositories) changed: a colour or default model pushes nothing. Read by `list_projects` (see tools.md).
- **Claude, per session** (owner decision): `claudeAuth` on the session (DB, API, `SessionSpec`, `session.started`),
  default `subscription_token`. flowd sets exactly one: `CLAUDE_CODE_OAUTH_TOKEN` (the one-year token from
  `claude setup-token`) for `subscription_token`, nothing for `subscription_login` (CLI login on the home volume),
  `ANTHROPIC_API_KEY` for `api_key`. Delivery: flowd keeps the last `PUT /v1/env` in memory (a restart reports
  revision 0) and starts no host or terminal unit before the first push: it answers `busy`, Flow forgets its
  connection, and the bring-up that follows pushes the set (a unit can never start without its credential). At
  every host start flowd writes the unit's `EnvironmentFile`
  (`layout.SessionEnvFile`, tmpfs, root 0600; never `spec.json`, which is on disk) with that one variable, a
  fresh `BACKEND_MCP_TOKEN` and the headers of the session's central MCP servers (`BACKEND_MCP_HEADERS`, see tools.md); a
  stop removes it. The host passes on only the variable of the session's
  mode (processes.md, Sidecar environment). Documented precedence, highest first: cloud-provider variables,
  `ANTHROPIC_AUTH_TOKEN`, `ANTHROPIC_API_KEY`, `apiKeyHelper`, `CLAUDE_CODE_OAUTH_TOKEN`, profile credentials,
  `/login` credentials ([authentication](https://code.claude.com/docs/en/authentication),
  [env-vars](https://code.claude.com/docs/en/env-vars)). So flowd also removes the cloud-provider variables and
  `ANTHROPIC_AUTH_TOKEN` from host environments. An `apiKeyHelper` in the user settings on the home volume would win
  over a subscription token; the config sync links `CLAUDE.md` and the skills directory, never writes settings, so
  only the owner puts one there. Neither secret rotates. A replaced one reaches a session at
  its next host start, and the next message brings that about: flowd compares the environment file with the set it
  holds (`SessionState.credentialStale`, never the value), and Flow stops a quiet host on an old one before it sends
  (lifecycles.md, Session idle).
- OpenCode provider keys: the keys are Flow's switch for the sandbox's `opencode serve` unit (transient,
  `flow-opencode.service`): flowd starts it while `providers.env` holds one and stops it without. Both files are
  written at every environment push; `opencode.env` beside the keys holds the unit's HTTP password (flowd's own, made
  once per boot); the commands OpenCode runs commit as the identity in `/etc/gitconfig`, like every git. An OpenCode session's host gets that
  password as `OPENCODE_PASSWORD` in its session environment file, read from `opencode.env` — or, when the unit never
  ran in this boot, made there by flowd at that host start, since the password depends on no provider key. A restart
  or a stop waits for the running OpenCode turns, for at most 10 minutes; an owed one is a marker file beside the
  two, so a restarted flowd carries it out instead of losing it. The unit runs with
  `OPENCODE_CONFIG=/etc/flow/opencode.json`, which flowd writes at its start (root 0644): `{"share": "disabled",
  "autoupdate": false}` plus the load admission's plugin (`/etc/flow/opencode-admit`, written beside it) and a deny
  of `opencode_api` (serve's own API, `docs/processes.md`), merged over the owner's global config.
  `skills` names `/srv/flow-home/claude/skills`, the same place as Claude Code's user
  skills (the config sync's link or the owner's own directory there), so an unlink removes them from both agents; a
  running `opencode serve` picks up a link written or removed later without a restart (measured, 2.5.1); after it the
  image's own skills, `/etc/claude-code/.claude/skills`. A public
  share link would publish the session's code
  on OpenCode's service, outside Flow and the owner's view; the CLI is the image's, never updated in place. It also
  prices the Xiaomi token plan's models, every region, at the pay-as-you-go API price (models.dev lists them at 0):
  Flow always shows API cost, whatever plan or region a key is on. serve reads the config and the plugin only at its
  start and the unit outlives flowd: a flowd start that finds either changed owes the unit a restart.
- **Session secrets**: a value the owner typed for one secret request of one session. The server trims white space
  (Unicode White_Space and U+FEFF) off both ends and keeps the rest as typed; a value still holding a line break then
  ends in one `\n` (OpenSSH 10.5 refuses a private key file without its final newline). Its body bound applies
  before the trim: a body padded past it is refused although the trimmed value would fit.
  `PUT /v1/sessions/{id}/secrets/{key}` (raw body, `application/octet-stream`, never JSON, at most `flowdproto.MaxSecret`,
  64 KiB; 413 beyond) stages it at `layout.SecretPendingFile` (`/run/flow/secrets/<id>/.pending/<key>`, tmpfs, agent
  0600, temp file + rename, every step through an `os.Root` on the session's directory: below it everything is the
  agent's); `key` is `layout.SecretKey(requestId)`, hex of a sha256 prefix, since a provider's request id need not be
  a valid name. `DELETE` on the same route removes the staged value, a missing one is no error. flowd never writes
  the secret itself: the session's host renames the staged file to `layout.SecretFile`
  (`/run/flow/secrets/<id>/<name>`, the request's `input.name`) when it accepts the server's `permission.reply`
  `allow_once` with `provided`, replacing an earlier secret of that name only then, and removes it when the request
  ends any other way (deny, expiry, interrupt, a newer request). The host runs as the agent user, whose directories
  these are. Every session stop (stop or archive) removes the session's directory, except the one that restarts the host on a
  replaced Claude credential (`?restart=true`): the new host reads the secrets again. No log line, error text or event
  of Flow's own path carries the value; refusals name the length. Every session of a sandbox runs as the same user:
  this keeps a value off disk and out of logs, it does not separate sessions from each other.
  An agent can still print a value by mistake (`env`, `cat` of the secret's file), so the host masks content events
  before it appends them to `events.jsonl` or sends them as a live frame or live snapshot: secrets in their JSON
  strings become `[redacted]` (`internal/redact`). By exact value it knows the session's secrets (read once at their
  final place after it moved a staged value in, and from the session's secrets directory when it starts; a replaced
  value stays known until the host ends) and the credentials in its own environment (`CLAUDE_CODE_OAUTH_TOKEN` or
  `ANTHROPIC_API_KEY`, `OPENCODE_PASSWORD`, `BACKEND_MCP_TOKEN`, every value of `BACKEND_MCP_HEADERS`, sensitive or
  not, as the variable does not say, and its token after an auth scheme). Values under 10 bytes are not masked. Besides the
  whole value the host masks the key-material lines of a multi-line value (lines of 20+ base64-like characters with
  letters and digits, a PEM body); other lines of such a value (a config file given as one secret) are masked only
  when the value is printed whole. By shape, as the host does not hold them: GitHub tokens (`ghp_`, `gho_`, `ghu_`,
  `ghs_`, `ghr_` plus 36+ letters and digits; `github_pat_` plus 60+), `sk-` keys whose body has a run of 20+ letters
  and digits (this covers `sk-ant-` keys), Flow's API tokens; masked wherever they stand, also right after other
  text. Identifiers that merely start with such a prefix stay. Not bearer headers or URL userinfo (those only the log
  readers' redaction covers). Object keys and id fields (`id`, `…Id`, `…Ids`: request, tool, block, question and
  option ids) are never rewritten, so replies keep matching their requests; but below a tool's raw `input` and a
  passthrough's `raw` the keys are another program's, and id fields are masked like the rest (an `accessKeyId` may hold
  a secret). Masked kinds:
  `assistant.text`, `assistant.thinking`, `assistant.text_delta`, `tool.started`, `tool.finished`,
  `provider.passthrough`, `notice`, `permission.requested`, `permission.resolved`, `question.asked`,
  `question.resolved`, `plan.proposed`, `plan.resolved`, the todo and schedule events,
  `child.started`, `child.reported`, `live.snapshot`, `course.refused`, `mcp.status` (a server's error may echo its headers). The
  owner's messages stay as written (`message.user`, `message.queued`: the host rebuilds its queue from the log and
  delivers queued messages from it), as do settings, worktree and status events; a message of origin
  `parent_session` (the `create_session` prompt included), `peer_session` or `handoff` the host masks with the
  receiving session's known secrets and token shapes when its `message.send` arrives, before it is logged as
  `message.queued` or `message.user` and before the agent gets it. A control request goes to Flow past the host, so
  flowd masks its data before it leaves, with token shapes and the calling session's secrets as its secrets directory
  holds them at that moment (staged ones left out); references and fixed words (`id`, `session`, `project`, `kind` …)
  stay. A secret that cannot be read is logged and the request goes on. Assistant text deltas are masked as a stream per block: text that may still become a known value or a token
  is held back until it is decided (at most 512 bytes), so the live frames and the live snapshot never carry a split
  secret; the snapshot holds the text shown so far. It guards against mistakes, not against an agent that splits or
  encodes a value on purpose. Limits: a known value longer than 512 bytes that arrives in pieces (only its
  key-material lines are still caught); a value cut by the 16 KiB head/tail cut leaves a fragment; logs written
  before this are not rewritten; the provider's own transcript, OpenCode's database, the SDK recording and the shell
  context handed to the agent are not masked; a host started before the update masks only after its next start.
  OpenCode provider keys live in `opencode serve`'s environment, not the host's: only the token shapes catch them, a
  key of another format printed by an agent stays visible. A session stop removes the session's secrets directory,
  so a host started afterwards no longer knows those values (nor one replaced before the stop): a copy the agent
  wrote elsewhere, against the tool's rules, then prints unmasked. An allow-always remembered from a masked
  `permission.requested` no longer matches after a host restart, so the owner is asked again. Redaction for API-token
  readers of the log (`internal/redact`, `String`) knows shapes only and covers old logs too: it runs ship's
  `kit/logging` redaction first, then masks further forms (Basic credentials, `X-Api-Key` values, a token alone as a
  web URL's userinfo, Flow's tokens; the list: lifecycles.md, Server log).
- **GitHub App, Flow side** (`internal/github`, sources:
  [user tokens](https://docs.github.com/en/apps/creating-github-apps/authenticating-with-a-github-app/generating-a-user-access-token-for-a-github-app),
  [refresh](https://docs.github.com/en/apps/creating-github-apps/authenticating-with-a-github-app/refreshing-user-access-tokens)).
  `BACKEND_GITHUB_CLIENT_ID` only: the device flow and the refresh need no client secret ("required unless the
  user access token was generated using the device flow"); unset → `GitHubConnection.available=false`, GitHub
  routes `not_implemented`, anonymous default-branch lookups. Device flow: one code at a time (a start while one
  is out returns it), the device code stays in Flow, GitHub is polled at most at its interval (+5 s per
  `slow_down`), a browser poll in between is answered `pending` from memory; `access_denied` → `disconnected`,
  `expired_token` → `expired`, other OAuth errors end the code with `upstream`, network failures keep it. A
  confirmed code keeps its tokens with the flow until `GET /user` and the connect succeeded (a failed `/user`
  answers `pending`, the next poll reads it again; the code's expiry no longer drops them), for at most 10 minutes
  from the confirmation; a 4xx from `/user` (429 aside) ends it at once with `upstream`. A poll while Flow holds
  no code answers the connection as it stands with `noCode` (a Flow restart, another tab's poll, a lost answer, a
  page shown again: never read as a denial, the UI says start again); an error answer carrying an API code means
  the code is over, the UI stops polling; a 5xx without one (a proxy's page) is a lost answer, polled again. The start answers the seconds left
  as well: the UI counts its deadline from them with its own clock (clocks differ), the poll's `expired` decides.
  The connection is one `credentials` row (kind `github`): login, expiries, sealed `{accessToken, refreshToken,
  expiries, accountId}`. One mutex holds every load, renewal, connect and disconnect, released only during a
  renewal's call to GitHub, which is marked single-flight: a refresh rotates the refresh token and kills the old
  access token ("Once you use a refresh token, that refresh token and the old user access token will no longer
  work"), so two renewals must never run. Callers wait for a renewal under way (it kills their token), except
  after a failed one: then they get the kept token at once, only the loop retries (each tick; others after a
  tick), so a hanging token endpoint stalls a caller at most once. A renewal's answer is dropped when a disconnect
  or connect came in meanwhile. Disconnect takes the device flow's lock first (the poll's order), so a poll
  reading the account finishes its connect and the disconnect then removes it. Renewal 15 minutes before the 8-hour
  token ends (once per token's life; every renewal cuts off the old token until the push lands), from a one-minute
  loop and from any use; never at Flow's start while the stored token is valid; not under the caller's context
  (a cut request must not lose the only valid refresh token). The new pair is stored before the access token is
  handed out; a failed write keeps it in memory and is retried, GitHub is never asked again with the burned one
  (a lost connection's failed write too, before anything else: a restart must not send the refused token again).
  Each renewal pushes the set to the warm sandbox at once (`credentials.Service.Changed`): push-driven because flowd
  cannot dial Flow. Network errors, 5xx and 429 (whatever their body) and answers without an OAuth error are
  transient (the token is handed out while valid, then `expired`). Only a known refusal drops the tokens:
  `bad_refresh_token` (GitHub's answer for a used, expired or revoked refresh token; GitHub's docs enumerate no
  refresh error codes, it is observed, community discussion 24745) or RFC 6749's `invalid_grant`; or the refresh
  token past its six months, checked locally. That keeps the row's login: `GitHubConnection.state=expired`
  ("connect again"), the set carries `disconnected`, and it is never retried. `incorrect_client_credentials` is
  Flow's configuration and keeps the authorization; any other code is logged and kept, GitHub asked again after
  5 minutes, never a discard. A crash between GitHub's answer and the write leaves the burned token stored: the
  next renewal gets that refusal and reports it the same way. Disconnect deletes the stored row by kind (not by
  the id in memory, which a reconnect whose write failed has replaced) and pushes; no revoke call (GitHub's revoke endpoints need the client secret). `listGitHubRepos`:
  `GET /user/installations` and `/user/installations/{id}/repositories` with the user token (what the App is
  installed on and the owner can reach), deduplicated, sorted, at most 1000. `listGitHubInstallations`: the same
  installations read, compared with the permissions Flow needs (Actions, Contents, Pull requests, Workflows write;
  Metadata read); Settings warns with links to the App's permissions and the installation page, where GitHub keeps
  a raised permission waiting for acceptance. Default branch: `GET /repos/{name}`
  with the token, anonymous on 404 (public repositories outside the installation), on 401/403 (authorization
  revoked on GitHub, an org's SSO) and while not connected; a repository neither finds is `github_not_connected`
  while not connected, `upstream` when the token was refused, else `invalid_request`. The token goes
  only into the `Authorization` header and form bodies, never a URL, log or API answer.
- **Flow unreachable for more than 8 hours:** the token in flowd expires; the git helper fails with
  `flow: GitHub token expired (github_token_expired); Flow will renew it` (gh, reading the file, gets GitHub's 401),
  flowd adds a `notice {code: github_token_expired}` to the session whose git asked (the helper's process is found
  in its session unit's cgroup by `SO_PEERCRED`; at most one per session and code in 10 minutes, counted only
  once the host logged it, forgotten when the session is removed; through `hostproto` `notice`; terminals and setup scripts get the stderr line only), the turn sees a normal command
  failure instead of a hang. The next `PUT /v1/env` fixes it.
- **Refresh token invalid, or not connected:** the set carries `githubState: disconnected` and no token; the helper
  fails at once with `github_disconnected` and the session gets `notice {github_disconnected}`; the owner
  (re)connects with the device flow.
- **Flow side** (`internal/credentials`): the API's `createApiKey` stores the subscription token (`claude_token`),
  the Anthropic key (`anthropic`) or an OpenCode provider key (`opencode_provider`, `<PROVIDER>_API_KEY`) sealed,
  one per kind and provider; a second replaces the first with a new id and `createdAt`, which is the status the
  API reports (`getConnections`: kind, label, variable, since when, never the value; no schema addition was
  needed). The subscription login stores nothing. The whole set is pushed at every bring-up (after a delivery's
  restart) and, after a change, to the sandbox while warm without starting it (one still in setup gets it once its
  bring-up ends). `Env.revision` is the clock's
  microseconds, taken before the store is read: it grows across Flow restarts and a push from an older read never
  wins. A value with a control character or past 4 KiB is refused without echo; values reach no log, error, event
  log, spec file or command line (tests scan the logs of a push; measured in the lab: only the session's
  `EnvironmentFile` and its host's environment hold it). The agent catalog (`GET /api/agents`, `internal/sessions`)
  always lists OpenCode's models, available once a stored provider key names one of their providers: its hand-kept
  table knows `deepseek` (DeepSeek Flash) and `xiaomi` (MiMo-V2.6-Pro, OpenCode's provider `xiaomi-token-plan-sgp`,
  env `XIAOMI_API_KEY`), and a key of another provider leaves the entry unavailable. OpenCode's default model, in the
  catalog and for a started session without one, is DeepSeek Flash while its key is stored or none is, else the
  first model in table order whose key is.

  Each provider declares its `capabilities` in the catalog: `taskStop` (one background task stops by its id),
  `taskStopInTurn` (that stop works whatever turn is open; OpenCode's acts only with no turn open, or in a turn
  covering a background subagent while the session's own run is not going, and is dropped silently otherwise; the
  UI approximates that as "no turn open, or the open turn is the agent's own" and releases a taken stop after a
  while so a dropped one can be tried again), `autoAsks` (auto still asks before risky
  commands), `planApproval` (a plan turn ends in a plan the owner approves or rejects), `steer` (a message can be
  handed into a running turn: Claude through the sidecar's prompt stream, OpenCode as a prompt with `delivery: steer`).
  The UI reads them for the
  task stop and the mode hints; where a capability exists, it decides, not the provider name. A harness limit is
  declared there, not emulated.

  The server follows the same rule: `providerSpecs` (`internal/sessions/providers.go`) describes each provider once
  (models, default model, efforts, capabilities, the compositions it can lead, whether the config syncs before its
  host starts), and the catalog, session creation and the config sync read it. A new provider or model is entered
  there. Three things stay by provider name, because they are different mechanisms and not values of one property:
  billing (metering counts and prices each provider's usage its own way), sign-in (Claude's credential modes and
  login, OpenCode's key per model provider) and process management (each harness has its own host process, adapter
  and terminal command).
- Encryption at rest: `kit/secret` only compares secrets in constant time; it has no encryption. Flow seals with
  AES-256-GCM (standard library) behind `credentials.Sealer`, key from `BACKEND_SEAL_KEY` (32 bytes, base64),
  required in oidc mode; dev mode without it makes a key per start and says so loudly (stored credentials are lost
  at the next restart). Key rotation is not built: a new key makes every sealed value unreadable; a stored
  credential is then skipped with a warning and left out of `getConnections` (store it again), a flowd token is
  made again (see transport.md).
