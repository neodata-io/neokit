// Package app is neokit's application builder: the boot sequence every service
// would otherwise retype, performed once in a documented order.
//
// neokit builds on Fiber v3. [App.HTTP] is a *fiber.App and handlers are
// ordinary Fiber handlers — a deliberate choice, not an implementation detail
// waiting to be abstracted away.
//
// It is deliberately *not* a container. What it constructs is an exported field
// on [App], and a handler still receives what it needs through its own
// constructor. There is no lookup, no reflection, and no bespoke handler
// signature — you write ordinary Fiber handlers against ordinary types.
//
// It also decides what a service should not have to remember: the response
// headers a browser needs, the refusal of writes sent from another site, and
// bounds on what a client may send. All are on by default and adjustable — see
// [Security] and [Options.Fiber].
//
// What it fixes is narrow: where its own six teardown steps sit. Streams, the
// HTTP drain, the background-context cancel and the background-work join run
// before yours, the OpenTelemetry flush after them, because those positions are
// what make a SIGTERM exit clean — each is pinned by a test.
// Your own steps, and their order among themselves, are yours: push them onto
// [App.Shutdown] and they unwind in reverse. So are routes, Fiber config, error
// mapping and the logger.
//
//	a, err := app.New(app.Options{Name: "okstables", Version: version, Base: cfg.Base})
//	if err != nil { return err }
//	defer a.Close()
//
//	db, err := sqlitex.Open(cfg.DatabasePath, migrate)
//	a.Shutdown.Push("database", func(context.Context) error { return db.Close() })
//	a.Shutdown.Push("plugins", manager.Close)
//
//	return a.Run()
//
// A component with background work (a scheduler, a session sweep) is started
// with [safe.Go] against [App.Context] — see that package for how it's joined
// at shutdown by the same "background-work" step every App already pushes.
package app

import (
	"context"
	"crypto/subtle"
	"errors"
	"fmt"
	"log/slog"
	"net"
	"net/http"
	"runtime/debug"
	"slices"
	"strings"
	"time"

	"github.com/gofiber/fiber/v3"
	"github.com/gofiber/fiber/v3/middleware/adaptor"
	"github.com/gofiber/fiber/v3/middleware/compress"
	"github.com/gofiber/fiber/v3/middleware/cors"
	recovermw "github.com/gofiber/fiber/v3/middleware/recover"
	"github.com/gofiber/fiber/v3/middleware/requestid"

	"github.com/neodata-io/neokit/buildinfo"
	"github.com/neodata-io/neokit/config"
	"github.com/neodata-io/neokit/fiberx"
	"github.com/neodata-io/neokit/health"
	"github.com/neodata-io/neokit/lifecycle"
	"github.com/neodata-io/neokit/logx"
	"github.com/neodata-io/neokit/metrics"
	"github.com/neodata-io/neokit/tracing"
)

// Default request bounds. WriteTimeout is deliberately absent: a Server-Sent
// Events stream lives for as long as its subject does, and a write deadline
// would sever it.
const (
	defaultBodyLimit   = 1 << 20 // 1 MiB
	defaultReadTimeout = 15 * time.Second
	defaultIdleTimeout = 120 * time.Second

	// Fiber reads the request line and headers into a 4 KB buffer by default and
	// answers 431 past it. A browser sends every cookie set on the parent domain,
	// and behind a shared reverse proxy a single-sign-on cookie alone can exceed
	// that — at which point every API call fails at once, for some users only.
	// 16 KB is Node's limit, so a JavaScript frontend proxying to this server
	// rejects first rather than the two disagreeing.
	defaultReadBufferSize = 16 << 10
)

// LivePath is the liveness probe, on the application listener.
//
// Exported because its reachability is the deployment's problem rather than a
// second listener's: a container health check and a reverse-proxy deny rule both
// have to name it, and the same literal typed into a compose file, an ingress
// and a test is how one of the three ends up stale.
//
// It answers with a verdict and no more — an orchestrator reads only the
// status code, so naming a dependency and its error here would give away a map
// of the infrastructure to buy nothing.
const LivePath = "/healthz"

// MetricsPath is where the Prometheus endpoint is served. Always mounted, at the
// conventional path, so a scrape config that assumes it works without being told
// — see [config.Base.MetricsToken] for the part you may want to set.
const MetricsPath = "/metrics"

// Defaults for the two mount points a service hangs its own routes off. They
// live here rather than in each feature package so the login gate and a
// service's own route groups read one value instead of two that agree by
// convention until one of them moves.
const (
	// DefaultAPIBase is where the versioned API hangs. [App.API] is a group
	// mounted at it.
	DefaultAPIBase = "/api/v1"

	// DefaultAuthBase is where the browser-facing OIDC handshake lives, and it is
	// deliberately **unversioned**: login, callback and logout are redirect
	// targets a browser is sent to, not endpoints an API consumer calls, so they
	// are not part of the contract a version freezes. The callback URI is also
	// registered *at the identity provider*, which makes moving it the one change
	// that cannot be made unilaterally.
	DefaultAuthBase = "/api/auth"
)

// orDefault treats whitespace as unset. An override that arrives from the
// environment is empty far more often than it is deliberately " ", and mounting
// every route under a blank segment is not a failure anyone would debug quickly.
func orDefault(v, def string) string {
	if v = strings.TrimSpace(v); v == "" {
		return def
	}
	return v
}

// Options configures [New]. Only Name is required.
type Options struct {
	// Name identifies the service in logs, traces and metrics. Required — an
	// anonymous process is anonymous in three systems at once.
	Name string

	// Version is stamped alongside Name in every log line, every span and the
	// metrics resource.
	//
	// Leave it empty and it fills itself in. `go build` embeds VCS metadata in any
	// binary built from a work tree, so an unset version becomes
	// "dev (a1b2c3d, dirty)" — more than most services manage with a Makefile.
	// (`go run` stamps nothing, so it reports a bare "dev"; that is the toolchain's
	// behaviour, not a fallback of ours.) Pass your own once you have release
	// builds to stamp:
	//
	//	Version: buildinfo.Get(version, commit, date).String(),
	//
	// where the three are your own package's ldflags variables. See [buildinfo]
	// for why they have to live in your package rather than in neokit's.
	Version string

	// Base is the parsed generic configuration. See [config.Base].
	Base config.Base

	// Fiber adjusts the HTTP config after neokit fills in its defaults. A
	// function, not a *fiber.Config to merge: a zero field is indistinguishable
	// from one set to false, so any merge silently drops most of its input.
	//
	//	Fiber: func(c *fiber.Config) { c.BodyLimit = 8 << 20 },
	Fiber func(*fiber.Config)

	// Security adjusts the browser-facing defences after neokit fills in its
	// defaults — a function for the same reason Fiber is one. See [Security] for
	// what is on by default and why.
	//
	//	Security: func(s *app.Security) { s.Headers.HSTS = 365 * 24 * time.Hour },
	Security func(*Security)

	// Log replaces the logger. Nil configures one from Base via logx.
	Log *slog.Logger

	// APIBase mounts the versioned API, and is the prefix [App.API] groups at.
	// Empty means [DefaultAPIBase].
	APIBase string

	// AuthBase mounts the browser-facing OIDC handshake. Empty means
	// [DefaultAuthBase]. Versioning it would buy nothing and cost something real —
	// see that constant.
	AuthBase string
}

// Security is the browser-facing half of the standard chain: what every
// response tells a browser, which browsers may write, and which host names are
// answered.
//
// All are on without being asked for. A default that has to be remembered is
// one that is missing from the service written in a hurry, and neither costs
// anything a caller would notice — see the benchmarks in fiberx.
type Security struct {
	// Headers are sent on every response. Starts as
	// [fiberx.DefaultSecurityHeaders].
	Headers fiberx.SecurityHeaders

	// TrustedOrigins may send state-changing requests from a browser, besides the
	// API's own origin. Starts as Base.CorsOrigins: an origin allowed to read the
	// API across origins is one that is meant to write to it. See
	// [fiberx.CrossOriginGuard].
	TrustedOrigins []string

	// AllowCrossOriginWrites removes the guard, so any site may send writes
	// through a visitor's browser. For an API that authenticates every write by a
	// bearer token and uses no cookies at all, that is sound; for anything a
	// browser signs into, or anything open on a private network, it is the hole
	// the guard exists to close.
	AllowCrossOriginWrites bool

	// Hosts are the names the service answers to. Starts with Allowed set to
	// Base.AllowedHosts; set Dynamic for names kept elsewhere, such as a base URL
	// in the database. See [fiberx.HostGuard].
	Hosts fiberx.HostGuardOptions
}

// App is a constructed application. Everything a caller wires against is an
// exported field.
type App struct {
	Name    string
	Version string
	Cfg     config.Base

	Log      *slog.Logger
	HTTP     *fiber.App
	Errors   *fiberx.Errors
	Shutdown *lifecycle.Stack

	// APIBase and AuthBase are the resolved mount points, and API is a route group
	// already mounted at APIBase.
	//
	// Both the string and the router are exported because they serve different
	// callers and neither substitutes for the other: route registration wants the
	// router, while tests building request URLs and handlers embedding a path in a
	// response body want the string.
	APIBase  string
	AuthBase string
	API      fiber.Router

	ctx    context.Context
	cancel context.CancelFunc

	// shuttingDown is released the moment teardown begins, before the HTTP drain,
	// so a long-lived response ends instead of holding the drain open for its
	// full timeout. [App.StreamContext] is how a handler subscribes.
	shuttingDown *shutdownSignal
}

// shutdownSignal tells long-lived responses to stop. Released before the HTTP
// drain, so an event stream — which never ends on its own — ends now rather than
// holding the drain open for its full timeout.
//
// A context, not a channel: Run's teardown and a deferred Close can both release
// it, and a second cancel is a no-op where a second close panics.
type shutdownSignal struct {
	ctx     context.Context
	release context.CancelFunc
}

func newShutdownSignal() *shutdownSignal {
	ctx, cancel := context.WithCancel(context.Background())
	return &shutdownSignal{ctx: ctx, release: cancel}
}

// New performs the boot sequence and returns the constructed application.
//
// The order is fixed: logging, the shutdown stack, tracing, metrics export, the
// application context, then the HTTP server with its probe routes and
// middleware. It is documented here rather than re-derived per project.
//
// New starts no listener. Register routes, declare components, push your own
// teardown steps, then call [App.Run].
func New(o Options) (*App, error) {
	if strings.TrimSpace(o.Name) == "" {
		return nil, errors.New("app: Options.Name is required")
	}

	// Fill the version rather than leave it blank. Go embeds the commit, the build
	// time and whether the tree was dirty into any binary built from a work tree,
	// so this costs the caller nothing and is the difference between a log line
	// that says which build produced it and one that does not. A version the
	// caller did supply is used exactly as given — this fills, it never overrides.
	if strings.TrimSpace(o.Version) == "" {
		o.Version = buildinfo.Get("", "", "").String()
	}

	// Before anything is built: a list that parsed to "trust nobody" or "trust
	// everybody" would start, serve, and be wrong about every client address.
	for _, p := range o.Base.TrustedProxies {
		if !isAddrOrRange(p) {
			return nil, fmt.Errorf("app: TRUSTED_PROXIES entry %q is not an IP address or a CIDR range", p)
		}
	}

	for _, origin := range o.Base.CorsOrigins {
		if !validCORSOrigin(origin) {
			return nil, fmt.Errorf("app: CORS_ORIGINS entry %q is not an origin such as https://app.example.com", origin)
		}
	}

	for _, host := range o.Base.AllowedHosts {
		if !validAllowedHost(host) {
			return nil, fmt.Errorf("app: ALLOWED_HOSTS entry %q is not a host, a .domain, a URL or *", host)
		}
	}

	log := o.Log
	if log == nil {
		log = logx.Setup(logx.Options{
			App: o.Name, Version: o.Version,
			Level: o.Base.LogLevel, Format: o.Base.LogFormat,
		})
	}

	// The open API is warned about where login is wired; this is the other open door.
	if o.Base.MetricsToken == "" && !loopback(o.Base.BindAddr) {
		log.Warn("METRICS_TOKEN is not set and the listener is not on loopback: " +
			"anyone who reaches the port without a proxy can scrape the metrics endpoint (route templates, counts, latencies)")
	}

	ctx, cancel := context.WithCancel(context.Background())

	a := &App{
		Name: o.Name, Version: o.Version, Cfg: o.Base,
		Log:          log,
		Errors:       &fiberx.Errors{Log: log},
		Shutdown:     &lifecycle.Stack{Log: log},
		APIBase:      orDefault(o.APIBase, DefaultAPIBase),
		AuthBase:     orDefault(o.AuthBase, DefaultAuthBase),
		ctx:          ctx,
		cancel:       cancel,
		shuttingDown: newShutdownSignal(),
	}

	// Tracing and metrics export are both opt-in on the standard OTEL env vars
	// and are no-ops without them. They are pushed first, so they flush last —
	// a span emitted by any later teardown step still gets exported.
	traceShutdown, err := tracing.Init(ctx, tracing.Config{ServiceName: o.Name, Version: o.Version, Log: log})
	if err != nil {
		cancel()
		return nil, err
	}
	a.Shutdown.Push("tracing", traceShutdown)

	pipeline, err := metrics.Init(ctx, metrics.Config{
		ServiceName: o.Name, Version: o.Version, Pull: true, Log: log,
	})
	if err != nil {
		cancel()
		return nil, err
	}
	a.Shutdown.Push("metrics-export", pipeline.Shutdown)

	a.HTTP = a.newFiber(o, pipeline.Handler)
	// After newFiber, necessarily: the group is a child of the app it mounts on.
	a.API = a.HTTP.Group(a.APIBase)
	return a, nil
}

// forwardedHeaders are what reverse proxies add to a request they relay. Without
// TRUSTED_PROXIES they are the only sign that a peer is not the scraper itself.
var forwardedHeaders = []string{
	fiber.HeaderXForwardedFor, fiber.HeaderXForwardedHost, fiber.HeaderXForwardedProto,
	"Forwarded", "X-Real-Ip",
}

func forwarded(c fiber.Ctx) bool {
	for _, h := range forwardedHeaders {
		if c.Get(h) != "" {
			return true
		}
	}
	return false
}

// loopback reports whether a BIND_ADDR keeps the listener on this machine.
// Empty binds every interface.
func loopback(bindAddr string) bool {
	host := strings.Trim(strings.TrimSpace(bindAddr), "[]")
	if host == "localhost" {
		return true
	}
	ip := net.ParseIP(host)
	return ip != nil && ip.IsLoopback()
}

// isAddrOrRange reports whether s is something a proxy can be named by.
func isAddrOrRange(s string) bool {
	s = strings.TrimSpace(s)
	if strings.Contains(s, "/") {
		_, _, err := net.ParseCIDR(s)
		return err == nil
	}
	return net.ParseIP(s) != nil
}

// bearerGuard requires `Authorization: Bearer <token>`. With no token it serves
// only a direct peer: a request from a trusted proxy, or carrying a forwarding
// header, came from outside. A proxy that adds no such header goes unseen.
//
// The comparison is constant-time. A token check that returns as soon as it
// finds a wrong byte leaks the correct prefix through its own timing, and
// recovering a secret one byte at a time from a remote endpoint is a published
// technique rather than a theoretical one.
func bearerGuard(token string) fiber.Handler {
	if token == "" {
		return func(c fiber.Ctx) error {
			if c.IsProxyTrusted() || forwarded(c) {
				return fiber.NewError(fiber.StatusForbidden, "set METRICS_TOKEN to scrape through a proxy")
			}
			return c.Next()
		}
	}
	want := []byte("Bearer " + token)
	return func(c fiber.Ctx) error {
		got := []byte(c.Get(fiber.HeaderAuthorization))
		// ConstantTimeCompare is documented to return 0 on a length mismatch
		// without comparing, so the length itself is not protected. That is fine —
		// the length of a token is not the secret — but it does mean the check
		// cannot be skipped for equal-length-only inputs.
		if subtle.ConstantTimeCompare(got, want) != 1 {
			return fiber.NewError(fiber.StatusUnauthorized, "unauthorized")
		}
		return c.Next()
	}
}

// requestID is Fiber's requestid, keeping a caller's X-Request-Id only when it
// is short and plain; anything else is replaced, so it cannot pad every log line.
func requestID() fiber.Handler {
	next := requestid.New()
	return func(c fiber.Ctx) error {
		if id := c.Get(fiber.HeaderXRequestID); id != "" && !plainID(id) {
			c.Request().Header.Del(fiber.HeaderXRequestID)
		}
		return next(c)
	}
}

// plainID reports whether id is at most 64 letters, digits, '-', '_' or '.'.
func plainID(id string) bool {
	if len(id) > 64 {
		return false
	}
	for _, r := range id {
		switch {
		case r >= 'a' && r <= 'z', r >= 'A' && r <= 'Z', r >= '0' && r <= '9', r == '-', r == '_', r == '.':
		default:
			return false
		}
	}
	return true
}

// newFiber builds the HTTP server and the standard middleware chain.
//
// scrape is the Prometheus endpoint, nil when its reader failed to build. Passed
// rather than stored on [App]: where it is mounted is this function's decision,
// and nothing after construction has any use for it.
func (a *App) newFiber(o Options, scrape http.Handler) *fiber.App {
	cfg := fiber.Config{
		AppName:   a.Name,
		BodyLimit: defaultBodyLimit,
		// Bound how long a client may take to send a request and how long an idle
		// keep-alive lingers, so a slow or stuck client cannot pin a connection.
		ReadTimeout:    defaultReadTimeout,
		IdleTimeout:    defaultIdleTimeout,
		ReadBufferSize: defaultReadBufferSize,
		// One renderer, so every returned error crosses the wire as the same
		// envelope. Without it Fiber emits plain text a client cannot parse.
		ErrorHandler: a.Errors.Render,
	}
	if len(o.Base.TrustedProxies) > 0 {
		proxies := make([]string, len(o.Base.TrustedProxies))
		for i, p := range o.Base.TrustedProxies {
			proxies[i] = strings.TrimSpace(p)
		}
		cfg.TrustProxy = true
		cfg.TrustProxyConfig = fiber.TrustProxyConfig{Proxies: proxies}
		cfg.ProxyHeader = fiber.HeaderXForwardedFor
		// Walk the X-Forwarded-For chain from the right, past the proxies named
		// above, and stop. Without it c.IP() is the header as sent — leftmost entry
		// first, which is the one the client wrote.
		cfg.EnableIPValidation = true
	}
	if o.Fiber != nil {
		o.Fiber(&cfg)
	}
	f := fiber.New(cfg)

	sec := Security{
		Headers:        fiberx.DefaultSecurityHeaders(),
		TrustedOrigins: slices.Clone(a.Cfg.CorsOrigins),
		Hosts:          fiberx.HostGuardOptions{Allowed: slices.Clone(a.Cfg.AllowedHosts), Log: a.Log},
	}
	if o.Security != nil {
		o.Security(&sec)
	}

	// Recover first, so it wraps everything below it. A panic without a stack
	// trace is a bare 500 and the least information at exactly the wrong moment.
	f.Use(recovermw.New(recovermw.Config{
		EnableStackTrace: true,
		StackTraceHandler: func(c fiber.Ctx, e any) {
			a.Log.LogAttrs(c.Context(), slog.LevelError, "panic recovered",
				slog.Any("panic", e),
				slog.String("method", c.Method()),
				slog.String("path", c.Route().Path), // the template: a raw path can carry a token
				slog.String("stack", string(debug.Stack())),
			)
		},
	}))
	// Before the rest of the chain, and that placement is the whole point: Fiber
	// walks its stack in registration order, so a probe matches here and returns
	// without ever reaching the middleware below. Probe traffic is the highest
	// volume and lowest information a service sees — a 10-second liveness interval
	// is 8 640 log lines a day, and counting it in http.server.request.duration
	// drags every latency percentile toward the cost of answering `{"status":"ok"}`.
	//
	// Recover is above this line, so a probe that panics is still a 500 rather
	// than a dead process. TestProbesBypassTheRequestLog pins the ordering.
	// The security headers below would be skipped, so the probes carry their own.
	headers := sec.Headers.Middleware()
	f.Get(LivePath, headers, adaptor.HTTPHandler(health.LiveHandler()))

	// The scrape belongs up here for the same reasons and one more: measured by
	// the middleware below, every scrape would add a data point about the act of
	// collecting data points, and at a 15-second interval that self-observation
	// is a visible fraction of the traffic on an otherwise idle service.
	hosts := fiberx.HostGuard(sec.Hosts)
	if scrape != nil {
		guard := bearerGuard(o.Base.MetricsToken)
		if o.Base.MetricsToken == "" {
			// The host guard is mounted below this route, and a DNS-rebinding page
			// is a direct peer too. With a token the page cannot scrape anyway.
			f.Get(MetricsPath, headers, hosts, guard, adaptor.HTTPHandler(scrape))
		} else {
			f.Get(MetricsPath, headers, guard, adaptor.HTTPHandler(scrape))
		}
	}

	f.Use(requestID())
	// After requestid so both ids exist, before the logger so its summary line
	// carries the trace id.
	f.Use(tracing.Middleware())
	f.Use(a.Errors.MetricsAndLogger())
	// Ahead of everything that can answer, so a refusal further down — a 403 from
	// the guard below, a 404, a handler's own error — leaves with them too.
	f.Use(headers)
	// Before anything can answer: a name the service cannot own is a rebinding
	// page, and the cross-origin guard below cannot see it.
	f.Use(hosts)
	// Compress everything except Server-Sent Events: a compressor buffers the
	// writes an event stream exists to flush immediately. EventSource always
	// sends this Accept header, so keying off it leaves SSE uncompressed wherever
	// the route is mounted.
	f.Use(compress.New(compress.Config{
		Next: func(c fiber.Ctx) bool {
			return strings.Contains(c.Get("Accept"), "text/event-stream")
		},
	}))
	corsCfg := cors.Config{
		AllowOrigins: a.Cfg.CorsOrigins,
		// Authorization for a bearer token, the two conditionals for the ETag
		// helpers in fiberx: a header missing here is one a frontend on another
		// origin cannot send, and the failure shows up as a preflight error with no
		// mention of which header.
		AllowHeaders: []string{"Origin", "Content-Type", "Accept", "Authorization", "If-Match", "If-None-Match"},
		AllowMethods: []string{"GET", "POST", "PATCH", "PUT", "DELETE", "OPTIONS"},
		// What a script may read off a response. Without these a cross-origin
		// client sees the body of a 201, a 412 or a 429 and none of the header that
		// tells it what to do next.
		ExposeHeaders: []string{"ETag", "Location", "Retry-After", "X-Request-Id"},
	}
	if len(corsCfg.AllowOrigins) == 0 {
		// Fiber reads an empty list as "every origin"; none configured means none.
		corsCfg.AllowOriginsFunc = func(string) bool { return false }
	}
	f.Use(cors.New(corsCfg))
	// After CORS, so the refusal carries the CORS headers a trusted frontend needs
	// in order to read it — and so a preflight is answered by the middleware whose
	// job that is.
	if !sec.AllowCrossOriginWrites {
		f.Use(fiberx.CrossOriginGuard(sec.TrustedOrigins))
	}
	return f
}

// Context is the application's lifetime. Start background work from it: it is
// cancelled once the HTTP server has drained, not when shutdown begins, so a
// request accepted during the drain can still start work the drain waits for.
//
// A method rather than a field, per the standard library's own shape for a
// stored context (http.Request.Context).
func (a *App) Context() context.Context { return a.ctx }

// StreamContext returns the context a long-lived response should select on —
// SSE, a WebSocket, an NDJSON feed — cancelled before the HTTP server drains so
// the stream ends rather than holding the drain open for its full timeout.
// [App.Context] cannot serve here: it is cancelled after the drain.
//
// Derives from the request context, so the request's trace span carries into the
// stream. Fiber does not cancel that context on client disconnect — a failed
// write is still how you learn that.
//
// Call cancel from inside the stream body, not the handler: with
// SetBodyStreamWriter the handler returns first, so a cancel deferred there
// would sever the stream immediately. Skipping it leaks a drain registration.
//
//	ctx, cancel := h.app.StreamContext(c)
//	c.RequestCtx().SetBodyStreamWriter(func(w *bufio.Writer) {
//		defer cancel()
//		for {
//			select {
//			case ev := <-events:
//				// ...
//			case <-ctx.Done():
//				return
//			}
//		}
//	})
func (a *App) StreamContext(c fiber.Ctx) (context.Context, context.CancelFunc) {
	ctx, cancel := context.WithCancel(c.Context())
	// stop() matters: nothing cancels a Fiber request context, so an unreleased
	// registration accumulates once per stream ever served.
	stop := context.AfterFunc(a.shuttingDown.ctx, cancel)
	return ctx, func() {
		stop()
		cancel()
	}
}

// signalShutdown releases shuttingDown, ending every long-lived response.
func (a *App) signalShutdown() { a.shuttingDown.release() }

// validAllowedHost asks the host guard itself, which panics on an entry that
// names no host, so the rule checked at boot is the one applied later.
func validAllowedHost(entry string) (ok bool) {
	defer func() {
		if recover() != nil {
			ok = false
		}
	}()
	fiberx.HostGuard(fiberx.HostGuardOptions{Allowed: []string{entry}})
	return true
}

// validCORSOrigin asks Fiber's CORS middleware itself, which panics on an origin
// it cannot parse, so the rule checked at boot is the one applied later.
func validCORSOrigin(origin string) (ok bool) {
	defer func() {
		if recover() != nil {
			ok = false
		}
	}()
	cors.New(cors.Config{AllowOrigins: []string{origin}})
	return true
}
