// Package fiberauth is the browser-facing half of [oidcauth]: the Fiber v3
// routes, cookies and middleware that turn a verified identity into a session
// and back again.
//
// It is deliberately separate from oidcauth so the protocol half carries no web
// framework, and it is deliberately small: [Gate] mounts six routes, resolves an
// identity per request, and guards the ones you point at it. It stores nothing
// itself — pass the store neokit ships,
// [github.com/neodata-io/neokit/session.NewSQLite], or your own
// [oidcauth.SessionStore] over whatever database you already have.
//
// Set [Options.Tokens] and a script or a native app can be a signed-in person
// too: a personal API token is recognised wherever a session is, and six more
// routes manage them. An application with token routes of its own takes the
// recognition alone, through [APITokenMiddleware]. See apitoken.go.
//
// # Optional by construction
//
// [Options.Provider] is a function returning a possibly-nil provider, so "no
// login configured" is a first-class state rather than a second flag that can
// disagree with the credentials. When it returns nil:
//
//   - [Gate.ResolveIdentity] returns immediately, reading no cookie and touching
//     no database;
//   - [Gate.RequireOwner] passes every request through, so an application that
//     ships open stays open — unless [Options.Required] is set, which closes the
//     guards with a 503 instead;
//   - the handshake and session-admin routes answer 404, so an unconfigured
//     deployment exposes no auth surface at all.
//
// Logout is the one exception: it keeps working, because a browser holding a
// session cookie from before the login was switched off must still have a way to
// clear it.
//
// # Usage
//
//	sessions, err := session.NewSQLite(db)
//	gate := fiberauth.New(a, fiberauth.Options{
//	    Provider:     func() *oidcauth.Provider { return authn }, // nil ⇒ open
//	    Sessions:     sessions,
//	    CookiePrefix: "myapp",
//	})
//
//	admin := a.API.Group("/admin", gate.RequireOwner())
//
// [New] mounts the identity middleware, then the routes — in that order, which
// is the one a caller cannot arrange by hand: a caller mounting its own
// middleware first would never see identity resolved ahead of the routes that
// read it.
//
// Apply [Gate.RequireOwner] to your own route groups rather than expecting this
// package to hold a list of admin paths: the route definitions already carry
// that knowledge, and a central prefix-matched list both drifts and tends to
// catch public routes that merely share a prefix.
package fiberauth

import (
	"context"
	"errors"
	"log/slog"
	"net/http"
	"strings"
	"time"

	"github.com/go-playground/validator/v10"
	"github.com/gofiber/fiber/v3"

	"github.com/neodata-io/neokit/apitoken"
	"github.com/neodata-io/neokit/app"
	"github.com/neodata-io/neokit/errs"
	"github.com/neodata-io/neokit/fiberx"
	"github.com/neodata-io/neokit/jobs"
	"github.com/neodata-io/neokit/oidcauth"
)

// The two mount points come from the app: [app.App.APIBase] for the API-shaped
// auth routes (whoami, sessions) and [app.App.AuthBase] for the three
// browser-facing handshake routes. They used to be this package's own Options
// fields with their own defaults, which meant a service that moved its API base
// had to remember to move the gate's too. See [app.DefaultAPIBase] and
// [app.DefaultAuthBase].

// DefaultRateLimit caps handshake attempts per minute per client address.
//
// The callback route makes this server POST the provider's token endpoint, so
// without a limit an unauthenticated caller can use it as an amplifier aimed at
// the identity provider.
const DefaultRateLimit = 30

// DefaultTokenMaxAge is how long after its maker signed in a token may live when
// [Options.TokenMaxAge] is unset: the session cap, since a token keeps that
// sign-in's groups and so must not outlast their revocation longer than a session does.
const DefaultTokenMaxAge = 30 * 24 * time.Hour

// handshakeTTL bounds how long a login may sit half-finished.
const handshakeTTL = 10 * time.Minute

// Options configures a [Gate]. Only Provider and Sessions are required.
type Options struct {
	// Provider returns the relying party, or nil when no login is configured.
	//
	// It is a function so that "configured" can be answered at request time and
	// so a caller can box a typed nil into a genuinely nil interface. A nil
	// Options.Provider itself is treated as "never configured".
	Provider func() *oidcauth.Provider

	// Required closes the guards while no login is configured: RequireAuth and
	// RequireOwner answer 503 instead of passing everyone through. Set it for a
	// service that must never run open, so a missing setting cannot open it.
	Required bool

	// Sessions persists signed-in browsers. Required when Provider can return
	// non-nil — without it a sign-in fails with [ReasonServer], since there is
	// nowhere to put the session. [github.com/neodata-io/neokit/session.NewSQLite]
	// is the store neokit ships; any [oidcauth.SessionStore] does.
	Sessions oidcauth.SessionStore

	// CookiePrefix namespaces the two cookies: "{prefix}_session" and
	// "{prefix}_auth_state". Defaults to the app's name, lowercased, so two
	// services on one host do not share a cookie. One that is no valid cookie
	// name is logged as an error and sanitised like the default.
	//
	// Choose it once and keep it: changing it signs everyone out, because the
	// browser still holds a cookie under the old name that nothing reads.
	CookiePrefix string

	// Policy is the session lifetime rule. The zero value means
	// [oidcauth.DefaultPolicy].
	Policy oidcauth.Policy

	// RateLimit caps handshake requests per minute per client address. Zero means
	// [DefaultRateLimit]; negative disables it.
	RateLimit int

	// OnLoginFailure renders a failed sign-in. Nil redirects to
	// [Options.LoginFailurePath] when one is set, and otherwise answers a JSON
	// 401.
	//
	// The callback is reached by a *browser navigation*, not by fetch, so its
	// failures have to land on a page — JSON renders raw at someone who is by
	// definition locked out. Supply this (or LoginFailurePath) to give them a page
	// that explains the [Reason] and offers a retry.
	OnLoginFailure func(c fiber.Ctx, reason Reason, cause error) error

	// LoginFailurePath is a convenience for the common case: the browser is sent
	// to "{path}?reason={reason}" and the cause is logged, never travelling.
	// Ignored when OnLoginFailure is set.
	LoginFailurePath string

	// ReasonParam names the query parameter carrying the [Reason] on a
	// LoginFailurePath redirect. Defaults to "reason" — override it to localise
	// the URL.
	ReasonParam string

	// Tokens enables personal API tokens: `Authorization: Bearer <prefix>…` is
	// recognised wherever a session is, and the routes that make, list and revoke
	// tokens are mounted. Nil leaves all of it off — no middleware, no routes.
	// [github.com/neodata-io/neokit/apitoken.NewSQLite] is the store neokit ships.
	//
	// Like the rest of the gate it is inert while no login is configured: a token
	// is a way to be a signed-in person, and without a login there is none.
	//
	// An application that manages tokens through routes of its own leaves this
	// nil and mounts [APITokenMiddleware] instead: the same recognition, without
	// the routes.
	Tokens apitoken.Store

	// TokenPrefix starts every token this application mints, and is how a request
	// tells one of its own from any other bearer value. Defaults to the cookie
	// prefix and an underscore ("myapp_").
	//
	// Choose it once and keep it, like CookiePrefix: a token under the old prefix
	// is no longer recognised as this application's, and is passed over.
	TokenPrefix string

	// TokenMaxAge is the longest a token may live, counted from the sign-in whose
	// groups it copies. A request may ask for less; one that asks for more, or for
	// nothing, gets this, and a sign-in older than this makes no token (403
	// sign_in_again). Zero means [DefaultTokenMaxAge]. Raising it is how long
	// someone removed at the provider keeps their rights through a token; negative
	// means no expiry, and so for good.
	TokenMaxAge time.Duration

	// Log receives the gate's diagnostics. Nil means slog.Default().
	Log *slog.Logger
}

// Gate is the mounted login gate. Construct it with [New].
type Gate struct {
	provider func() *oidcauth.Provider
	sessions oidcauth.SessionStore
	policy   oidcauth.Policy
	log      *slog.Logger
	required bool

	apiBase       string
	handshakeBase string
	rateLimit     int

	// Cookie names, plain and __Host- prefixed, built once: they are read on
	// every request.
	sessionCookie, sessionCookieHost string // "{prefix}_session"
	stateCookie, stateCookieHost     string // "{prefix}_auth_state"

	onFailure func(c fiber.Ctx, reason Reason, cause error) error

	// tokens is nil when personal API tokens are off. See apitoken.go.
	tokens      apitoken.Store
	tokenPrefix string
	tokenMaxAge time.Duration
	validate    *validator.Validate

	// now is the clock, injectable for tests. Never nil after New.
	now func() time.Time

	// sweepJob prunes expired sessions, when the store supports it, and expired
	// API tokens. See Run.
	sweepJob jobs.Job
	hasSweep bool
}

// New builds the gate and wires it into a. One call — there is no separate
// Register step to forget or to run out of order.
//
// The order it wires in is the point: [Gate.ResolveIdentity] is mounted before
// the handshake routes, because whoami and the session endpoints read the
// identity that middleware resolves. A caller cannot get that order right by
// hand — it needs the gate to obtain the middleware, by which time the routes
// would already be mounted.
//
// It cannot fail: a gate with no Provider is a working gate that is switched off.
//
// New also builds the expired-session and expired-token sweep, including when
// the gate is off, since rows an earlier configuration created outlive it. It
// does not start it: [Gate.Run] does, and neokit.App.Login calls that for you.
func New(a *app.App, o Options) *Gate {
	prefix := strings.TrimSpace(o.CookiePrefix)
	badPrefix := prefix != "" && !validCookieName(prefix+"_auth_state")
	switch {
	case prefix == "":
		prefix = cookiePrefixFor(a.Name)
	case badPrefix:
		prefix = cookiePrefixFor(prefix)
	}
	g := &Gate{
		provider:      o.Provider,
		required:      o.Required,
		sessions:      o.Sessions,
		policy:        o.Policy,
		log:           o.Log,
		apiBase:       a.APIBase,
		handshakeBase: a.AuthBase,
		rateLimit:     o.RateLimit,
		sessionCookie: prefix + "_session",
		stateCookie:   prefix + "_auth_state",
		onFailure:     o.OnLoginFailure,
		tokens:        o.Tokens,
		tokenPrefix:   orDefault(o.TokenPrefix, prefix+"_"),
		tokenMaxAge:   orDefaultAge(o.TokenMaxAge, DefaultTokenMaxAge),
		now:           time.Now,
	}
	g.sessionCookieHost, g.stateCookieHost = hostPrefix+g.sessionCookie, hostPrefix+g.stateCookie
	if g.rateLimit == 0 {
		g.rateLimit = DefaultRateLimit
	}
	if badPrefix {
		// Fiber drops a cookie with an invalid name without a word, so every login
		// would fail as "expired".
		g.logger().Error("Options.CookiePrefix is not a valid cookie name; using a sanitised one",
			"cookie_prefix", strings.TrimSpace(o.CookiePrefix), "using", prefix)
	}
	if g.onFailure == nil {
		g.onFailure = defaultFailureHandler(o.LoginFailurePath, orDefault(o.ReasonParam, "reason"))
	}

	// A configured login with nowhere to store sessions is a dead gate, and the
	// symptom otherwise arrives at someone's first sign-in, not at boot.
	if g.sessions == nil && g.Enabled() {
		g.logger().Error("login is configured but Options.Sessions is nil; sign-in will fail")
	}
	if p := g.Provider(); p != nil {
		cfg := p.Config()
		if cfg.OwnerGroup == "" {
			g.logger().Warn("login is configured without an owner group; no one is an owner")
		}
		if cfg.CallbackPath != g.CallbackPath() {
			g.logger().Error("the provider's callback path is not the gate's; the provider will reject sign-in",
				"provider_callback_path", cfg.CallbackPath, "gate_callback_path", g.CallbackPath())
		}
	}

	if g.required && !g.Enabled() {
		g.logger().Error("login is required but not configured; guarded routes answer 503")
	}

	// Middleware first, then routes: whoami and the session endpoints call
	// IdentityFrom, which reads what ResolveIdentity puts in Locals, and Fiber
	// only runs middleware registered ahead of a route.
	a.HTTP.Use(g.ResolveIdentity())
	g.register(a.HTTP)
	// After the gate's own routes, so those never see a token; ahead of every
	// route the caller mounts once this returns, so those always do.
	if g.tokens != nil {
		// Built once: a validator caches the struct layout it reflected over.
		g.validate = fiberx.NewValidator()
		g.registerTokens(a.HTTP)
	}

	// The sweep runs whether or not login is configured — a store outlives the
	// login that filled it, and nothing else prunes it.
	g.sweepJob, g.hasSweep = g.buildSweep()
	return g
}

// buildSweep is one daily job for both stores: expired sessions, when the store
// can prune in bulk, and expired API tokens, which grant nothing and no longer
// count toward the per-person limit.
func (g *Gate) buildSweep() (jobs.Job, bool) {
	job, sweepsSessions := oidcauth.SweepJob(g.sessions, g.logger())
	if g.tokens == nil {
		return job, sweepsSessions
	}
	sweepSessions := job.Do
	if !sweepsSessions {
		job = jobs.Job{
			Name: "oidc-session-sweep", Every: oidcauth.SweepInterval,
			Timeout: 30 * time.Second, RunAtStart: true, Log: g.logger(),
		}
	}
	job.Do = func(ctx context.Context) error {
		var err error
		if sweepSessions != nil {
			err = sweepSessions(ctx)
		}
		return errors.Join(err, g.pruneTokens(ctx))
	}
	return job, true
}

// pruneTokens deletes expired API tokens through the Store interface, so a
// store of the application's own is pruned too.
func (g *Gate) pruneTokens(ctx context.Context) error {
	tokens, err := g.tokens.ListAllTokens(ctx)
	if err != nil {
		return err
	}
	now, n := g.now().UTC(), 0
	for _, t := range tokens {
		if t.Live(now) {
			continue
		}
		if err := g.tokens.RevokeToken(ctx, t.ID); err != nil && !errors.Is(err, errs.ErrNotFound) {
			return err
		}
		n++
	}
	if n > 0 {
		g.logger().InfoContext(ctx, "swept expired API tokens", "count", n)
	}
	return nil
}

// Run runs the sweep until ctx is done: expired sessions, if the session store
// supports pruning in bulk (see [oidcauth.SweepJob]), and expired API tokens
// when [Options.Tokens] is set. With neither it returns at once. Start it
// whether or not a login is configured, with
// safe.Go(a.Context(), "session sweep", func() { gate.Run(a.Context()) }).
func (g *Gate) Run(ctx context.Context) {
	if !g.hasSweep {
		return
	}
	g.sweepJob.Run(ctx)
}

// orDefaultAge maps an unset duration to def and a negative one to "no limit".
func orDefaultAge(v, def time.Duration) time.Duration {
	switch {
	case v == 0:
		return def
	case v < 0:
		return 0
	}
	return v
}

func orDefault(v, def string) string {
	if v = strings.TrimSpace(v); v == "" {
		return def
	}
	return v
}

func (g *Gate) logger() *slog.Logger {
	if g.log != nil {
		return g.log
	}
	return slog.Default()
}

// Provider returns the relying party, or nil when no login is configured.
func (g *Gate) Provider() *oidcauth.Provider {
	if g.provider == nil {
		return nil
	}
	return g.provider()
}

// Enabled reports whether a login is configured.
func (g *Gate) Enabled() bool { return g.Provider() != nil }

// LoginPath is where a browser starts the handshake. [Gate.Whoami] returns it to
// the client, so it is a method rather than a literal: a second copy would part
// company the first time the base path moves.
func (g *Gate) LoginPath() string { return g.handshakeBase + "/login" }

// CallbackPath is the OIDC redirect URI's path. It must agree with the
// provider's [oidcauth.Config.CallbackPath]; [New] logs an error when it does not.
func (g *Gate) CallbackPath() string { return g.handshakeBase + "/callback" }

// LogoutPath ends the local session.
func (g *Gate) LogoutPath() string { return g.handshakeBase + "/logout" }

// WhoamiPath reports the signed-in identity.
func (g *Gate) WhoamiPath() string { return g.apiBase + "/auth/whoami" }

// SessionsPath is the owner-only session list.
func (g *Gate) SessionsPath() string { return g.apiBase + "/auth/sessions" }

// validCookieName reports whether Fiber will send a cookie of this name.
func validCookieName(name string) bool {
	return (&http.Cookie{Name: name, Value: "x"}).Valid() == nil //nolint:gosec // never sent; only checks the name
}

// cookiePrefixFor makes an app name safe as a cookie name: lowercase letters,
// digits, '-' and '_', anything else becoming '-'.
func cookiePrefixFor(name string) string {
	safe := strings.Trim(strings.Map(func(r rune) rune {
		switch {
		case r >= 'a' && r <= 'z', r >= '0' && r <= '9', r == '-', r == '_':
			return r
		case r >= 'A' && r <= 'Z':
			return r + ('a' - 'A')
		}
		return '-'
	}, strings.TrimSpace(name)), "-")
	if safe == "" {
		return "auth"
	}
	return safe
}
