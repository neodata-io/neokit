# Using neokit in a service

For a coding agent, or a person, writing a service that imports neokit. It
answers one question before you write infrastructure code: does neokit already
do this? It usually does, and the hand-rolled version usually loses something
quietly: retries, panic recovery, the error envelope, a drain at shutdown.

## Read the version you are pinned to

This page ships inside the module, so the copy in your module cache matches
your `go.mod`:

```sh
NEOKIT=$(go list -m -f '{{.Dir}}' github.com/neodata-io/neokit)
cat "$NEOKIT/docs/using-neokit.md"        # this page
cat "$NEOKIT/docs/architecture.md"        # where your own code goes
ls  "$NEOKIT/examples/reference"          # a whole service in that layout
go doc github.com/neodata-io/neokit/safe  # any package; add a name for one symbol
grep -rn 'func Example' "$NEOKIT"/*/example_test.go   # compiled, tested usage
```

Prefer `go doc` and the examples over memory: neokit is pre-1.0 and names
change between `v0.x.0` tags.

## Before you write it

| You are about to write | Use instead |
| --- | --- |
| a `main` that builds a logger, a Fiber app, signal handling and shutdown | `neokit.New(app.Options{Name, Base: cfg.Base})` then `a.Run()`; `app.New` to import less |
| version variables and `-ldflags` plumbing | `buildinfo.Get(version, commit, date)`: blanks come from the VCS stamp |
| `go func() { … }()` for background work | `safe.Go(ctx, "name", fn)`: panic-logged, drained by `app.Run` |
| a goroutine per item, a WaitGroup, a timeout, partial results | `safe.All(ctx, items, timeout, "name", fn)` (`safe.AllLimit` to cap) |
| a goroutine that must survive panics and restart | a `safe.Group` of your own |
| fire-and-forget work started by a request | a `safe.Pool` with `Limit` |
| `defer func() { recover() … }()` | `defer safe.Recover("name")`, or `safe.Do` |
| `time.NewTicker` loop | `jobs.Job{Name, Every, Timeout, Do}.Start(ctx)`; once a day: `jobs.Daily` |
| `&http.Client{}`, `http.DefaultClient` | `httpc.NewHTTPClient(httpc.HTTPOptions{})`: retries, timeout, optional spans |
| a JSON API client: build request, check status, decode | `httpc.NewBaseClient(base, "service", httpc.BearerAuth(tok))` then `DoJSON` |
| `if resp.StatusCode != 200` on a request you built | `httpc.CheckStatus("service", resp)`: a `*httpc.APIError`, body kept for code only |
| a cached upstream login token, re-login on 401 | `httpc.NewCachingTokenSource(login)` with `httpc.DoWithTokenRetry` (`BaseClient` does both) |
| `InsecureSkipVerify` for a LAN device's self-signed certificate | `httpc.InsecureTLSTransport()` |
| fetching a URL a user or a stored setting supplied | `httpc.SafeAbsoluteURL(raw)` for its shape, then `httpc.GuardedTransport(nil)` as the transport (SSRF) |
| deciding whether to retry or alert on an upstream error | `httpc.Classify(err)`, then `Retryable`, `AdminActionable`, `LogLevel` |
| `io.ReadAll(resp.Body)` | `httpc.ReadAllLimited(r, max)` |
| `crypto/rand` + hex/base64 for an id or secret | `ids.UUIDGenerator{}.New()`, `ids.CryptoTokenGenerator{}.NewToken()` |
| storing a secret token | keep only `session.HashToken(tok)`; for API tokens use `apitoken` |
| `time.Now()` in domain code or a test | take a `Now() time.Time` dependency: `clock.RealClock{}` and `clock.NewFake(t)` |
| `c.Status(…).JSON(fiber.Map{"error": …})` | `return` an error: `errs.ErrNotFound`, `errs.ErrInvalidInput`, `errs.ErrConflict`, a `*fiberx.APIError`, or `a.Errors.Fail(c, status, public, cause)` |
| your own `ErrNotFound` | `var ErrNotFound = errs.ErrNotFound`: a copy never matches `errors.Is` and renders as 500 |
| parse + validate a body by hand | `fiberx.BindAndValidate(c, v, &req)` with one `fiberx.NewValidator()`; JSON only, any other `Content-Type` answers 415; structs inside slices and maps are validated too, at most 50 fields reported, each named by its JSON path (`items[1].name`) |
| `c.Params("id")` for an opaque id | `fiberx.PathParam(c, "id")`: percent-escapes decoded, `""` for a malformed one (still not a copy); the result may hold `/`, `..` or NUL, so check it before it names a path |
| 201 with a `Location` | `fiberx.Created(c, fiberx.MemberURL(c, id), body)` |
| ETags, `If-None-Match`, `If-Match` | `fiberx.NotModified`, `fiberx.SendWithETag`, `fiberx.CheckIfMatch`, `fiberx.SetVersionETag` |
| a rate limiter | `fiberx.RateLimiter(perMinute)` on the routes that cost something; `perMinute` must be positive (it panics otherwise), so leave it out for "no limit" |
| `sql.Open("sqlite", …)` + pragmas | `sqlitex.Open(path, migrate)`, or `a.Database` from the root package |
| `rows.Next()` loops | `sqlitex.Query`, `sqlitex.QueryOne`, `sqlitex.Each` |
| `BeginTx` / `Commit` / `Rollback` | `sqlitex.InTx(ctx, db, nil, fn)`; reads pass `&sql.TxOptions{ReadOnly: true}` |
| an UPDATE or DELETE that may match nothing | `sqlitex.CheckAffected(res)` → `errs.ErrNotFound` → 404 |
| `IN (?, ?, ?)` by hand | `sqlitex.Placeholders(len(xs))` and `sqlitex.Args(xs)` |
| a schema version table | `sqlitex.Migrate` with an append-only `[]sqlitex.Migration` |
| a backup endpoint or nightly copy | `backup.New(snapshotter, backup.Options{…})`, or `a.Backups`; one copy: `sqlitex.SnapshotTo(ctx, db, dst)` |
| a map + mutex + expiry cache | `cache.New()` and `cache.GetOrFetch(c, key, ttl, fn)`: single-flight, stale-while-revalidate; `cache.GetOrFetchWithBackoff` when the source may be down from the start |
| channels per SSE / WebSocket client | `pubsub.New[T](0)`, `Subscribe(topic)`; the stream selects on `a.StreamContext(c)` |
| `os.Getenv` for settings | a struct embedding `config.Base`, read with `config.Load[T]()` |
| `signal.Notify` + close in order | `a.Shutdown.Push("name", fn)`; `a.Run` unwinds it after the HTTP drain. Without `app`: `lifecycle.Signals(ctx)` |
| `slog.Error("…", "err", err)` | `slog.Error("…", logx.Err(err))` |
| background work started by a request, logging without its request id | `logx.WithRequestID(a.Context(), logx.RequestID(c.Context()))` |
| CSP or HSTS headers in your own middleware | `app.Options{Security: func(s *app.Security) {…}}` |
| a Host allow-list, or your own check against DNS rebinding | nothing: `app` mounts `fiberx.HostGuard`. A public domain goes in `ALLOWED_HOSTS` (an entry that is not a host, `.domain`, URL or `*` fails at boot), names kept in a database in `Hosts.Dynamic` through the same `Security` hook |
| a guard or a generated token in front of `/metrics` | `METRICS_TOKEN`; without it only a direct scrape by an allowed host name is answered, and boot warns unless `BIND_ADDR` is loopback |
| a `/readyz` handler | a `health.Registry` with `Register`, mounted via `ReadyHandler` |
| a webhook, ntfy or Apprise call | `notify.NewWebhook`, `notify.NewNtfy`, `notify.NewApprise`; `notify.Multi` to fan out |
| login, sessions, cookies | `oidcauth.New(oidcauth.Config{…})`, `session.NewSQLite(db)`, `a.Login(fiberauth.Options{…})`; `gate.RequireOwner()`, `gate.RequireAuth()` |
| reading a cookie to find out who is calling | `fiberauth.IdentityFrom(c)` |
| checking a PKCE verifier against a stored challenge (you issue codes, e.g. to your own app) | `oidcauth.VerifyPKCE(verifier, challenge)`: RFC 7636 syntax, S256, constant time. The client side is `oidcauth.NewHandshake` and `oauth2.S256ChallengeFromVerifier` |
| redirecting to a `?next=` or return-to path | `fiberauth.SafeReturnPath(raw)`: open-redirect guard |
| an API token table and a bearer check | `apitoken.NewSQLite(db, …)` in `fiberauth.Options.Tokens`; your own routes: `fiberauth.APITokenMiddleware` |
| sending Web Push | `webpush.GenerateKeys()` once, then `delivery.New(store, keys, delivery.Options{})` |
| type-asserting each plugin for an optional interface | `capset.New(items, name)` then `capset.All[Iface](set)`: memoised |
| free disk space via `syscall.Statfs` | `disk.Usage(path)` |

If nothing here fits, check `go doc` for the package in the same area before
writing it yourself. If you still write it, say why in one comment.

## Rules your service keeps

neokit sets these defaults. Your code can still break them.

- **Fail closed.** Unknown, unparseable or unreachable means "no".
- **Nothing secret leaves.** Clients get a public sentence and a stable code;
  the cause goes to the log through `a.Errors.Fail` or a returned error. Never
  log a token, a secret, or a URL with credentials: `httpc.RedactURL` names
  the host, and `httpc.Redact(err)` does the same to a transport error. An
  upstream response body never reaches a client.
- **Client address is `c.IP()`.** Never read `X-Forwarded-For` yourself; the
  deployment names its proxy in `TRUSTED_PROXIES`.
- **Labels are bounded.** Metric labels and span names use the route template,
  never the raw path or a user-supplied value.
- **Routes that mint credentials, change the login, or hand over a stored
  secret** take `fiberauth.RefuseAPIToken` ahead of their guard.
- **Key user records on `Identity.Issuer` and `Identity.Subject` together.**
  A `sub` is unique only per provider, and `Email` can change.
- **Register routes on `a.API`**, which is already mounted at the version
  prefix. `*fiber.App` is also a `fiber.Router`, so passing it by mistake
  compiles and mounts at the root.
- **Files:** directories `0700`, database and backup files `0600`; write to a
  temp name and rename.

## Fiber traps

- `c.Path()`, `c.Get()`, `c.Params()` return strings backed by a pooled buffer.
  `strings.Clone` one before it outlives the handler: a goroutine, a cache, a
  stored struct.
- In middleware, `c.Route()` is the matched route only after `c.Next()`.
- Middleware applies to routes registered after it.
- A returned error is rendered after middleware unwinds; read its status with
  `a.Errors.StatusForError(err)`, not `c.Response().StatusCode()`.
- `c.FormFile` parses with the app-wide body limit, so a per-route limit raised
  in `HeaderReceived` does not hold since fasthttp v1.82.0. Read that form with
  `c.RequestCtx().MultipartFormWithLimit(limit)`.
- A long-lived response (SSE, WebSocket, NDJSON) selects on
  `a.StreamContext(c)`, not the request context or `a.Context()`, and calls
  `cancel` inside the stream body.

## Tests

- **A store test opens a file under `t.TempDir()`**, never `":memory:"`.
  `sqlitex.Open` pins `:memory:` to one connection, so the test runs without
  the WAL and the connection pool production has, and cannot see what they do.
- Test HTTP through the real chain with `a.HTTP.Test(req)`, nothing listening.
- Timers, tickers, timeouts and `jobs` run inside `synctest.Test` from
  `testing/synctest`: fake time, no sleeps, no flakes. Domain code that takes a
  `Now()` gets `clock.NewFake` instead.
- Use `t.Context()`; run anything concurrent under `-race`.
