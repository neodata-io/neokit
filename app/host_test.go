package app_test

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"testing"
	"time"

	"github.com/gofiber/fiber/v3"

	"github.com/neodata-io/neokit/app"
	"github.com/neodata-io/neokit/config"
)

func requestHost(t *testing.T, a *app.App, path, host string) *http.Response {
	t.Helper()
	req := httptest.NewRequest(http.MethodGet, path, nil)
	req.Host = host
	resp, err := a.HTTP.Test(req, fiber.TestConfig{Timeout: 5 * time.Second})
	if err != nil {
		t.Fatalf("Test: %v", err)
	}
	return resp
}

func withHello(a *app.App) *app.App {
	a.API.Get("/hello", func(c fiber.Ctx) error { return c.SendString("hi") })
	return a
}

// DNS rebinding gets past the cross-origin guard, so a service that configured
// nothing must still refuse a name it cannot own — with the security headers on.
func TestARebindingNameIsRefusedByDefault(t *testing.T) {
	a := withHello(newAppWith(t, app.Options{}))
	resp := requestHost(t, a, a.APIBase+"/hello", "evil.attacker.com")
	defer func() { _ = resp.Body.Close() }()

	if resp.StatusCode != http.StatusForbidden {
		t.Fatalf("status = %d, want 403", resp.StatusCode)
	}
	var body struct{ Code string }
	_ = json.NewDecoder(resp.Body).Decode(&body)
	if body.Code != "host_not_allowed" {
		t.Errorf("code = %q, want host_not_allowed", body.Code)
	}
	if resp.Header.Get("X-Content-Type-Options") != "nosniff" {
		t.Error("the refusal left without the security headers")
	}
}

func TestALANAddressIsServedByDefault(t *testing.T) {
	a := withHello(newAppWith(t, app.Options{}))
	resp := requestHost(t, a, a.APIBase+"/hello", "192.168.1.10:8080")
	_ = resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		t.Errorf("status = %d, want 200", resp.StatusCode)
	}
}

func TestAllowedHostsAdmitsANamedDomain(t *testing.T) {
	a := withHello(newAppWith(t, app.Options{Base: config.Base{AllowedHosts: []string{"app.example.dev"}}}))
	resp := requestHost(t, a, a.APIBase+"/hello", "app.example.dev")
	_ = resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		t.Errorf("status = %d, want 200", resp.StatusCode)
	}
}

// A name saved at runtime, such as a base URL in the database, reaches the
// guard through the Security hook.
func TestTheSecurityHookAddsHostsFromElsewhere(t *testing.T) {
	a := withHello(newAppWith(t, app.Options{Security: func(s *app.Security) {
		s.Hosts.Dynamic = func(context.Context) []string { return []string{"https://saved.example.dev"} }
	}}))
	resp := requestHost(t, a, a.APIBase+"/hello", "saved.example.dev")
	_ = resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		t.Errorf("status = %d, want 200", resp.StatusCode)
	}
}

// An orchestrator may probe by any name; liveness must not depend on it.
func TestTheLivenessProbeAnswersWhateverTheHost(t *testing.T) {
	a := newAppWith(t, app.Options{})
	resp := requestHost(t, a, app.LivePath, "pod.cluster.example.dev")
	_ = resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		t.Errorf("status = %d, want 200", resp.StatusCode)
	}
}

// The scrape is mounted above the host guard, and a rebinding page is a direct
// peer with no forwarding header, so without a token the name is the only fence.
func TestARebindingNameCannotReadMetricsWithoutAToken(t *testing.T) {
	a := newAppWith(t, app.Options{})
	resp := requestHost(t, a, app.MetricsPath, "evil.attacker.com")
	_ = resp.Body.Close()
	if resp.StatusCode != http.StatusForbidden {
		t.Errorf("status = %d, want 403", resp.StatusCode)
	}
}

// A page cannot know the token, so with one a scraper may use any name.
func TestAMetricsTokenAdmitsAScrapeByAnyName(t *testing.T) {
	a := newAppWith(t, app.Options{Base: config.Base{MetricsToken: "s3cr3t"}})
	req := httptest.NewRequest(http.MethodGet, app.MetricsPath, nil)
	req.Host = "metrics.cluster.example.dev"
	req.Header.Set("Authorization", "Bearer s3cr3t")
	resp, err := a.HTTP.Test(req, fiber.TestConfig{Timeout: 5 * time.Second})
	if err != nil {
		t.Fatalf("Test: %v", err)
	}
	_ = resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		t.Errorf("status = %d, want 200", resp.StatusCode)
	}
}

// TRUSTED_PROXIES makes X-Forwarded-Host count, and a proxy may relay the
// client's own: it must not turn a rebinding name into localhost.
func TestAForwardedHostDoesNotAdmitARebindingName(t *testing.T) {
	// 0.0.0.0 is the peer address of Fiber's in-memory test connection.
	a := withHello(newAppWith(t, app.Options{Base: config.Base{TrustedProxies: []string{"0.0.0.0"}}}))
	req := httptest.NewRequest(http.MethodGet, a.APIBase+"/hello", nil)
	req.Host = "evil.attacker.com"
	req.Header.Set("X-Forwarded-Host", "localhost")
	resp, err := a.HTTP.Test(req, fiber.TestConfig{Timeout: 5 * time.Second})
	if err != nil {
		t.Fatalf("Test: %v", err)
	}
	_ = resp.Body.Close()
	if resp.StatusCode != http.StatusForbidden {
		t.Errorf("status = %d, want 403", resp.StatusCode)
	}
}
