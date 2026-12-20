package fiberauth

import (
	"crypto/rand"
	"crypto/rsa"
	"encoding/base64"
	"encoding/json"
	"math/big"
	"net/http"
	"net/http/httptest"
	"net/url"
	"strings"
	"testing"
	"time"

	"github.com/golang-jwt/jwt/v5"

	neoapp "github.com/neodata-io/neokit/app"
	"github.com/neodata-io/neokit/oidcauth"
)

// fakeIDP is an OpenID provider that signs an ID token carrying nonce, which a
// test sets from the login redirect (or spoils).
type fakeIDP struct {
	key   *rsa.PrivateKey
	url   string
	nonce string
}

func newFakeIDP(t *testing.T) *fakeIDP {
	t.Helper()
	key, err := rsa.GenerateKey(rand.Reader, 2048)
	if err != nil {
		t.Fatal(err)
	}
	i := &fakeIDP{key: key}
	mux := http.NewServeMux()
	mux.HandleFunc("/.well-known/openid-configuration", func(w http.ResponseWriter, _ *http.Request) {
		_ = json.NewEncoder(w).Encode(map[string]any{
			"issuer": i.url, "authorization_endpoint": i.url + "/authorize",
			"token_endpoint": i.url + "/token", "jwks_uri": i.url + "/jwks",
			"id_token_signing_alg_values_supported": []string{"RS256"},
		})
	})
	mux.HandleFunc("/jwks", func(w http.ResponseWriter, _ *http.Request) {
		_ = json.NewEncoder(w).Encode(map[string]any{"keys": []map[string]any{{
			"kty": "RSA", "alg": "RS256", "use": "sig", "kid": "k",
			"n": base64.RawURLEncoding.EncodeToString(key.N.Bytes()),
			"e": base64.RawURLEncoding.EncodeToString(big.NewInt(int64(key.E)).Bytes()),
		}}})
	})
	mux.HandleFunc("/token", func(w http.ResponseWriter, _ *http.Request) {
		tok := jwt.NewWithClaims(jwt.SigningMethodRS256, jwt.MapClaims{
			"iss": i.url, "aud": "app", "sub": "u-1", "nonce": i.nonce,
			"exp": time.Now().Add(time.Hour).Unix(), "iat": time.Now().Unix(),
			"groups": []string{"admins"},
		})
		tok.Header["kid"] = "k"
		signed, err := tok.SignedString(key)
		if err != nil {
			t.Errorf("sign: %v", err)
		}
		w.Header().Set("Content-Type", "application/json")
		_ = json.NewEncoder(w).Encode(map[string]any{"access_token": "at", "token_type": "Bearer", "id_token": signed})
	})
	srv := httptest.NewServer(mux)
	t.Cleanup(srv.Close)
	i.url = srv.URL
	return i
}

type callbackRig struct {
	t     *testing.T
	a     *neoapp.App
	g     *Gate
	idp   *fakeIDP
	store *memStore
}

func newCallbackRig(t *testing.T) *callbackRig {
	t.Helper()
	i := newFakeIDP(t)
	p, err := oidcauth.New(oidcauth.Config{
		Issuer: i.url, ClientID: "app", ClientSecret: "s",
		BaseURL: "https://app.test", OwnerGroup: "admins",
	})
	if err != nil {
		t.Fatal(err)
	}
	a := newTestApp(t)
	store := newMemStore()
	return &callbackRig{t: t, a: a, g: newGate(t, a, p, store), idp: i, store: store}
}

// login starts a handshake and returns the state and nonce it sent to the
// provider, and the handshake cookie it set.
func (r *callbackRig) login() (state, nonce string, cookie *http.Cookie) {
	r.t.Helper()
	resp := do(r.t, r.a.HTTP, httptest.NewRequest(http.MethodGet, r.g.LoginPath()+"?next=/after", nil))
	if resp.StatusCode != http.StatusFound {
		r.t.Fatalf("login: status = %d", resp.StatusCode)
	}
	to, err := url.Parse(resp.Header.Get("Location"))
	if err != nil {
		r.t.Fatal(err)
	}
	for _, c := range resp.Cookies() {
		if c.Name == r.g.stateCookieName(true) {
			cookie = c
		}
	}
	if cookie == nil {
		r.t.Fatalf("login set no %s cookie", r.g.stateCookieName(true))
	}
	return to.Query().Get("state"), to.Query().Get("nonce"), cookie
}

func (r *callbackRig) callback(query url.Values, cookies ...*http.Cookie) *http.Response {
	r.t.Helper()
	req := httptest.NewRequest(http.MethodGet, r.g.CallbackPath()+"?"+query.Encode(), nil)
	for _, c := range cookies {
		req.AddCookie(&http.Cookie{Name: c.Name, Value: c.Value})
	}
	return do(r.t, r.a.HTTP, req)
}

func (r *callbackRig) sessions() int {
	r.t.Helper()
	list, err := r.store.ListSessions(r.t.Context())
	if err != nil {
		r.t.Fatal(err)
	}
	return len(list)
}

// failureReason reads the reason the default failure handler answers with.
func failureReason(t *testing.T, resp *http.Response) string {
	t.Helper()
	var body struct{ Reason string }
	if resp.StatusCode != http.StatusUnauthorized || json.NewDecoder(resp.Body).Decode(&body) != nil {
		t.Fatalf("status = %d, want the 401 login failure", resp.StatusCode)
	}
	return body.Reason
}

func TestACompletedLoginIssuesAHostPrefixedSessionAndReturnsWhereItStarted(t *testing.T) {
	r := newCallbackRig(t)
	state, nonce, cookie := r.login()
	r.idp.nonce = nonce

	resp := r.callback(url.Values{"state": {state}, "code": {"c"}}, cookie)
	if resp.StatusCode != http.StatusFound || resp.Header.Get("Location") != "/after" {
		t.Fatalf("status = %d, Location = %q; want 302 to /after", resp.StatusCode, resp.Header.Get("Location"))
	}
	var sess *http.Cookie
	cleared := map[string]bool{}
	for _, c := range resp.Cookies() {
		switch {
		case c.Name == r.g.sessionCookieName(true):
			sess = c
		case c.Value == "" && c.MaxAge < 0:
			cleared[c.Name] = true
		}
	}
	if sess == nil || !sess.HttpOnly || !sess.Secure || sess.SameSite != http.SameSiteLaxMode {
		t.Errorf("session cookie = %+v, want __Host-, HttpOnly, Secure, SameSite=Lax", sess)
	}
	for _, name := range r.g.stateCookieNames() {
		if !cleared[name] {
			t.Errorf("handshake cookie %s was not cleared: it is single-use", name)
		}
	}
	if n := r.sessions(); n != 1 {
		t.Errorf("sessions stored = %d, want 1", n)
	}
}

// State is the login-CSRF check: a callback must carry the state of a handshake
// this browser started, in the cookie only this host could have set.
func TestACallbackThatDoesNotMatchItsHandshakeSignsNoOneIn(t *testing.T) {
	for name, tc := range map[string]struct {
		query  func(state string) url.Values
		cookie func(c *http.Cookie) []*http.Cookie
		want   Reason
	}{
		"another state": {
			query:  func(string) url.Values { return url.Values{"state": {"forged"}, "code": {"c"}} },
			cookie: func(c *http.Cookie) []*http.Cookie { return []*http.Cookie{c} },
			want:   ReasonExpired,
		},
		"no handshake cookie": {
			query:  func(s string) url.Values { return url.Values{"state": {s}, "code": {"c"}} },
			cookie: func(*http.Cookie) []*http.Cookie { return nil },
			want:   ReasonExpired,
		},
		// On HTTPS only the __Host- name is read: a plain one could be planted by
		// a sibling subdomain or over plain HTTP.
		"an unprefixed cookie on HTTPS": {
			query: func(s string) url.Values { return url.Values{"state": {s}, "code": {"c"}} },
			cookie: func(c *http.Cookie) []*http.Cookie {
				return []*http.Cookie{{Name: strings.TrimPrefix(c.Name, hostPrefix), Value: c.Value}}
			},
			want: ReasonExpired,
		},
		// A provider error is reported only for a handshake this browser started.
		"a provider error with another state": {
			query:  func(string) url.Values { return url.Values{"state": {"forged"}, "error": {"access_denied"}} },
			cookie: func(c *http.Cookie) []*http.Cookie { return []*http.Cookie{c} },
			want:   ReasonExpired,
		},
		"a denial with the right state": {
			query:  func(s string) url.Values { return url.Values{"state": {s}, "error": {"access_denied"}} },
			cookie: func(c *http.Cookie) []*http.Cookie { return []*http.Cookie{c} },
			want:   ReasonDenied,
		},
	} {
		t.Run(name, func(t *testing.T) {
			r := newCallbackRig(t)
			state, nonce, cookie := r.login()
			r.idp.nonce = nonce

			if got := failureReason(t, r.callback(tc.query(state), tc.cookie(cookie)...)); got != string(tc.want) {
				t.Errorf("reason = %q, want %q", got, tc.want)
			}
			if n := r.sessions(); n != 0 {
				t.Errorf("sessions stored = %d, want 0", n)
			}
		})
	}
}

// The nonce binds the ID token to this handshake: a token minted for another
// login, replayed through this callback, signs no one in.
func TestAnIDTokenForAnotherHandshakeSignsNoOneIn(t *testing.T) {
	r := newCallbackRig(t)
	state, _, cookie := r.login()
	r.idp.nonce = "a-nonce-from-another-login"

	if got := failureReason(t, r.callback(url.Values{"state": {state}, "code": {"c"}}, cookie)); got != string(ReasonToken) {
		t.Errorf("reason = %q, want %q", got, ReasonToken)
	}
	if n := r.sessions(); n != 0 {
		t.Errorf("sessions stored = %d, want 0", n)
	}
}
