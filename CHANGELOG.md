# Changelog

Changes a service built on neokit could notice. Releases are minor tags only
(`v0.x.0`).

## Unreleased

## v0.34.0 — 2026-12-20

### Security

- **`fiberx`: a request the server refuses is no longer echoed back.** Fiber
  answered a malformed request with fasthttp's parser error, which quotes the
  raw request, headers and credentials included. The client gets the status
  text; the log gets a cut-down reason.
- **`app`: `/healthz` and `/metrics` carry the security headers**, and boot
  warns when `METRICS_TOKEN` is unset on an address other than loopback.
- **`app`: an `ALLOWED_HOSTS` entry that is not a host, `.domain`, URL or `*`
  fails at boot.** `*.example.com` used to be accepted and match nothing;
  `fiberx.HostGuard` panics on such an entry.
- **`fiberx.SecurityHeaders` panics on an `HSTS` under one second**, which went
  out as `max-age=0` and told browsers to forget HSTS.
- **`httpc`: upstream-chosen text is cut short.** `GuardedTransport` refuses
  response headers over 64 KiB (Go's default is 10 MiB), and `Redact`,
  `DebugRing.Push` and `Image` cut an upstream's error text or Content-Type to
  512 bytes, so a bad `Location` header no longer makes a megabyte error.
- **`httpc.IsInternalAddr` judges local-use NAT64 (`64:ff9b:1::/48`) by its
  embedded IPv4**, so metadata and loopback addresses behind it are refused.
- **`webpush/delivery` no longer logs a push endpoint's rejection body**, which
  the browser that registered the endpoint chooses; only status and host.
- **`tracing`, `metrics`: a failed OTLP export is logged at WARN naming only the
  collector's host.** OpenTelemetry's default handler printed the full endpoint,
  which can carry a secret path, and the collector's response body.
- **`sqlitex.Open` creates the database 0600 through a dangling symlink**, and
  `SnapshotTo` treats a `file:` name as a plain path; both used to end in a 0644
  file.
- **`backup` deletes only the temp names it writes**; an operator's own
  `….db.gz.tmp` beside the backups is no longer removed.
- **`oidcauth`: the owner group matches ignoring ASCII case only.** Unicode
  folds let a group named `adminſ` match `admins`.
- **`oidcauth.Config` omits the client secret** in `%v`, `%+v`, `%#v` and slog
  output.
- **`fiberauth`: signing in again ends the session the browser held**, and one
  person keeps at most 50 sessions per login, the oldest ending first.
- **`fiberauth` no longer puts a renewed session cookie on a response marked
  `Cache-Control: public` or `s-maxage`**, which a shared cache could replay to
  other users.
- **`fiberauth`'s request Locals keys are unexported types**, so another
  package can no longer forge an identity with the same string.

### Changed

- **`fiberx.FieldError.Field` is the path to the field** (`items[1].name`,
  `owner.name`, `[0].name` in an array body), not the bare leaf name. A
  top-level field is unchanged.
- **`fiberx.RateLimiter` panics on a non-positive limit**, which silently meant
  5 a minute, and a 429 carries Fiber's own `Retry-After` instead of a fixed 60.
- **`fiberx`: `CheckIfMatch` and `IfMatchVersion` read `If-Match` alike**; a list
  naming more than one version answers 412 from both.
- **`fiberx.ETagMatches` and `NotModified` compare weakly**, so a tag from
  `ETagForVersion` can now produce a 304.
- **`fiberx.CrossOriginGuard` honours CORS subdomain patterns**
  (`https://*.example.com`); a preflight that passed was then refused.
- **`fiberx.CodeForStatus` names 405, 408, 413 and 431** instead of `error`.
- **`fiberx.HostGuard`'s refusal warning names the header** that carried the
  name, and resumes hourly instead of stopping for good after 64 names.
- **`fiberauth`: a session cookie whose lookup fails answers 503**, not
  anonymous, as a failed token lookup already did. Logout still works.
- **`oidcauth`: ID-token failures name the check that failed** (issuer,
  audience, signature, expiry). A key set that cannot be fetched is
  `ErrDiscoveryFailed`, reason `unreachable`, no longer `ErrTokenInvalid`.
- **`session.Identity` carries `Issuer`.** A subject is unique only per issuer:
  key user records on both.
- **`fiberauth.SessionView` adds `active` and `expiresAt`**, and `owner` is true
  only for an active session.
- **`fiberauth`: the daily sweep also deletes expired API tokens** when
  `Options.Tokens` is set.
- **`fiberauth.New` logs an error for an invalid `CookiePrefix`** (now
  sanitised, where Fiber silently dropped every cookie) and for a callback path
  that differs from the provider's.
- **`apitoken.NameMaxLen` counts characters**, and `SQLite.CreateToken`
  enforces it.
- **`backup`: a zero `Retention` keeps 7 backups, not 1**, so a bad migration
  noticed the next day still has a copy from before it. Set 1 to keep one.
- **`backup.New` panics on a `Prefix` with a path separator**, which wrote
  outside `Dir` where pruning never saw the files.
- **`backup.Backup` stages its copy in `Dir`**, not the system temp directory
  (often RAM), and `WriteDaily` sweeps one a killed process left.
- **`jobs`: `OnError` gets the loop's context and runs inside the panic guard.**
  It used to get the run's already-expired context, and a panic in it ended
  the loop.
- **`httpc.RetryConfig`: `MaxRetries` without `BaseDelay` backs off from 200ms**
  instead of retrying back to back.
- **`webpush/delivery`: a payload over 3993 bytes is an error** before anything
  is sent, instead of `(0, nil)` and a warning per device. A negative
  `Options.TTL` sends `TTL: 0`.
- **`tracing`: a returned server error marks the span Error with its status**;
  the `exception` event is recorded only at 500 and above.
- **`logx`: `LOG_FORMAT` ignores case and space**, and an unknown value warns
  and falls back to `auto`.
- **`capset`: `ByName` and `Of` keep the first of two components with one
  name**, as `First` does.
- **`examples/reference`: the Dockerfile takes `VERSION` and `COMMIT` build
  args**, so the image reports its version instead of `dev`.

### Removed

- **`oidcauth.ErrNotConfigured`**, which nothing returned.

### Fixed

- **`fiberx.HostGuard`: a `Dynamic` read cut short by its deadline keeps the
  last good set** instead of refusing every saved name until the next read.
- **`httpc`: a `Retry-After` too large for a duration ends the retries**; it
  overflowed into an immediate retry.
- **`notify`: a response body of exactly 64 KiB keeps its connection.**
- **`sqlitex.InTx` rolls back when `fn` exits through `runtime.Goexit`**
  (`t.FailNow`, `require`), which used to keep the write lock.
- **`sqlitex.Migrate` returns an error for a negative `user_version`** instead
  of panicking.
- **`jobs.Daily` fires on time after the clock steps forward**; it fired late by
  the size of the step.
- **`disk.Usage` on Linux counts in fragment size**, as `df` does.
- **`cache`: hits on different keys no longer queue on one lock.**
- **`oidcauth`: `DefaultScopes` is no longer shared**, so changing one config's
  scopes cannot change the default.
- **`tracing`, `metrics`: an empty service name or version no longer hides
  `OTEL_SERVICE_NAME`**, and the startup line names the signal-specific
  endpoint when both are set.
- **`tracing` and `metrics` no longer link `logx`'s dependencies.**

## v0.33.0 — 2026-12-20

### Security

- **`tracing` no longer propagates `baggage`, and ignores a relayed "not
  sampled" flag.** A proxy relays the client's own trace headers unless told
  otherwise, so behind `TRUSTED_PROXIES` a client could switch off its spans
  and have its baggage sent on to every upstream called through `httpc`. The
  trace id is still continued.
- **`fiberx.BindAndValidate` validates every struct in a body, and reports at
  most 50 failing fields.** A map of structs, a pointer to a pointer and nested
  slices were not validated at all, and one failure per element of a large
  array turned a 1 MiB body into a response of tens of megabytes.

### Fixed

- **`webpush/delivery` no longer writes past the end of the caller's payload.**
  The push library appends padding, so a payload with spare capacity (as
  `json.Marshal` returns) was written into from every delivery at once.
- **`httpc.NewCachingTokenSource`: callers waiting on a login stop at their
  own deadline, and share its failure.** The lock was held across the login,
  and each waiter then ran its own login against an endpoint that was down.
- **`fiberx.HostGuard`: a name already allowed no longer waits on another
  name's lookup.** One lock was held across `Dynamic`, so junk `Host` headers
  stalled real requests, and a hung lookup stalled them for good. A lookup now
  gets two seconds.
- **`jobs`, `lifecycle` and `webpush/delivery` no longer link `logx`'s
  dependencies** (tint, `x/term`, OpenTelemetry). A test now pins which
  packages link no third-party code.

## v0.32.0 — 2026-12-20

### Fixed

- **`sqlitex.QueryOne` stops after the first row.** It stepped through the
  whole result set and ignored the rest, so a query without `LIMIT 1` cost a
  full scan.
- **`cache` serves a cached nil of an interface type.** A fetch that returned
  `(nil, nil)` for `T` = `any` or another interface answered every later read,
  and every caller waiting on that fetch, with `ErrTypeMismatch`, and the key
  never refreshed.
- **`sqlitex.Open` pools 16 connections, up from 4.** A transaction waiting
  for the write lock holds a connection, so a few queued writers locked out
  every read until the lock came free.

### Docs

- **Restoring a backup means deleting the database's `-wal` and `-shm` files
  first.** `backup` and `sqlitex.SnapshotTo` said to drop the file in place;
  after an unclean stop the old `-wal` is replayed onto the restored file and
  corrupts it.

## v0.31.0 — 2026-12-20

### Security

- **`fiberauth`: a token's lifetime counts from its maker's sign-in, not from
  when it was made.** A token copies the groups of that sign-in, so one minted
  on day 29 of a session kept day-0 rights until day 59. It now ends at most
  `TokenMaxAge` after the sign-in, and a session older than that, or one whose
  sign-in time is unknown, gets `403 sign_in_again` instead of a token.

### Fixed

- **`oidcauth`: logins no longer queue behind a failing discovery.** Discovery
  held a lock across the network call and never remembered a failure, so with
  the provider down every login and logout waited out the client timeout in
  turn. Callers now share the one request in flight, each up to its own
  deadline, and a failure is remembered for five seconds.

## v0.30.0 — 2026-12-20

### Security

- **`httpc`: a zoned IPv6 literal no longer gets past the SSRF guard.**
  `http://[::%25x]:8080/` passed `IsPrivateAddr` and `IsInternalAddr` and
  reached loopback, directly or as a redirect target, because range checks
  never match an address with a zone. Both policies and `GuardedTransport`
  now judge the address without its zone, and `SafeAbsoluteURL` refuses a
  host with one.
- **`fiberx.HostGuard` judges every name in `X-Forwarded-Host`.** A proxy that
  appends (Apache's default) sends the client's value first, and only that one
  was checked, so `X-Forwarded-Host: localhost` still admitted any name.
  v0.29.0 also said nginx's default was covered: it is not, since nginx sends
  its upstream address as `Host`. Have the proxy set `Host` or
  `X-Forwarded-Host` to the client's name (`proxy_set_header Host $host`).
- **`fiberx.BindAndValidate` decodes JSON only, and answers 415 for any other
  `Content-Type`.** Form, multipart and XML bodies were decoded too, matching
  Go field names, so they could set a field tagged `json:"-"`.
- **`fiberx.CrossOriginGuard` judges a WebSocket handshake like a write.** It is
  a GET, so it passed, and CORS does not cover the socket it opens.
- **`config.Load` errors name a field or file, never its content.** A value
  that did not parse was quoted, credentials included, and a malformed `.env`
  line quoted the rest of the file.

## v0.29.0 — 2026-12-20

### Security

- **`app`: without `METRICS_TOKEN`, `/metrics` answers only host names the
  service can own.** The scrape is mounted above the host guard, so a
  DNS-rebinding page could read it as a direct peer. A tokenless scrape by a
  public name now needs that name in `ALLOWED_HOSTS`; with a token any name
  still works.
- **`fiberx.HostGuard` judges the `Host` header as well as `X-Forwarded-Host`.**
  Behind `TRUSTED_PROXIES` only the forwarded name was checked, and a proxy that
  does not overwrite that header (nginx by default) relays the client's own, so
  `X-Forwarded-Host: localhost` admitted any name. A proxy that sends the
  upstream a public name as `Host` now needs that name in `ALLOWED_HOSTS` too.

### Docs

- `docs/using-neokit.md` gains rows for the host allow-list and the `/metrics`
  guard, so a service stops writing its own.

## v0.28.0 — 2026-12-18

### Changed

- Dependencies updated: Fiber 3.8, fasthttp 1.83, `golang.org/x/sys` 0.51 and
  `golang.org/x/term` 0.49. Fiber's `static` middleware serves files again: on
  fasthttp 1.82 it answered 404 for every file.

### Docs

- `docs/using-neokit.md` drops the `static` warning. The one on `c.FormFile` and
  a per-route body limit still holds on fasthttp 1.83.

## v0.27.0 — 2026-12-09

### Added

- **`oidcauth.VerifyPKCE(verifier, challenge)`** for a service that issues its
  own codes, such as a native app's sign-in: it checks the verifier's RFC 7636
  syntax and its S256 hash against the challenge in constant time, and fails
  closed on anything malformed.

### Security

- **`fiberx.PathParam` returns `""` for a malformed percent-escape** instead of
  the raw segment. A handler that passes ids on without checking them against a
  list forwarded `light.%zz` as an id. Treat `""` as no id, as you already do
  for a missing one.

### Docs

- `docs/using-neokit.md` warns that Fiber's `static` middleware serves no files
  on fasthttp v1.82.0, which neokit requires, and that a per-route body limit
  set in `HeaderReceived` no longer reaches `c.FormFile`. Both say what to use
  instead.

## v0.26.0 — 2026-12-09

### Docs

- **`docs/using-neokit.md`, for the service side.** A table from code a service
  would hand-roll to the neokit call that replaces it, plus the rules and Fiber
  traps a service keeps. It ships in the module; point a coding agent at it
  with one line in your service's `CLAUDE.md` or `AGENTS.md`:
  `` Before writing infrastructure code, read `$(go list -m -f '{{.Dir}}' github.com/neodata-io/neokit)/docs/using-neokit.md`. ``
- Runnable examples for `safe.All`, `sqlitex` and the `fiberx` error envelope.

## v0.25.0 — 2026-12-09

### Security

- **`app`: without `METRICS_TOKEN`, `/metrics` refuses a request carrying a
  forwarding header** (`X-Forwarded-For`, `-Host`, `-Proto`, `Forwarded`,
  `X-Real-Ip`) with 403. Without `TRUSTED_PROXIES` every peer looked direct, so a
  reverse proxy handed the scrape to the internet. A proxy that adds none of
  these headers is still not detected; set `METRICS_TOKEN` there.
- **`fiberauth.DefaultTokenMaxAge` is 30 days, down from a year,** matching the
  session cap. A token keeps its maker's groups until it expires, so someone
  removed at the provider kept owner rights through one for up to a year. Tokens
  already issued keep their expiry; set `Options.TokenMaxAge` to choose longer.
- **`oidcauth.New` returns `(*Provider, error)`, and a half-filled login is an
  error.** Some of Issuer, ClientID, ClientSecret and BaseURL without the rest
  used to read as "no login" and start the service open; the error now names the
  blank fields. None of the four is still no login: `(nil, nil)`. Replace
  `p, ok := oidcauth.New(cfg)` with `p, err := …` and treat a nil `p` as off.
- **`app` answers only host names it can own (`fiberx.HostGuard`), which stops
  DNS rebinding.** A page that pointed its own domain at a service could read
  every answer as same-origin; the cross-origin guard cannot see that. IP
  addresses, `localhost`, single labels and private suffixes (`.lan`, `.local`,
  `.home.arpa`, `.internal`, `.ts.net`, the RFC 6761 test names) pass; any other
  name answers `403 host_not_allowed`. **A service reached by a public domain
  must set `ALLOWED_HOSTS`** (`app.example.com`, `.example.com` for a domain,
  `*` for off), or `Security.Hosts.Dynamic` for names kept in a database.

### Changed

- **`fiberauth`: the cookie and token prefix default to the app's name**
  (lowercased, e.g. `myapp_session`, `myapp_…`) instead of `auth`. Cookies are
  shared across ports, so two services on one host signed each other out. A
  service that left `CookiePrefix` unset signs everyone out once and stops
  recognising `auth_` tokens; set `CookiePrefix: "auth"` to keep both.

## v0.24.0 — 2026-12-09

### Security

- **`httpc`: the LAN policy (`IsInternalAddr`) refuses `192.0.0.192`,** Oracle
  Cloud's legacy metadata address. The strict policy already did.

### Fixed

- `fiberx.BindAndValidate` accepts a JSON array body and validates each
  element; a map body is bound without validation. Both used to answer 400
  with the validator's own message, which named a Go type.
- `app.New` returns an error for a malformed `CORS_ORIGINS` entry (no scheme, a
  path) instead of panicking.
- `notify`: an ntfy title or tag cut to 256 bytes no longer splits a character
  into invalid UTF-8.
- `webpush/delivery`: a rejected push drains its response, so on Go 1.26 the
  next push reuses the connection instead of a new TLS handshake.

### Changed

- Dependencies updated: OpenTelemetry 1.48 (contrib 0.73), fasthttp 1.82,
  go-oidc 3.22, golang-jwt 5.4, modernc sqlite 1.64.

## v0.23.0 — 2026-12-04

### Changed

- **`cache`: a value is served stale for one more TTL, no longer.** `GetOrFetch`
  and `Fetch` answered with an expired value however old it was, so a key nobody
  had read for hours gave its first reader the value from hours ago. A value
  expired for one more TTL or longer is now fetched again before it is served,
  and the readers waiting share that fetch. If it fails, the last good value is
  served as before (`Status.Failed`) and retried in the background. A key read
  less often than every two TTLs now waits on its source at each read.

## v0.22.0 — 2026-11-26

### Changed

- **`httpc.APIError.Error()` no longer includes the server's reply.** It reads
  `"svc API 500"`; the reply is still on `Body` for code that needs the reason.
  A reply can carry a credential, and the message is what reaches a log.

### Added

- `cache.GetOrFetchWithBackoff` is `GetOrFetch` for a source that may be down
  from its first read: a failed cold fetch is remembered for five seconds, then
  retried once behind that answer, so the source costs one wait instead of one
  per read. `Invalidate` forgets the failure.
- `sqlitex.InTx` runs a function in a transaction: commit on success, roll back
  on an error or a panic.
- `safe.AllLimit` is `safe.All` with at most a given number of calls in flight.
- `fiberx.NotModified` answers 304 before an expensive body is produced.

## v0.21.0 — 2026-11-26

### Security

- **`app`: with no `CORS_ORIGINS`, no other origin may read the API.** Fiber
  read an empty list as "every origin", so an app built without origins
  answered `Access-Control-Allow-Origin: *`.
- **`fiberx`, `app`, `tracing`: a raw request path no longer reaches a log or a
  span.** The "request failed" and "panic recovered" lines name the route
  template, and server spans drop `url.path`; `http.route` remains.
- **`app`: without `METRICS_TOKEN`, `/metrics` refuses a request forwarded by a
  proxy in `TRUSTED_PROXIES`** with 403. A direct scrape is still served; set
  the token to scrape through the proxy.
- `tracing`, `metrics`: the startup line names the OTLP endpoint's host only.

### Changed

- **`config`: `CORS_ORIGINS` has no default.** It was `http://localhost:3000`;
  a local frontend sets it explicitly.
- `app`: a client's `X-Request-Id` is kept only if it is at most 64 letters,
  digits, `-`, `_` or `.`; anything else is replaced with a generated id.
- `fiberx.RateLimiter`: an IPv6 client is counted by its /64.
- **`oidcauth`: a blank `OwnerGroup` now makes nobody an owner.** It used to
  make every signed-in user one. Set the group whose members should be owners;
  `fiberauth.New` warns at boot when a login has none.
- **`oidcauth`: an email the provider marks `email_verified: false` is
  dropped** — `Identity.Email` is empty for it.
- **`httpc.RedactURL` and `httpc.Redact` keep only `scheme://host[:port]`.**
  The path is dropped too, because bot tokens and webhook secrets ride in it;
  `BaseClient` errors and `DebugRing` entries no longer show the path.
- **`httpc` traced clients record `url.full` as `scheme://host` only.** Do not
  set `HTTPOptions.Tracing` on a client that fetches caller-supplied URLs: the
  host is a span name and a metric label.
- **The SSRF guard refuses more ranges.** Both policies refuse IPv4-compatible
  (`::/96`) and SIIT (`::ffff:0:0:0/96`) addresses; `IsPrivateAddr` also
  refuses `fec0::/10`, Teredo `2001::/32`, `198.18.0.0/15` and `192.0.0.0/24`.
- `safe.Pool`: the doc now says that `Limit` bounds running tasks only; the
  queue of waiting tasks is unbounded.

### Added

- `webpush.Keys` implements `String`, `GoString` and `slog.LogValuer`, printing
  the private key as `[REDACTED]`. JSON encoding is unchanged.

### Fixed

- `oidcauth`: an issuer published with a trailing slash (Authentik, Auth0) can
  sign in. Discovery accepts the configured issuer with or without it.
- `fiberauth`: a renewed session re-sends its cookie with the new expiry, so an
  active user is no longer signed out at the original TTL when `TTL` is shorter
  than `MaxLifetime`.
- `fiberauth`: the stored User-Agent no longer aliases Fiber's request buffer,
  which let a store that keeps the session see a later request's value.
- `session.Policy.Live`: a session with no `ExpiresAt` is not live.
- **`backup`: a backup file dated in the future no longer gets each day's
  backup deleted as it is written.** Pruning ranks only backups dated up to
  today.
- **`backup`: two services writing to one directory no longer delete or
  publish each other's unfinished snapshot.** Snapshots go to a random temp
  name, and a leftover temp is removed only once it is over an hour old.
- `cache`: a background refresh is drained by `app.Run` at shutdown instead of
  running on against closed resources, and its panic log no longer includes
  the cache key.
- `capset`: `All` and `ByName` return copies, so a caller that writes to the
  result no longer changes it for every other caller. The package no longer
  uses reflection.
- `tracing`, `fiberx`: a span records the status the client got for a returned
  error (a mapped 404, a 500) instead of 200.
- `fiberx.MetricsAndLogger`: a panicking request gets its `http` summary line
  and duration sample, with status 500.

## v0.20.0 — 2026-11-25

### Fixed

- `httpc.Image`: the error for a response that is not an image is now
  `errs.ErrNotFound`, so a caller proxying art can answer 404. In v0.19.0 it
  was an error nothing could recognise, which a host rendered as a 500.

## v0.19.0 — 2026-11-25

Fixes from a full security and correctness review. Read **Changed** before
upgrading: several defaults are stricter.

### Changed

- **`fiberauth`: API tokens expire after a year by default.**
  `Options.TokenMaxAge` unset now means `DefaultTokenMaxAge`; a negative value
  restores "no expiry". Tokens already issued keep the expiry they have.
- **`fiberx.RateLimiter` keys on `c.IP()`** and no longer reads
  `X-Forwarded-For` itself. Behind a reverse proxy, set `TRUSTED_PROXIES` or
  every caller shares one budget. `RateLimiterByPeer` is now the same limiter
  and is deprecated.
- **`sqlitex.Open`: transactions take the write lock when they begin**
  (`_txlock=immediate`). Pass `sql.TxOptions{ReadOnly: true}` for a transaction
  that only reads, or it queues behind writers.
- **New database, backup and snapshot files are `0600`, new directories `0700`.**
  Existing files and directories keep their mode. A sidecar running as another
  user can no longer read a newly created database.
- **`tracing`: a client's `traceparent` is honoured only from a trusted proxy**
  (`TRUSTED_PROXIES`). Other requests start a fresh trace.
- **`httpc`: redirects to another host keep only negotiation and trace
  headers,** and a redirect that would replay a request body to another host is
  refused. `notify` senders follow no redirects at all.
- **`httpc`: the address guard refuses more ranges** — carrier-grade NAT
  (`100.64.0.0/10`), `0.0.0.0/8`, `240.0.0.0/4`, cloud metadata addresses outside
  link-local, and NAT64/6to4 addresses that embed a refused IPv4 address.
- **`httpc`: a guard refusal, a certificate failure and an unsupported scheme
  are no longer retried** and classify as `FaultUnknown`, not
  `FaultUnavailable`.
- **`httpc.Image` refuses a response that is not `image/*`.**
- **`httpc.RetryConfig`: `MaxDelay <= 0` means the 2 s default** rather than
  "sleep for whatever `Retry-After` says".
- **`webpush/delivery`: a push endpoint must be an `https` URL on a public
  address;** redirects are not followed.
- **`webpush.NormalizeSubject` rejects a display name or URL userinfo.**
- **`jobs`: `Job.Start` and `Daily.Start` panic at the call site** on an
  unusable job, instead of retrying a recovered panic every five seconds.
- **`lifecycle`: a shutdown step that ignores its context is abandoned** when
  its budget runs out and reported as an error; later steps still run.
- **`backup`: only `<prefix><YYYY-MM-DD>.db` files are listed and pruned.**
- **`session.SQLite`: a row whose `created_at` or `expires_at` will not parse
  no longer signs anyone in.**

### Added

- `fiberauth.Options.Required`: with no login configured, the guards answer
  `503 login_not_configured` instead of passing every request through.
- `session.Session.Issuer`: sessions record the identity provider they were
  made under, and a gate refuses one made under another. The SQLite store adds
  the column itself; rows from before it run out on their own lifetime.
- `fiberauth.DefaultTokenMaxAge`.

### Fixed

- `backup`: a failed or interrupted snapshot is no longer accepted as today's
  backup, and pruning can no longer delete files it did not write.
- `sqlitex`: a transaction that reads and then writes no longer fails at once
  with "database is locked"; two processes starting together cannot apply a
  migration step twice; a path containing `#`, `?` or `%` opens that file.
- `tracing`: spans are named by route template (every span was `GET /`), and
  no longer keep strings from Fiber's pooled request buffer. With tracing off
  the middleware allocates nothing.
- `health`: readiness probes that overlap share one check instead of reporting
  a healthy service as not ready.
- `cache`: callers waiting on a cold key share its failure instead of each
  calling the upstream again; `Invalidate` of an unknown key evicts nothing.
- `apitoken`: expired tokens no longer count toward the per-person limit.
- `httpc`: `BaseClient` errors no longer carry a URL's query string; a `204`
  with a target to decode into is success. `notify` and `webpush/delivery`
  errors and logs name the target by host only.
- `jobs`: no run starts after cancellation; `Daily` cannot run twice when the
  clock steps back.
- `fiberx`: `WriteError` fills a missing status and code on an `APIError`;
  `IfMatchVersion` no longer reads `007` or `+7` as version 7.
- `disk.Usage` of a directory measures that directory's filesystem.
