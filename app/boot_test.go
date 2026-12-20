package app_test

import (
	"net/http"
	"strings"
	"testing"

	"github.com/gofiber/fiber/v3"

	"github.com/neodata-io/neokit/app"
	"github.com/neodata-io/neokit/config"
)

// An entry that names no host matches nothing, and the deployment that wrote it
// believes it is served; like a mistyped proxy, it fails at boot.
func TestAMalformedAllowedHostFailsAtBoot(t *testing.T) {
	for _, bad := range []string{"*.example.dev", "app.example.dev/", "https://"} {
		func() {
			defer func() {
				if r := recover(); r != nil {
					t.Errorf("ALLOWED_HOSTS entry %q panicked: %v", bad, r)
				}
			}()
			_, err := app.New(app.Options{
				Name: "testapp", Log: quiet(),
				Base: config.Base{AllowedHosts: []string{"app.example.dev", bad}},
			})
			if err == nil {
				t.Errorf("ALLOWED_HOSTS entry %q was accepted", bad)
			}
		}()
	}
}

// The two probes are answered above the chain; they carry the same headers as
// every other answer, the metrics refusal included.
func TestTheProbesCarryTheSecurityHeaders(t *testing.T) {
	open := newApp(t)
	closed := newAppWith(t, app.Options{Base: config.Base{MetricsToken: "s3cr3t"}})
	for _, tc := range []struct {
		a    *app.App
		path string
	}{{open, app.LivePath}, {open, app.MetricsPath}, {closed, app.MetricsPath}} {
		resp := request(t, tc.a, http.MethodGet, tc.path, nil)
		for _, name := range []string{"X-Content-Type-Options", "X-Frame-Options", "Referrer-Policy", "Content-Security-Policy"} {
			if resp.Header.Get(name) == "" {
				t.Errorf("GET %s (status %d): no %s", tc.path, resp.StatusCode, name)
			}
		}
	}
}

// An open /metrics on every interface is a traffic profile for anyone who can
// reach the port, so boot says so, as it does for an open API.
func TestAnOpenMetricsEndpointIsWarnedAboutAtBoot(t *testing.T) {
	for _, tc := range []struct {
		bind, token string
		warn        bool
	}{
		{"", "", true},
		{"0.0.0.0", "", true},
		{"192.168.1.10", "", true},
		{"127.0.0.1", "", false},
		{"[::1]", "", false},
		{"localhost", "", false},
		{"", "s3cr3t", false},
	} {
		_, logged := loggedApp(t, config.Base{BindAddr: tc.bind, MetricsToken: tc.token})
		if got := strings.Contains(logged.String(), "METRICS_TOKEN"); got != tc.warn {
			t.Errorf("BIND_ADDR %q, token %q: warned = %v, want %v", tc.bind, tc.token, got, tc.warn)
		}
	}
}

// CORS accepts a subdomain pattern; a frontend it lets through the preflight
// must not then be refused the write.
func TestACorsSubdomainPatternMayWrite(t *testing.T) {
	a := newAppWith(t, app.Options{Base: config.Base{CorsOrigins: []string{"https://*.example.com"}}})
	a.API.Post("/things", func(c fiber.Ctx) error { return c.SendStatus(fiber.StatusNoContent) })

	pre := request(t, a, http.MethodOptions, a.APIBase+"/things", map[string]string{
		"Origin": "https://app.example.com", "Access-Control-Request-Method": "POST",
	})
	if got := pre.Header.Get("Access-Control-Allow-Origin"); got != "https://app.example.com" {
		t.Fatalf("preflight Access-Control-Allow-Origin = %q, want the frontend", got)
	}
	resp := request(t, a, http.MethodPost, a.APIBase+"/things", map[string]string{
		"Sec-Fetch-Site": "same-site", "Origin": "https://app.example.com",
	})
	if resp.StatusCode != http.StatusNoContent {
		t.Errorf("status = %d, want 204", resp.StatusCode)
	}
}
