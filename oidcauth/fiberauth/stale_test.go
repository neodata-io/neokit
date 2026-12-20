package fiberauth

import (
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/gofiber/fiber/v3"

	"github.com/neodata-io/neokit/oidcauth"
)

// Pointing the service at another identity provider must retire the sessions
// the old one made, as it already does for API tokens.
func TestASessionFromAnotherLoginIsRefused(t *testing.T) {
	store := newMemStore()
	sess := liveSession(true)
	sess.Issuer = "https://old-id.example.com"
	store.put("tok", sess)
	g := newGate(t, newTestApp(t), testProvider(t, "http://app.test"), store)

	resp := do(t, probeApp(g), withCookie(httptest.NewRequest(http.MethodGet, "/open", nil), "myapp_session", "tok"))
	body, _ := io.ReadAll(resp.Body)
	if string(body) != "anon" {
		t.Errorf("body = %q, want anon: the session was made under another login", body)
	}
}

func TestSignInRecordsTheLoginItWasMadeUnder(t *testing.T) {
	store := newMemStore()
	provider := testProvider(t, "http://app.test")
	g := newGate(t, newTestApp(t), provider, store)

	app := fiber.New()
	app.Get("/issue", func(c fiber.Ctx) error {
		return g.issueSession(c, oidcauth.Identity{Subject: "u-1"}, provider.Issuer(), false)
	})
	do(t, app, httptest.NewRequest(http.MethodGet, "/issue", nil))

	list, _ := store.ListSessions(t.Context())
	if len(list) != 1 || list[0].Issuer != provider.Issuer() {
		t.Fatalf("stored sessions = %+v, want one under %q", list, provider.Issuer())
	}
}

func tokenGate(t *testing.T, maxAge time.Duration) *Gate {
	t.Helper()
	return New(newTestApp(t), Options{
		Provider:    func() *oidcauth.Provider { return nil },
		RateLimit:   -1,
		TokenMaxAge: maxAge,
	})
}

// A token keeps the groups it was made with, so by default it must not keep a
// revoked person's rights longer than a session would.
func TestATokenKeepsStaleRightsNoLongerThanASessionUnlessToldOtherwise(t *testing.T) {
	now := time.Date(2026, 11, 25, 12, 0, 0, 0, time.UTC)
	sessionCap := oidcauth.DefaultPolicy().MaxLifetime

	got, ok := tokenGate(t, 0).tokenExpiry(now, now, nil)
	if !ok || got == nil || got.After(now.Add(sessionCap)) {
		t.Errorf("expiry with TokenMaxAge unset = %v, want no later than %v", got, now.Add(sessionCap))
	}
}

func TestANegativeTokenMaxAgeLetsATokenLiveForever(t *testing.T) {
	now := time.Date(2026, 11, 25, 12, 0, 0, 0, time.UTC)

	if got, ok := tokenGate(t, -1).tokenExpiry(now, time.Time{}, nil); !ok || got != nil {
		t.Errorf("expiry with a negative TokenMaxAge = %v, want none", got)
	}
}

// signInSession stores a member session that signed in at signedIn and stays
// live for a week, and returns its cookie.
func (r *tokenRig) signInSession(signedIn time.Time) string {
	sess := liveSession(false)
	sess.ID = "sess-old"
	sess.CreatedAt = signedIn
	sess.ExpiresAt = time.Now().UTC().Add(7 * 24 * time.Hour)
	return r.sessions.put("old-session", sess)
}

// A token copies the groups of the sign-in it was made from, so it must not
// outlive what that sign-in could: minted late in a session, it ends with it.
func TestATokenEndsNoLaterThanTheSignInItCopiesCouldLast(t *testing.T) {
	r := newTokenRig(t, nil)
	signedIn := time.Now().UTC().Add(-29 * 24 * time.Hour).Truncate(time.Second)
	made := r.mint(r.signInSession(signedIn), "ci")

	if made.ExpiresAt == nil {
		t.Fatal("expiresAt is missing")
	}
	expires, _ := time.Parse(time.RFC3339, *made.ExpiresAt)
	if latest := signedIn.Add(DefaultTokenMaxAge); expires.After(latest) {
		t.Errorf("expiresAt = %s, want no later than %s (sign-in + TokenMaxAge)", expires, latest)
	}
}

func TestASignInTooOldForAnyTokenIsAskedToSignInAgain(t *testing.T) {
	r := newTokenRig(t, nil, func(o *Options) { o.TokenMaxAge = 24 * time.Hour })
	cookie := r.signInSession(time.Now().UTC().Add(-48 * time.Hour))

	resp := r.call(http.MethodPost, r.g.MyTokensPath(), cookie, "", map[string]any{"name": "ci"})
	if body := text(t, resp); resp.StatusCode != http.StatusForbidden || !strings.Contains(body, "sign_in_again") {
		t.Errorf("status = %d, body = %s; want 403 sign_in_again", resp.StatusCode, body)
	}
}

// Unknown fails closed: with no sign-in time there is nothing to bound the
// token's copied groups by, unless tokens are meant never to expire.
func TestAnUnknownSignInTimeMintsOnlyANeverExpiringToken(t *testing.T) {
	r := newTokenRig(t, nil)
	resp := r.call(http.MethodPost, r.g.MyTokensPath(), r.signInSession(time.Time{}), "", map[string]any{"name": "ci"})
	if resp.StatusCode != http.StatusForbidden {
		t.Errorf("with a maximum: status = %d, want 403", resp.StatusCode)
	}

	forever := newTokenRig(t, nil, func(o *Options) { o.TokenMaxAge = -1 })
	if made := forever.mint(forever.signInSession(time.Time{}), "ci"); made.ExpiresAt != nil {
		t.Errorf("with no maximum: expiresAt = %s, want none", *made.ExpiresAt)
	}
}
