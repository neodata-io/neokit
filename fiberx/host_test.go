package fiberx

import (
	"context"
	"io"
	"log/slog"
	"net/http/httptest"
	"strconv"
	"sync/atomic"
	"testing"
	"time"

	"github.com/gofiber/fiber/v3"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

func hostStatus(t *testing.T, h fiber.Handler, host string) int {
	t.Helper()
	app := fiber.New(fiber.Config{ErrorHandler: NewErrors(nil).Render})
	app.Use(h)
	app.Get("/", func(c fiber.Ctx) error { return c.SendStatus(fiber.StatusNoContent) })
	req := httptest.NewRequest(fiber.MethodGet, "/", nil)
	req.Host = host
	resp, err := app.Test(req)
	require.NoError(t, err)
	return resp.StatusCode
}

// forwardedStatus is hostStatus behind a trusted proxy that relays X-Forwarded-Host,
// one header line per element of forwarded.
func forwardedStatus(t *testing.T, h fiber.Handler, host string, forwarded ...string) int {
	t.Helper()
	app := fiber.New(fiber.Config{
		ErrorHandler: NewErrors(nil).Render,
		TrustProxy:   true,
		// 0.0.0.0 is the peer address of Fiber's in-memory test connection.
		TrustProxyConfig: fiber.TrustProxyConfig{Proxies: []string{"0.0.0.0"}},
	})
	app.Use(h)
	app.Get("/", func(c fiber.Ctx) error { return c.SendStatus(fiber.StatusNoContent) })
	req := httptest.NewRequest(fiber.MethodGet, "/", nil)
	req.Host = host
	for _, f := range forwarded {
		req.Header.Add(fiber.HeaderXForwardedHost, f)
	}
	resp, err := app.Test(req)
	require.NoError(t, err)
	return resp.StatusCode
}

func quietGuard(o HostGuardOptions) fiber.Handler {
	o.Log = slog.New(slog.NewTextHandler(io.Discard, nil))
	return HostGuard(o)
}

// DNS rebinding: a page on a name its owner controls points that name at the
// service. The browser calls it same-origin; only Host still says whose it is.
func TestARebindingNameIsRefused(t *testing.T) {
	for _, host := range []string{"evil.attacker.com", "evil.attacker.com:8080", "EVIL.attacker.com."} {
		assert.Equal(t, fiber.StatusForbidden, hostStatus(t, quietGuard(HostGuardOptions{}), host), host)
	}
}

// A proxy relays the client's own X-Forwarded-Host unless told to overwrite it
// (nginx does not), so that header must not vouch for the Host beside it.
func TestAForwardedHostDoesNotVouchForTheHostTheConnectionCarried(t *testing.T) {
	g := quietGuard(HostGuardOptions{Allowed: []string{"app.example.dev"}})
	for _, tc := range []struct {
		host, forwarded string
		want            int
	}{
		{"evil.attacker.com", "localhost", fiber.StatusForbidden},
		{"evil.attacker.com", "app.example.dev", fiber.StatusForbidden},
		{"10.0.0.5:8080", "evil.attacker.com", fiber.StatusForbidden},
		// What an honest proxy sends: the upstream's address, or the public name twice.
		{"10.0.0.5:8080", "app.example.dev", fiber.StatusNoContent},
		{"app.example.dev", "app.example.dev", fiber.StatusNoContent},
	} {
		assert.Equal(t, tc.want, forwardedStatus(t, g, tc.host, tc.forwarded), "Host %s, forwarded %s", tc.host, tc.forwarded)
	}
}

// A proxy that appends (Apache's default) puts the client's own value first and
// the real name after it; Fiber reads only the first, so every element is judged.
func TestEveryNameAnAppendingProxyForwardedMustPass(t *testing.T) {
	g := quietGuard(HostGuardOptions{Allowed: []string{"app.example.dev"}})
	for _, tc := range []struct {
		forwarded []string
		want      int
	}{
		{[]string{"localhost, evil.attacker.com"}, fiber.StatusForbidden},
		{[]string{"localhost,evil.attacker.com"}, fiber.StatusForbidden},
		{[]string{"localhost", "evil.attacker.com"}, fiber.StatusForbidden},
		{[]string{"app.example.dev", "evil.attacker.com"}, fiber.StatusForbidden},
		{[]string{"app.example.dev, app.example.dev"}, fiber.StatusNoContent},
		{[]string{"app.example.dev", "10.0.0.5:8080"}, fiber.StatusNoContent},
	} {
		assert.Equal(t, tc.want, forwardedStatus(t, g, "backend:8080", tc.forwarded...), "forwarded %q", tc.forwarded)
	}
}

func TestNamesNoStrangerCanOwnPassUnconfigured(t *testing.T) {
	for _, host := range []string{
		"192.168.1.10", "192.168.1.10:8080", "[::1]:8080", "[fe80::1]",
		"localhost", "localhost:3000", "app.localhost", "neogate", "neogate:8080",
		"nas.lan", "nas.local", "nas.home.arpa", "svc.internal", "box.tail1234.ts.net",
		"example.com", "app.test",
	} {
		assert.Equal(t, fiber.StatusNoContent, hostStatus(t, quietGuard(HostGuardOptions{}), host), host)
	}
}

func TestAllowedNamesAnExactHostADomainOrAURL(t *testing.T) {
	g := quietGuard(HostGuardOptions{Allowed: []string{"app.example.dev", ".corp.dev", "https://Home.Example.io:8443/path"}})
	for host, want := range map[string]int{
		"app.example.dev":   fiber.StatusNoContent,
		"other.example.dev": fiber.StatusForbidden,
		"corp.dev":          fiber.StatusNoContent,
		"a.b.corp.dev":      fiber.StatusNoContent,
		"notcorp.dev":       fiber.StatusForbidden,
		"home.example.io":   fiber.StatusNoContent,
	} {
		assert.Equal(t, want, hostStatus(t, g, host), host)
	}
}

func TestAStarSwitchesTheGuardOff(t *testing.T) {
	assert.Equal(t, fiber.StatusNoContent, hostStatus(t, quietGuard(HostGuardOptions{Allowed: []string{"*"}}), "anything.example.dev"))
}

// A base URL saved a moment ago works on the next request, and a stream of
// refused names costs at most one read of the source a second.
func TestDynamicHostsAreCachedAndReReadOnAMiss(t *testing.T) {
	var reads atomic.Int32
	saved := []string{"https://first.example.dev"}
	now := time.Unix(0, 0)
	g := newHostGuard(HostGuardOptions{Dynamic: func(context.Context) []string {
		reads.Add(1)
		return saved
	}}, func() time.Time { return now })
	ctx := context.Background()

	assert.True(t, g.allowed(ctx, "first.example.dev"))
	assert.True(t, g.allowed(ctx, "first.example.dev"))
	assert.Equal(t, int32(1), reads.Load(), "a hit within the TTL reads nothing")

	saved = []string{"https://first.example.dev", "https://second.example.dev"}
	assert.False(t, g.allowed(ctx, "second.example.dev"), "a miss within a second does not re-read")
	now = now.Add(hostMissRefresh)
	assert.True(t, g.allowed(ctx, "second.example.dev"), "a miss after a second re-reads")
	assert.Equal(t, int32(2), reads.Load())
}

// A name already allowed must not wait while another request's miss re-reads a
// slow Dynamic: junk Host headers would otherwise stall every real request.
func TestAnAllowedNameDoesNotWaitOnAnotherNamesReRead(t *testing.T) {
	release := make(chan struct{})
	var reads atomic.Int32
	var now atomic.Int64
	g := newHostGuard(HostGuardOptions{Dynamic: func(context.Context) []string {
		if reads.Add(1) > 1 {
			<-release
		}
		return []string{"https://app.example.dev"}
	}}, func() time.Time { return time.Unix(now.Load(), 0) })
	ctx := context.Background()
	require.True(t, g.allowed(ctx, "app.example.dev"))

	now.Add(int64(hostMissRefresh / time.Second))
	go g.allowed(ctx, "junk.attacker.net") // a miss: re-reads, and blocks
	defer close(release)
	require.Eventually(t, func() bool { return reads.Load() == 2 }, time.Second, time.Millisecond)

	got := make(chan bool, 1)
	go func() { got <- g.allowed(ctx, "app.example.dev") }()
	select {
	case ok := <-got:
		assert.True(t, ok)
	case <-time.After(500 * time.Millisecond):
		t.Error("a cached name waited on another name's re-read")
	}
}

// A Dynamic that hangs is given a deadline, so the request re-reading it ends.
func TestAHangingDynamicIsCutOffAtItsDeadline(t *testing.T) {
	g := newHostGuard(HostGuardOptions{Dynamic: func(ctx context.Context) []string {
		<-ctx.Done()
		return nil
	}}, time.Now)
	g.readTimeout = 50 * time.Millisecond

	start := time.Now()
	assert.False(t, g.allowed(context.Background(), "app.example.dev"))
	assert.Less(t, time.Since(start), time.Second)
}

// The Host header is untrusted input; normalizing must settle in one step and
// never let through what could not be a host.
func FuzzNormalizeHost(f *testing.F) {
	for _, s := range []string{"Example.COM.", "[::1]:80", "a@b", "host:port:x", " x ", "[", "a/b"} {
		f.Add(s)
	}
	f.Fuzz(func(t *testing.T, raw string) {
		h := normalizeHost(raw)
		if normalizeHost(h) != h {
			t.Fatalf("normalizeHost(%q) = %q, but normalizing that gives %q", raw, h, normalizeHost(h))
		}
		for _, bad := range "/\\@ \t[]" {
			assert.NotContains(t, h, string(bad))
		}
	})
}

// The refusal warnings are bounded, but a burst of junk names must not silence
// them for good: the operator who adds a domain later needs that line.
func TestTheRefusalWarningsResumeAfterAQuietSpell(t *testing.T) {
	var logged lockedBuffer
	var now atomic.Int64
	g := newHostGuard(HostGuardOptions{Log: slog.New(slog.NewJSONHandler(&logged, nil))},
		func() time.Time { return time.Unix(now.Load(), 0) })
	for i := range 200 {
		g.warnOnce("junk"+strconv.Itoa(i)+".attacker.net", "Host")
	}
	g.warnOnce("app.example.dev", "Host")
	require.NotContains(t, logged.String(), "app.example.dev")

	now.Add(int64(hostWarnWindow / time.Second))
	g.warnOnce("app.example.dev", "Host")
	assert.Contains(t, logged.String(), "app.example.dev")
}

// The warning says which header carried the refused name: behind a proxy the
// fix for one is not the fix for the other.
func TestTheRefusalWarningNamesTheHeaderThatCarriedIt(t *testing.T) {
	for _, tc := range []struct {
		host      string
		forwarded []string
		want      string
	}{
		{"evil.attacker.com", nil, `"header":"Host"`},
		{"10.0.0.5:8080", []string{"evil.attacker.com"}, `"header":"X-Forwarded-Host"`},
		{"10.0.0.5:8080", []string{"app.example.dev, evil.attacker.com"}, `"header":"X-Forwarded-Host"`},
		{"evil.attacker.com", []string{"app.example.dev"}, `"header":"Host"`},
	} {
		var logged lockedBuffer
		g := HostGuard(HostGuardOptions{Allowed: []string{"app.example.dev"}, Log: slog.New(slog.NewJSONHandler(&logged, nil))})
		require.Equal(t, fiber.StatusForbidden, forwardedStatus(t, g, tc.host, tc.forwarded...))
		assert.Contains(t, logged.String(), tc.want, "Host %s, forwarded %q", tc.host, tc.forwarded)
	}
}

// An entry that names no host would never match anything; the deployment that
// wrote it believes it is served, so it is refused when the guard is built.
func TestAnAllowedEntryThatIsNoHostIsRefused(t *testing.T) {
	for _, bad := range []string{"*.example.dev", "app.example.dev/", "https://", "app example.dev", "app..example.dev", ".", "https://*.example.dev"} {
		assert.Panics(t, func() { HostGuard(HostGuardOptions{Allowed: []string{bad}}) }, bad)
	}
	for _, good := range []string{"app.example.dev", ".example.dev", "https://app.example.dev/base", "*", "", " app.example.dev ", "[::1]", "10.0.0.1:8080", "my_host.lan"} {
		assert.NotPanics(t, func() { HostGuard(HostGuardOptions{Allowed: []string{good}}) }, good)
	}
}

// A read of Dynamic that ran out of time is no answer: the names it allowed a
// moment ago stay allowed.
func TestAnUnfinishedDynamicReadKeepsTheLastGoodSet(t *testing.T) {
	var reads atomic.Int32
	var now atomic.Int64
	g := newHostGuard(HostGuardOptions{Dynamic: func(ctx context.Context) []string {
		if reads.Add(1) > 1 {
			<-ctx.Done()
			return nil
		}
		return []string{"https://app.example.dev"}
	}}, func() time.Time { return time.Unix(now.Load(), 0) })
	g.readTimeout = 20 * time.Millisecond
	ctx := context.Background()
	require.True(t, g.allowed(ctx, "app.example.dev"))

	now.Add(int64(hostCacheTTL / time.Second))
	assert.True(t, g.allowed(ctx, "app.example.dev"), "the read that timed out")
	assert.True(t, g.allowed(ctx, "app.example.dev"), "the request after it")
	assert.Equal(t, int32(2), reads.Load(), "a timed-out read backs off like a finished one")
}
