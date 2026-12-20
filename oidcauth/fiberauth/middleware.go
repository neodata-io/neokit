package fiberauth

import (
	"strings"
	"time"

	"github.com/gofiber/fiber/v3"

	"github.com/neodata-io/neokit/fiberx"
	"github.com/neodata-io/neokit/logx"
	"github.com/neodata-io/neokit/oidcauth"
	"github.com/neodata-io/neokit/session"
)

// identityKey holds the resolved *oidcauth.Identity. An unexported type, so no
// other package can write an entry the gate reads; [WithIdentity] is for tests.
type identityKey struct{}

// signedInKey holds when the request's session signed in: a token minted from it
// copies that sign-in's groups, so its lifetime counts from then.
type signedInKey struct{}

// errSessionLookup answers a request whose session cookie could not be checked:
// not knowing is not anonymous, as for a token.
var errSessionLookup = fiber.NewError(fiber.StatusServiceUnavailable, "could not check the session")

// ResolveIdentity recognises the signed-in user from the session cookie and
// stashes the identity for [Gate.RequireOwner], [Gate.Whoami] and handlers.
//
// It never refuses a request for want of a session — enforcement is a guard's
// job. A cookie whose session the store cannot look up answers 503, except on
// logout, which must still sign the browser out. Mount it once, before your routes.
//
// When no login is configured it returns immediately: no cookie is read, the
// session store is not touched, and nothing is allocated. That is the "no cost
// when unused" property, and it is asserted by a benchmark.
func (g *Gate) ResolveIdentity() fiber.Handler {
	return func(c fiber.Ctx) error {
		provider := g.Provider()
		if provider == nil {
			return c.Next()
		}
		secure := provider.CookieSecure()
		id, renew, err := g.resolveSession(c, provider, secure)
		if err != nil && !g.isLogout(c) {
			return errSessionLookup
		}
		if id != nil {
			c.Locals(identityKey{}, id)
		}
		err = c.Next()
		if renew != nil {
			g.renewSession(c, renew, secure)
		}
		return err
	}
}

// renewal is a session due to be rolled forward once the response is known.
type renewal struct {
	id, token string
	createdAt time.Time
}

// resolveSession turns the session cookie into an identity. It returns nil for
// an absent, unknown, or expired cookie, and a renewal when the session has not
// been touched recently.
func (g *Gate) resolveSession(c fiber.Ctx, provider *oidcauth.Provider, secure bool) (*oidcauth.Identity, *renewal, error) {
	token := c.Cookies(g.sessionCookieName(secure))
	if token == "" || g.sessions == nil {
		return nil, nil, nil // the overwhelmingly common path: no cookie, no database read
	}
	ctx := c.Context()
	sess, ok, err := g.sessions.SessionByToken(ctx, session.HashToken(token))
	if err != nil {
		g.logger().ErrorContext(ctx, "session lookup failed", logx.Err(err))
		return nil, nil, err
	}
	if !ok {
		return nil, nil, nil
	}

	now := g.now().UTC()
	// Expiry and the absolute cap are re-checked here, not merely trusted to the
	// store: SessionStore is an interface, and a security property must not depend
	// on which implementation is wired in. A store that returns a row verbatim
	// would otherwise silently authenticate an expired session, and nothing in
	// this middleware's own tests would notice.
	if !g.policy.Live(sess, now) {
		return nil, nil, nil
	}
	// A session made under another identity provider is not this login's. An
	// empty issuer is a row from before it was recorded, and runs out on its own.
	if sess.Issuer != "" && sess.Issuer != provider.Issuer() {
		return nil, nil, nil
	}
	var renew *renewal
	if g.policy.NeedsTouch(sess, now) {
		// The token outlives this handler, so it is copied out of Fiber's buffer.
		renew = &renewal{id: sess.ID, token: strings.Clone(token), createdAt: sess.CreatedAt}
	}

	c.Locals(signedInKey{}, sess.CreatedAt)
	id := sess.Identity()
	id.Issuer = provider.Issuer() // also for a row from before the issuer was recorded
	// Ownership is re-derived from the groups under the owner group configured
	// *now*, not read from the flag stored at sign-in. The stored flag reflects
	// the rule of the day the session was minted: tightening the owner group
	// would otherwise leave every existing session with the old rights until it
	// expired, and revoking sessions one by one is not a fix anyone remembers.
	// The groups themselves are still the sign-in snapshot — a change at the
	// provider takes effect on the next login, as with any OIDC relying party.
	id.Owner = provider.IsOwner(id.Groups)
	return &id, renew, nil
}

// renewSession rolls a session forward after the route ran. It skips a response
// that set the cookie itself (sign-in, logout) or that a shared cache may store,
// which would replay the token to others; the next request renews instead.
func (g *Gate) renewSession(c fiber.Ctx, r *renewal, secure bool) {
	if len(c.Response().Header.PeekCookie(g.sessionCookieName(secure))) > 0 ||
		sharedCacheable(c.GetRespHeader(fiber.HeaderCacheControl)) {
		return
	}
	ctx := c.Context()
	now := g.now().UTC()
	// ExpiryFor clamps the sliding renewal to the absolute cap, which is what
	// lets a sweeper collect the row on schedule instead of it sitting
	// unreachable — rejected at read time but never expired — forever.
	expires := g.policy.ExpiryFor(r.createdAt, now)
	if err := g.sessions.TouchSession(ctx, r.id, now, expires); err != nil {
		// Freshness is not worth failing a request the user is entitled to.
		g.logger().WarnContext(ctx, "session touch failed", logx.Err(err))
		return
	}
	// The browser keeps the cookie only until its own Expires, so it moves too.
	g.setSessionCookie(c, r.token, expires, secure)
}

// sharedCacheable reports whether Cache-Control lets a shared cache store the
// response: "public" or "s-maxage".
func sharedCacheable(cc string) bool {
	for d := range strings.SplitSeq(cc, ",") {
		name, _, _ := strings.Cut(strings.TrimSpace(d), "=")
		if strings.EqualFold(name, "public") || strings.EqualFold(name, "s-maxage") {
			return true
		}
	}
	return false
}

// isLogout reports whether the request is for the logout route, which Fiber
// matches case-insensitively and with or without a trailing slash.
func (g *Gate) isLogout(c fiber.Ctx) bool {
	return c.Method() == fiber.MethodPost &&
		strings.EqualFold(strings.TrimSuffix(c.Path(), "/"), g.LogoutPath())
}

// errLoginNotConfigured answers a guard on a gate with [Options.Required] while
// no login is configured. 503, not 401: no credential could satisfy it.
var errLoginNotConfigured = &fiberx.APIError{
	Status: fiber.StatusServiceUnavailable, Code: "login_not_configured",
	Message: "login is required but not configured",
}

// withoutLogin is what a guard does while no login is configured: pass, or
// refuse when the gate is [Options.Required].
func (g *Gate) withoutLogin(c fiber.Ctx) error {
	if g.required {
		return errLoginNotConfigured
	}
	return c.Next()
}

// RequireOwner guards a route for the signed-in owner.
//
// It passes through when no login is configured, which is what makes the whole
// gate additive: an application that ships open stays open until credentials are
// set, and switching them off restores that exactly. Otherwise it answers 401
// (no session) or 403 (signed in, not an owner). With [Options.Required] it
// answers 503 instead of passing through.
//
// Apply it to your own route groups. See the package doc for why this package
// does not hold a list of admin paths.
func (g *Gate) RequireOwner() fiber.Handler {
	return func(c fiber.Ctx) error {
		if !g.Enabled() {
			return g.withoutLogin(c)
		}
		id, ok := IdentityFrom(c)
		switch {
		case !ok:
			return fiber.NewError(fiber.StatusUnauthorized, "authentication required")
		case !id.Owner:
			return fiber.NewError(fiber.StatusForbidden, "owner access required")
		}
		return c.Next()
	}
}

// RequireAuth guards a route for any signed-in user, without the owner check.
// Like [Gate.RequireOwner] it passes through when no login is configured.
func (g *Gate) RequireAuth() fiber.Handler {
	return func(c fiber.Ctx) error {
		if !g.Enabled() {
			return g.withoutLogin(c)
		}
		if _, ok := IdentityFrom(c); !ok {
			return fiber.NewError(fiber.StatusUnauthorized, "authentication required")
		}
		return c.Next()
	}
}

// requireConfigured 404s a route unless a login is configured, so an
// unconfigured deployment exposes no auth surface at all.
//
// [Gate.RequireOwner] alone is not enough for the session-admin routes. It
// deliberately passes through when no login is configured — that is the open
// model — but session rows outlive the gate being switched off. Without this, a
// deployment that once had a login and no longer does would turn every past
// session's name, email and user-agent into unauthenticated, readable PII, and
// let any caller revoke logins.
func (g *Gate) requireConfigured() fiber.Handler {
	return func(c fiber.Ctx) error {
		if !g.Enabled() {
			return fiber.NewError(fiber.StatusNotFound, "login is not configured")
		}
		return c.Next()
	}
}

// IdentityFrom returns the identity resolved for this request, or (nil, false)
// when the request is unauthenticated or no login is configured.
func IdentityFrom(c fiber.Ctx) (*oidcauth.Identity, bool) {
	if v, ok := c.Locals(identityKey{}).(*oidcauth.Identity); ok && v != nil {
		return v, true
	}
	return nil, false
}

// WithIdentity attaches an identity to a request, the counterpart to
// [IdentityFrom]. It is for tests: a handler test in another package has no
// other way to stand in for [Gate.ResolveIdentity]. Production code that calls
// it bypasses the session check.
func WithIdentity(c fiber.Ctx, id *oidcauth.Identity) {
	if id == nil {
		return
	}
	c.Locals(identityKey{}, id)
}
