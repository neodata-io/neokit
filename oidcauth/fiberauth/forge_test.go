package fiberauth_test

import (
	"io"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"testing"
	"time"

	"github.com/gofiber/fiber/v3"

	neoapp "github.com/neodata-io/neokit/app"
	"github.com/neodata-io/neokit/config"
	"github.com/neodata-io/neokit/oidcauth"
	"github.com/neodata-io/neokit/oidcauth/fiberauth"
)

// Another package writing the gate's old string keys must not stand in for the
// middleware: an identity or a token marker comes only from this package.
func TestAStringLocalsKeyCannotForgeAnIdentity(t *testing.T) {
	p, err := oidcauth.New(oidcauth.Config{
		Issuer: "https://id.example.com", ClientID: "app", ClientSecret: "s",
		BaseURL: "http://app.test", OwnerGroup: "admins",
	})
	if err != nil {
		t.Fatal(err)
	}
	a, err := neoapp.New(neoapp.Options{
		Name: "forge", Base: config.Base{LogLevel: "error", LogFormat: "json"},
		Log: slog.New(slog.NewTextHandler(io.Discard, nil)),
	})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = a.Close() })
	g := fiberauth.New(a, fiberauth.Options{Provider: func() *oidcauth.Provider { return p }, RateLimit: -1})

	a.HTTP.Use(func(c fiber.Ctx) error {
		c.Locals("neokit_oidc_identity", &oidcauth.Identity{Subject: "x", Owner: true})
		c.Locals("neokit_api_token_id", "forged")
		return c.Next()
	})
	a.HTTP.Get("/admin", g.RequireOwner(), func(c fiber.Ctx) error { return c.SendString("admin") })
	a.HTTP.Get("/via", func(c fiber.Ctx) error {
		if fiberauth.ViaAPIToken(c) {
			return c.SendString("token")
		}
		return c.SendString("none")
	})

	resp, err := a.HTTP.Test(httptest.NewRequest(http.MethodGet, "/admin", nil), fiber.TestConfig{Timeout: 5 * time.Second})
	if err != nil {
		t.Fatal(err)
	}
	if resp.StatusCode != http.StatusUnauthorized {
		t.Errorf("forged identity: status = %d, want 401", resp.StatusCode)
	}
	resp, err = a.HTTP.Test(httptest.NewRequest(http.MethodGet, "/via", nil), fiber.TestConfig{Timeout: 5 * time.Second})
	if err != nil {
		t.Fatal(err)
	}
	if body, _ := io.ReadAll(resp.Body); string(body) != "none" {
		t.Errorf("forged token marker: ViaAPIToken said %q, want none", body)
	}
}
