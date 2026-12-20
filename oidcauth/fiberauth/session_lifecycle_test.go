package fiberauth

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"net/url"
	"strings"
	"testing"
	"time"

	"github.com/gofiber/fiber/v3"

	"github.com/neodata-io/neokit/apitoken"
	"github.com/neodata-io/neokit/oidcauth"
)

// staleSession is a live session last seen long enough ago to be renewed.
func staleSession() oidcauth.Session {
	now := time.Now().UTC()
	s := liveSession(true)
	s.CreatedAt = now.Add(-24 * time.Hour)
	s.LastSeenAt = now.Add(-2 * time.Hour)
	s.ExpiresAt = now.Add(time.Hour)
	return s
}

func sessionCookieIn(resp *http.Response, name string) *http.Cookie {
	for _, c := range resp.Cookies() {
		if c.Name == name {
			return c
		}
	}
	return nil
}

// A shared cache that stores Set-Cookie would replay one user's session token to
// everyone who fetches the same publicly cacheable response.
func TestARenewalIsNeverSentOnAPubliclyCacheableResponse(t *testing.T) {
	for _, cc := range []string{"public, max-age=31536000, immutable", "max-age=60, S-MAXAGE=600"} {
		t.Run(cc, func(t *testing.T) {
			store := newMemStore()
			store.put("tok", staleSession())
			g := newGate(t, newTestApp(t), testProvider(t, "http://app.test"), store)
			app := probeApp(g)
			app.Get("/asset", func(c fiber.Ctx) error {
				c.Set(fiber.HeaderCacheControl, cc)
				return c.SendString("asset")
			})

			resp := do(t, app, withCookie(httptest.NewRequest(http.MethodGet, "/asset", nil), "myapp_session", "tok"))
			if c := sessionCookieIn(resp, "myapp_session"); c != nil {
				t.Fatalf("a %q response carried the session cookie %+v", cc, c)
			}

			// The next private response renews instead.
			resp = do(t, app, withCookie(httptest.NewRequest(http.MethodGet, "/open", nil), "myapp_session", "tok"))
			if c := sessionCookieIn(resp, "myapp_session"); c == nil || c.Value != "tok" {
				t.Errorf("the next private response did not renew the cookie: %v", resp.Cookies())
			}
		})
	}
}

// A handler that set the session cookie itself (sign-in) or cleared it (logout)
// has the last word: the renewal must not put the old token back.
func TestARenewalNeverOverwritesTheCookieTheRouteSet(t *testing.T) {
	store := newMemStore()
	store.put("old", staleSession())
	a := newTestApp(t)
	g := newGate(t, a, testProvider(t, "http://app.test"), store)

	resp := do(t, a.HTTP, withCookie(httptest.NewRequest(http.MethodPost, g.LogoutPath(), nil), "myapp_session", "old"))
	if c := sessionCookieIn(resp, "myapp_session"); c == nil || c.Value != "" {
		t.Errorf("logout's Set-Cookie = %+v, want the cleared cookie, not the renewed one", c)
	}
}

// Signing in again retires the session the browser held, so a copy of the old
// cookie stops working once its owner re-authenticates.
func TestSigningInAgainEndsTheSessionTheBrowserHeld(t *testing.T) {
	r := newCallbackRig(t)
	signIn := func(cookies ...*http.Cookie) *http.Cookie {
		t.Helper()
		state, nonce, hs := r.login()
		r.idp.nonce = nonce
		resp := r.callback(url.Values{"state": {state}, "code": {"c"}}, append(cookies, hs)...)
		c := sessionCookieIn(resp, r.g.sessionCookieName(true))
		if resp.StatusCode != http.StatusFound || c == nil || c.Value == "" {
			t.Fatalf("sign-in: status = %d, cookie = %+v", resp.StatusCode, c)
		}
		return c
	}
	first := signIn()
	second := signIn(first)

	if second.Value == first.Value {
		t.Fatal("the second sign-in reused the first token")
	}
	if n := r.sessions(); n != 1 {
		t.Errorf("sessions stored = %d, want 1: the superseded one must be gone", n)
	}
}

// Each sign-in from a browser that kept no cookie adds a row; a person keeps at
// most maxSessionsPerSubject, losing the oldest, and nobody else loses any.
func TestAPersonKeepsABoundedNumberOfSessions(t *testing.T) {
	r := newCallbackRig(t)
	issuer := r.g.Provider().Issuer()
	now := time.Now().UTC()
	for i := range maxSessionsPerSubject {
		s := liveSession(true)
		s.ID, s.Issuer, s.Subject = fmt.Sprintf("old-%02d", i), issuer, "u-1"
		s.CreatedAt = now.Add(-time.Duration(maxSessionsPerSubject-i) * time.Minute)
		r.store.put(s.ID, s)
	}
	other := liveSession(true)
	other.ID, other.Issuer, other.Subject = "someone-else", issuer, "u-2"
	r.store.put("other", other)

	state, nonce, hs := r.login()
	r.idp.nonce = nonce
	if resp := r.callback(url.Values{"state": {state}, "code": {"c"}}, hs); resp.StatusCode != http.StatusFound {
		t.Fatalf("sign-in: status = %d", resp.StatusCode)
	}

	list, _ := r.store.ListSessions(t.Context())
	mine, ids := 0, map[string]bool{}
	for _, s := range list {
		ids[s.ID] = true
		if s.Subject == "u-1" {
			mine++
		}
	}
	if mine != maxSessionsPerSubject {
		t.Errorf("u-1 holds %d sessions, want %d", mine, maxSessionsPerSubject)
	}
	if ids["old-00"] {
		t.Error("the oldest session survived; it is the one to end")
	}
	if !ids["someone-else"] {
		t.Error("another person's session was ended")
	}
}

// The token path already answers 503 when its store cannot be asked; a session
// lookup that fails is not "anonymous" either.
func TestASessionStoreFailureIsNotAnonymous(t *testing.T) {
	store := newMemStore()
	store.failLookup = errors.New("database is locked")
	g := newGate(t, newTestApp(t), testProvider(t, "http://app.test"), store)
	app := probeApp(g)

	resp := do(t, app, withCookie(httptest.NewRequest(http.MethodGet, "/open", nil), "myapp_session", "tok"))
	if resp.StatusCode != http.StatusServiceUnavailable {
		t.Errorf("with a cookie: status = %d, want 503", resp.StatusCode)
	}
	resp = do(t, app, httptest.NewRequest(http.MethodGet, "/open", nil))
	if resp.StatusCode != http.StatusOK {
		t.Errorf("without a cookie: status = %d, want 200; nothing was looked up", resp.StatusCode)
	}
}

// Logout must still sign the browser out when the store is failing.
func TestLogoutClearsTheCookieEvenWhenTheStoreFails(t *testing.T) {
	store := newMemStore()
	store.failLookup = errors.New("database is locked")
	a := newTestApp(t)
	g := newGate(t, a, testProvider(t, "http://app.test"), store)

	resp := do(t, a.HTTP, withCookie(httptest.NewRequest(http.MethodPost, g.LogoutPath(), nil), "myapp_session", "tok"))
	if resp.StatusCode >= 500 || !clearsCookie(resp, "myapp_session") {
		t.Errorf("status = %d, cookies = %v; want the session cookie cleared", resp.StatusCode, resp.Cookies())
	}
}

// The list says which sessions still sign anyone in, and calls only those owners:
// an expired row or one from another login is listed so it can be cleared.
func TestTheSessionListMarksDeadSessions(t *testing.T) {
	store := newMemStore()
	token := store.put("owner-token", liveSession(true))
	dead := liveSession(true)
	dead.ID, dead.Issuer = "dead", "https://old-id.example.com"
	dead.ExpiresAt = time.Now().UTC().Add(-time.Hour)
	store.put("dead-token", dead)
	a := newTestApp(t)
	g := newGate(t, a, testProvider(t, "http://app.test"), store)

	resp := do(t, a.HTTP, withCookie(httptest.NewRequest(http.MethodGet, g.SessionsPath(), nil), "myapp_session", token))
	raw, _ := io.ReadAll(resp.Body)
	var list []map[string]any
	if err := json.Unmarshal(raw, &list); err != nil {
		t.Fatalf("body %s: %v", raw, err)
	}
	for _, v := range list {
		live := v["id"] == "sess-1"
		if v["active"] != live || v["owner"] != live {
			t.Errorf("row %v: want active and owner %v", v, live)
		}
		if s, _ := v["expiresAt"].(string); s == "" {
			t.Errorf("row %v has no expiresAt", v)
		}
	}
}

// A handler keys its records on issuer and subject, so the identity names both,
// also for a session stored before the issuer was recorded.
func TestTheResolvedIdentityNamesItsIssuer(t *testing.T) {
	store := newMemStore()
	store.put("tok", liveSession(true)) // Issuer "", from before it was recorded
	p := testProvider(t, "http://app.test")
	g := newGate(t, newTestApp(t), p, store)
	app := fiber.New()
	app.Use(g.ResolveIdentity())
	app.Get("/", func(c fiber.Ctx) error {
		id, _ := IdentityFrom(c)
		return c.SendString(id.Issuer)
	})

	resp := do(t, app, withCookie(httptest.NewRequest(http.MethodGet, "/", nil), "myapp_session", "tok"))
	if body, _ := io.ReadAll(resp.Body); string(body) != p.Issuer() {
		t.Errorf("issuer = %q, want %q", body, p.Issuer())
	}
}

// An explicit prefix that is no valid cookie name would have every cookie
// dropped and every login fail as "expired", with nothing logged.
func TestAnInvalidCookiePrefixIsReportedAndRepaired(t *testing.T) {
	var buf bytes.Buffer
	a := newTestApp(t)
	g := New(a, Options{
		Provider:     func() *oidcauth.Provider { return testProvider(t, "http://app.test") },
		Sessions:     newMemStore(),
		CookiePrefix: "my app",
		RateLimit:    -1,
		Log:          slog.New(slog.NewTextHandler(&buf, nil)),
	})
	if !strings.Contains(buf.String(), "level=ERROR") || !strings.Contains(buf.String(), "CookiePrefix") {
		t.Errorf("log = %q, want an error naming CookiePrefix", buf.String())
	}
	resp := do(t, a.HTTP, httptest.NewRequest(http.MethodPost, g.LogoutPath(), nil))
	if len(resp.Cookies()) == 0 {
		t.Error("logout set no cookie: the prefix still makes every cookie invalid")
	}

	buf.Reset()
	New(newTestApp(t), Options{
		Provider:     func() *oidcauth.Provider { return testProvider(t, "http://app.test") },
		Sessions:     newMemStore(),
		CookiePrefix: "My_App-2",
		Log:          slog.New(slog.NewTextHandler(&buf, nil)),
	})
	if strings.Contains(buf.String(), "CookiePrefix") {
		t.Errorf("log = %q, want nothing about a valid prefix", buf.String())
	}
}

// The gate's callback route and the provider's redirect URI are configured in
// two places; a mismatch is a login the provider rejects, so it is said at boot.
func TestACallbackPathTheProviderDoesNotUseIsReportedAtBoot(t *testing.T) {
	boot := func(callback string) string {
		p, err := oidcauth.New(oidcauth.Config{
			Issuer: "https://id.example.com", ClientID: "app", ClientSecret: "s",
			BaseURL: "http://app.test", OwnerGroup: "admins", CallbackPath: callback,
		})
		if err != nil {
			t.Fatal(err)
		}
		var buf bytes.Buffer
		New(newTestApp(t), Options{
			Provider: func() *oidcauth.Provider { return p },
			Sessions: newMemStore(),
			Log:      slog.New(slog.NewTextHandler(&buf, nil)),
		})
		return buf.String()
	}
	if log := boot("/elsewhere/callback"); !strings.Contains(log, "level=ERROR") || !strings.Contains(log, "callback") {
		t.Errorf("log = %q, want an error about the callback path", log)
	}
	if log := boot(""); strings.Contains(log, "callback") {
		t.Errorf("log = %q, want nothing when the paths agree", log)
	}
}

// Expired tokens grant nothing and no longer count toward the limit, so without
// a sweep a person can add rows for ever.
func TestTheSweepPrunesExpiredAPITokens(t *testing.T) {
	r := newTokenRig(t, nil)
	issuer := r.g.Provider().Issuer()
	past := time.Now().UTC().Add(-time.Hour).Truncate(time.Second)
	later := time.Now().UTC().Add(time.Hour).Truncate(time.Second)
	for id, exp := range map[string]*time.Time{"expired": &past, "live": &later, "forever": nil} {
		tok := apitoken.Token{ID: id, Name: id, Issuer: issuer, Subject: "u-1", CreatedAt: past.Add(-time.Hour), ExpiresAt: exp}
		if err := r.tokens.CreateToken(t.Context(), tok, "hash-"+id); err != nil {
			t.Fatal(err)
		}
	}

	ctx, cancel := context.WithCancel(t.Context())
	stopped := make(chan struct{})
	go func() { defer close(stopped); r.g.Run(ctx) }()
	t.Cleanup(func() { cancel(); <-stopped })

	deadline := time.Now().Add(2 * time.Second)
	for {
		list, err := r.tokens.ListAllTokens(t.Context())
		if err != nil {
			t.Fatal(err)
		}
		ids := map[string]bool{}
		for _, tok := range list {
			ids[tok.ID] = true
		}
		if !ids["expired"] {
			if !ids["live"] || !ids["forever"] {
				t.Fatalf("the sweep removed a live token: left %v", ids)
			}
			return
		}
		if time.Now().After(deadline) {
			t.Fatal("Run never pruned the expired token")
		}
		time.Sleep(10 * time.Millisecond)
	}
}

// The validator tag and apitoken.NameMaxLen are one limit, counted in
// characters on both sides.
func TestATokenNameMayBeNameMaxLenCharacters(t *testing.T) {
	r := newTokenRig(t, nil)
	resp := r.call(http.MethodPost, r.g.MyTokensPath(), memberCookie, "", map[string]any{"name": strings.Repeat("é", apitoken.NameMaxLen)})
	if resp.StatusCode != http.StatusCreated {
		t.Errorf("%d characters: status = %d, want 201", apitoken.NameMaxLen, resp.StatusCode)
	}
	resp = r.call(http.MethodPost, r.g.MyTokensPath(), memberCookie, "", map[string]any{"name": strings.Repeat("a", apitoken.NameMaxLen+1)})
	if resp.StatusCode == http.StatusCreated || resp.StatusCode >= 500 {
		t.Errorf("%d characters: status = %d, want a validation error", apitoken.NameMaxLen+1, resp.StatusCode)
	}
}
