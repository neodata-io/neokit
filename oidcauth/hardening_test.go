package oidcauth

import (
	"bytes"
	"errors"
	"fmt"
	"log/slog"
	"net/http"
	"strings"
	"testing"
)

// Case-insensitive means ASCII case: Unicode folding would make "adminſ" (long s)
// or a Kelvin sign a different group that still matches the owner group.
func TestOwnerGroupMatchFoldsASCIICaseOnly(t *testing.T) {
	p, err := New(Config{
		Issuer: "https://id.example.com", ClientID: "app", ClientSecret: "s",
		BaseURL: "https://app.example.com", OwnerGroup: "admins",
	})
	if err != nil {
		t.Fatal(err)
	}
	for group, want := range map[string]bool{
		"admins":  true,
		"ADMINS":  true,
		" Admins": true,
		"adminſ":  false, // U+017F folds to s under Unicode rules
		"ADMINſ":  false,
		"admin":   false,
	} {
		if got := p.IsOwner([]string{group}); got != want {
			t.Errorf("IsOwner(%q) = %v, want %v", group, got, want)
		}
	}

	k, err := New(Config{
		Issuer: "https://id.example.com", ClientID: "app", ClientSecret: "s",
		BaseURL: "https://app.example.com", OwnerGroup: "workers",
	})
	if err != nil {
		t.Fatal(err)
	}
	if k.IsOwner([]string{"wor\u212aers"}) { // Kelvin sign folds to k under Unicode rules
		t.Error("a Kelvin sign matched the owner group's k")
	}
}

// The secret is the caller's to read through Config(), but logging or printing
// the struct must not carry it.
func TestPrintingOrLoggingAConfigOmitsTheSecret(t *testing.T) {
	c := Config{
		Issuer: "https://id.example.com", ClientID: "app", ClientSecret: "hunter2-secret",
		BaseURL: "https://app.example.com",
	}
	p, err := New(c)
	if err != nil {
		t.Fatal(err)
	}
	if p.Config().ClientSecret != "hunter2-secret" {
		t.Error("Config() must still return the secret: callers need it")
	}
	var buf bytes.Buffer
	slog.New(slog.NewJSONHandler(&buf, nil)).Info("login", "config", p.Config())
	slog.New(slog.NewTextHandler(&buf, nil)).Info("login", "config", p.Config())
	for _, out := range []string{
		buf.String(),
		fmt.Sprintf("%v", p.Config()),
		fmt.Sprintf("%+v", p.Config()),
		fmt.Sprintf("%#v", p.Config()),
		fmt.Sprint(p.Config()),
	} {
		if strings.Contains(out, "hunter2-secret") {
			t.Errorf("output carries the client secret: %s", out)
		}
		if !strings.Contains(out, "app.example.com") {
			t.Errorf("output lost the non-secret fields: %s", out)
		}
	}
}

// DefaultScopes is a package variable: a caller that edits the scopes of one
// config must not change every later one.
func TestEditingANormalizedConfigsScopesLeavesTheDefaultAlone(t *testing.T) {
	var c Config
	c.Normalize()
	c.Scopes[0] = "changed"
	if DefaultScopes[0] != "openid" {
		t.Fatalf("DefaultScopes[0] = %q: editing one config changed the default", DefaultScopes[0])
	}

	p, err := New(Config{
		Issuer: "https://id.example.com", ClientID: "app", ClientSecret: "s",
		BaseURL: "https://app.example.com",
	})
	if err != nil {
		t.Fatal(err)
	}
	p.Config().Scopes[0] = "changed"
	if p.Config().Scopes[0] != "openid" {
		t.Error("editing the scopes Config() returned changed the provider's")
	}
}

// A sub is unique only per issuer, so the identity a handler gets names both.
func TestAnExchangedIdentityNamesItsIssuer(t *testing.T) {
	i := newIDP()
	p := newTestProvider(t, i)
	i.claims = goodClaims(i.url, "app", "n0nce")

	id, err := p.Exchange(t.Context(), "code", "n0nce", "verifier")
	if err != nil {
		t.Fatalf("Exchange: %v", err)
	}
	if id.Issuer != p.Issuer() {
		t.Errorf("Issuer = %q, want %q", id.Issuer, p.Issuer())
	}
}

// Each verification failure names its cause in a fixed sentence, and a key set
// that cannot be fetched is an availability problem, not a bad token. Nothing
// the provider sent reaches the error.
func TestVerificationFailuresNameTheirCauseWithoutTheBody(t *testing.T) {
	const marker = "UPSTREAM-BODY-MARKER"
	cases := []struct {
		name  string
		spoil func(i *idp)
		want  error
		says  string
	}{
		{"issuer", func(i *idp) { i.claims["iss"] = "https://other.example.com" }, ErrTokenInvalid, "another provider"},
		{"audience", func(i *idp) { i.claims["aud"] = "another-app" }, ErrTokenInvalid, "another client"},
		{"signature", func(i *idp) { i.signer = mustRSAKey() }, ErrTokenInvalid, "signature"},
		{"expiry", func(i *idp) { i.claims["exp"] = 1 }, ErrTokenInvalid, "expired"},
		{"key set unreachable", func(i *idp) {
			i.jwksFail = rejectWith(http.StatusBadGateway, marker)
		}, ErrDiscoveryFailed, "signing keys"},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			i := newIDP()
			p := newTestProvider(t, i)
			i.claims = goodClaims(i.url, "app", "n0nce")
			tc.spoil(i)
			_, err := p.Exchange(t.Context(), "code", "n0nce", "verifier")
			if !errors.Is(err, tc.want) {
				t.Fatalf("err = %v, want it to wrap %v", err, tc.want)
			}
			if !strings.Contains(err.Error(), tc.says) {
				t.Errorf("err = %q, want it to say %q", err, tc.says)
			}
			if strings.Contains(err.Error(), marker) || strings.Contains(err.Error(), "other.example.com") {
				t.Errorf("err = %q carries provider-supplied text", err)
			}
			if tc.want != ErrTokenInvalid && errors.Is(err, ErrTokenInvalid) {
				t.Errorf("err = %q blames the token for an unreachable key set", err)
			}
		})
	}
}
