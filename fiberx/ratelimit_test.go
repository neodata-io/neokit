package fiberx

import (
	"net/http"
	"net/http/httptest"
	"strconv"
	"testing"
	"time"

	"github.com/gofiber/fiber/v3"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// Behind a proxy the app has been told to trust, devices sharing the proxy's
// address are limited independently: Fiber derives c.IP() from the header that
// proxy wrote.
func TestRateLimiterSeparatesDevicesBehindATrustedProxy(t *testing.T) {
	app := fiber.New(fiber.Config{
		TrustProxy:         true,
		TrustProxyConfig:   fiber.TrustProxyConfig{Proxies: []string{"0.0.0.0"}}, // app.Test's peer
		ProxyHeader:        fiber.HeaderXForwardedFor,
		EnableIPValidation: true,
	})
	app.Get("/x", RateLimiter(2), func(c fiber.Ctx) error { return c.SendStatus(fiber.StatusOK) })

	get := func(xff string) int {
		req := httptest.NewRequest("GET", "/x", nil)
		req.Header.Set("X-Forwarded-For", xff)
		resp, err := app.Test(req)
		if err != nil {
			t.Fatalf("request from %s: %v", xff, err)
		}
		return resp.StatusCode
	}

	get("10.0.0.1")
	get("10.0.0.1")
	if got := get("10.0.0.1"); got != fiber.StatusTooManyRequests {
		t.Errorf("third request from the same device = %d, want 429", got)
	}
	if got := get("10.0.0.2"); got != fiber.StatusOK {
		t.Errorf("first request from a second device = %d, want 200", got)
	}
}

// With no proxy trusted, X-Forwarded-For is whatever the caller typed: rotating
// it must not buy a fresh budget.
func TestRateLimiterIgnoresAForwardedForNobodyVouchedFor(t *testing.T) {
	app := fiber.New()
	app.Get("/x", RateLimiter(2), func(c fiber.Ctx) error { return c.SendStatus(fiber.StatusOK) })

	get := func(xff string) int {
		req := httptest.NewRequest("GET", "/x", nil)
		req.Header.Set("X-Forwarded-For", xff)
		resp, err := app.Test(req)
		if err != nil {
			t.Fatalf("request with X-Forwarded-For=%s: %v", xff, err)
		}
		return resp.StatusCode
	}

	get("10.0.0.1")
	get("10.0.0.2")
	if got := get("10.0.0.3"); got != fiber.StatusTooManyRequests {
		t.Errorf("third request (rotating X-Forwarded-For) = %d, want 429", got)
	}
}

// An IPv6 client is handed a whole /64, so rotating the low bits must not buy
// a fresh budget; a different /64 is a different client.
func TestRateLimiterCountsAnIPv6ClientByIts64Prefix(t *testing.T) {
	app := fiber.New(fiber.Config{
		TrustProxy:         true,
		TrustProxyConfig:   fiber.TrustProxyConfig{Proxies: []string{"0.0.0.0"}}, // app.Test's peer
		ProxyHeader:        fiber.HeaderXForwardedFor,
		EnableIPValidation: true,
	})
	app.Get("/x", RateLimiter(2), func(c fiber.Ctx) error { return c.SendStatus(fiber.StatusOK) })

	get := func(xff string) int {
		req := httptest.NewRequest("GET", "/x", nil)
		req.Header.Set("X-Forwarded-For", xff)
		resp, err := app.Test(req)
		if err != nil {
			t.Fatalf("request from %s: %v", xff, err)
		}
		return resp.StatusCode
	}

	get("2001:db8:1:2::1")
	get("2001:db8:1:2::2")
	if got := get("2001:db8:1:2:ffff::3"); got != fiber.StatusTooManyRequests {
		t.Errorf("third request from the same /64 = %d, want 429", got)
	}
	if got := get("2001:db8:1:3::1"); got != fiber.StatusOK {
		t.Errorf("first request from another /64 = %d, want 200", got)
	}
}

// RateLimiterByPeer ignores X-Forwarded-For entirely, so a caller cannot buy a
// fresh budget just by rotating a header it fully controls. It exists for a
// route whose limit is a security boundary rather than a courtesy — see the
// type's doc comment for the canonical case (an OIDC callback).
func TestRateLimiterByPeerIgnoresAForgedForwardedFor(t *testing.T) {
	app := fiber.New()
	app.Get("/x", RateLimiterByPeer(2), func(c fiber.Ctx) error { return c.SendStatus(fiber.StatusOK) })

	get := func(xff string) int {
		req := httptest.NewRequest("GET", "/x", nil)
		req.Header.Set("X-Forwarded-For", xff)
		resp, err := app.Test(req)
		if err != nil {
			t.Fatalf("request with X-Forwarded-For=%s: %v", xff, err)
		}
		return resp.StatusCode
	}

	get("10.0.0.1")
	get("10.0.0.2") // a different claimed origin, same test peer
	if got := get("10.0.0.3"); got != fiber.StatusTooManyRequests {
		t.Errorf("third request (rotating X-Forwarded-For) = %d, want 429 — the limit is keyed on the peer, not the header", got)
	}
}

// RATE_LIMIT=0 read as "off" must not throttle every client to Fiber's default.
func TestANonPositiveRateLimitIsRefusedAtConstruction(t *testing.T) {
	assert.Panics(t, func() { RateLimiter(0) })
	assert.Panics(t, func() { RateLimiter(-1) })
}

// Fiber computes how long until the window resets; a constant 60 overstated it.
func TestARefusalCarriesTheTimeLeftInTheWindow(t *testing.T) {
	t.Parallel()
	app := fiber.New()
	app.Get("/x", RateLimiter(1), func(c fiber.Ctx) error { return c.SendStatus(fiber.StatusOK) })
	get := func() *http.Response {
		resp, err := app.Test(httptest.NewRequest(http.MethodGet, "/x", nil))
		require.NoError(t, err)
		return resp
	}
	require.Equal(t, fiber.StatusOK, get().StatusCode)
	time.Sleep(2100 * time.Millisecond) // Fiber's clock ticks once a second

	resp := get()
	require.Equal(t, fiber.StatusTooManyRequests, resp.StatusCode)
	left, err := strconv.Atoi(resp.Header.Get("Retry-After"))
	require.NoError(t, err)
	assert.Less(t, left, 60)
	assert.Positive(t, left)
}
