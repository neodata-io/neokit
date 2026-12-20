package fiberx

import (
	"context"
	"fmt"
	"log/slog"
	"net"
	"net/netip"
	"net/url"
	"strings"
	"sync"
	"time"
	"unicode"

	"github.com/gofiber/fiber/v3"
)

// ErrHostNotAllowed answers a request for a host name the service does not
// answer to. Its own code, so a refused address is told apart from a refused user.
var ErrHostNotAllowed = &APIError{
	Status: fiber.StatusForbidden, Code: "host_not_allowed",
	Message: "this address is not one this service answers to",
}

// HostGuardOptions configures [HostGuard]. The zero value allows only names no
// stranger can own.
type HostGuardOptions struct {
	// Allowed adds names: an exact host, ".example.com" for a domain and every
	// name under it, a URL (its host is used), or "*" to switch the check off.
	// Anything else, such as "*.example.com", panics in [HostGuard].
	Allowed []string

	// Dynamic returns more hosts or URLs to allow, for names that live in a
	// database such as a saved base URL. It is cached for 10 seconds, and re-read
	// at most once a second while a name misses. A read still running when its
	// context ends is discarded, keeping the last answer. Nil means none.
	Dynamic func(context.Context) []string

	// Log receives one warning per refused name an hour. Nil means slog.Default().
	Log *slog.Logger
}

// HostGuard refuses a request whose Host is not a name the service owns, with
// 403 [ErrHostNotAllowed].
//
// It is the defence against DNS rebinding, which [CrossOriginGuard] cannot see:
// a page that points its own name at the service's address is same-origin to the
// browser, so it may write and read every answer. Host still carries its name.
// Allowed without configuration: IP literals, localhost, single-label names, and
// names under suffixes no one can register publicly (.lan, .local, .home.arpa,
// .internal, .ts.net, the RFC 6761 test names, …).
//
// The host judged is [fiber.Ctx.Host], so X-Forwarded-Host counts only from a
// proxy in TRUSTED_PROXIES. The Host header and every X-Forwarded-Host element
// must pass as well: a proxy may relay or append to the client's own value.
func HostGuard(o HostGuardOptions) fiber.Handler {
	return newHostGuard(o, time.Now).handler()
}

const (
	hostCacheTTL    = 10 * time.Second // how long Dynamic's answer is trusted
	hostMissRefresh = time.Second      // the soonest a miss may re-read Dynamic
	hostReadTimeout = 2 * time.Second  // how long one read of Dynamic may take
	maxWarnedHosts  = 64               // bounds the refused names logged per window
	hostWarnWindow  = time.Hour        // how often the logged names are forgotten
)

// privateSuffixes are names nobody can point at an address of their choosing:
// RFC 6761/6762/8375 special-use names, ICANN's .internal, router pseudo-TLDs,
// and Tailscale's MagicDNS, whose records only Tailscale publishes.
var privateSuffixes = []string{
	"local", "lan", "home.arpa", "internal", "home", "localdomain",
	"intranet", "corp", "private", "ts.net",
	"test", "example", "invalid", "example.com", "example.net", "example.org",
}

type hostGuard struct {
	off      bool
	exact    map[string]bool
	suffixes []string // each with its leading dot
	dynamic  func(context.Context) []string
	log      *slog.Logger
	now      func() time.Time

	mu          sync.Mutex // guards cached, readAt and reading
	cached      map[string]bool
	readAt      time.Time
	reading     chan struct{} // closed when the read in flight ends; nil if none
	readTimeout time.Duration

	warnMu    sync.Mutex
	warned    map[string]bool
	warnSince time.Time // when warned was last emptied
}

func newHostGuard(o HostGuardOptions, now func() time.Time) *hostGuard {
	g := &hostGuard{
		exact: map[string]bool{}, dynamic: o.Dynamic,
		log: o.Log, now: now, warned: map[string]bool{}, warnSince: now(), readTimeout: hostReadTimeout,
	}
	if g.log == nil {
		g.log = slog.Default()
	}
	for _, entry := range o.Allowed {
		entry = strings.TrimSpace(entry)
		switch {
		case entry == "":
		case entry == "*":
			g.off = true
		case strings.HasPrefix(entry, "."):
			s := normalizeHost(entry[1:])
			if !validHost(s) {
				panic(fmt.Sprintf("fiberx: HostGuardOptions.Allowed entry %q is not a host, a .domain, a URL or *", entry))
			}
			g.suffixes = append(g.suffixes, "."+s)
		default:
			h := hostOfEntry(entry)
			if !validHost(h) {
				panic(fmt.Sprintf("fiberx: HostGuardOptions.Allowed entry %q is not a host, a .domain, a URL or *", entry))
			}
			g.exact[h] = true
		}
	}
	return g
}

func (g *hostGuard) handler() fiber.Handler {
	if g.off {
		return func(c fiber.Ctx) error { return c.Next() }
	}
	return func(c fiber.Ctx) error {
		raw := c.Host()
		if raw != "" && !g.allowed(c.Context(), raw) {
			from := "Host"
			if c.IsProxyTrusted() && len(c.Request().Header.Peek(fiber.HeaderXForwardedHost)) > 0 {
				from = fiber.HeaderXForwardedHost
			}
			return g.refuse(raw, from)
		}
		// Behind a trusted proxy c.Host() is X-Forwarded-Host, which a proxy may
		// relay as the client wrote it, so the Host beside it is judged too.
		if own := c.Request().URI().Host(); len(own) > 0 && string(own) != raw && !g.allowed(c.Context(), string(own)) {
			return g.refuse(string(own), "Host")
		}
		// A proxy that appends puts the client's value first and its own after,
		// and c.Host() reads only the first, so every forwarded name must pass.
		if c.IsProxyTrusted() {
			for _, line := range c.Request().Header.PeekAll(fiber.HeaderXForwardedHost) {
				for name := range strings.SplitSeq(string(line), ",") {
					if name = strings.TrimSpace(name); name != "" && !g.allowed(c.Context(), name) {
						return g.refuse(name, fiber.HeaderXForwardedHost)
					}
				}
			}
		}
		return c.Next()
	}
}

func (g *hostGuard) refuse(raw, header string) error {
	g.warnOnce(normalizeHost(raw), header)
	return ErrHostNotAllowed
}

// allowed reports whether raw, a Host as the request carried it, may be served.
func (g *hostGuard) allowed(ctx context.Context, raw string) bool {
	host := normalizeHost(raw)
	if host == "" {
		return false
	}
	if privateHost(host) || g.exact[host] {
		return true
	}
	for _, s := range g.suffixes {
		if host == s[1:] || strings.HasSuffix(host, s) {
			return true
		}
	}
	return g.fromDynamic(ctx, host)
}

// fromDynamic checks Dynamic's hosts, re-reading them when the cache has aged
// out, or sooner when this host is not in it.
func (g *hostGuard) fromDynamic(ctx context.Context, host string) bool {
	if g.dynamic == nil {
		return false
	}
	g.mu.Lock()
	age := g.now().Sub(g.readAt)
	known := g.cached[host]
	if g.cached != nil && age < hostCacheTTL && (known || age < hostMissRefresh) {
		g.mu.Unlock()
		return known
	}
	// One read at a time. A name already known is answered from the cache
	// meanwhile; only a miss waits, since only the read can say it was just added.
	if done := g.reading; done != nil {
		g.mu.Unlock()
		if known {
			return true
		}
		select {
		case <-done:
		case <-ctx.Done():
			return false
		}
		g.mu.Lock()
		defer g.mu.Unlock()
		return g.cached[host]
	}
	g.reading = make(chan struct{})
	g.mu.Unlock()
	return g.read(ctx, host)
}

// read re-reads Dynamic under a deadline and reports whether host is allowed.
// A read cut short by its context keeps the last answer, as a panic does; a
// panic still releases the requests waiting on it.
func (g *hostGuard) read(ctx context.Context, host string) (allowed bool) {
	var found map[string]bool
	finished := false
	defer func() {
		g.mu.Lock()
		if finished {
			if found != nil {
				g.cached = found
			}
			g.readAt = g.now()
		}
		allowed = g.cached[host]
		close(g.reading)
		g.reading = nil
		g.mu.Unlock()
	}()
	ctx, cancel := context.WithTimeout(ctx, g.readTimeout)
	defer cancel()
	hosts := g.dynamic(ctx)
	if ctx.Err() == nil {
		found = map[string]bool{}
		for _, u := range hosts {
			if h := hostOfEntry(u); h != "" {
				found[h] = true
			}
		}
	}
	finished = true
	return false
}

// warnOnce names a refused host the first time it is seen in a window, with the
// way to allow it: someone whose own address is refused needs that line.
func (g *hostGuard) warnOnce(host, header string) {
	host = strings.Clone(host[:min(len(host), 253)]) // Host aliases a pooled buffer
	g.warnMu.Lock()
	// Forgotten every window, so a burst of junk names cannot silence it for good.
	if now := g.now(); now.Sub(g.warnSince) >= hostWarnWindow {
		clear(g.warned)
		g.warnSince = now
	}
	if g.warned[host] || len(g.warned) >= maxWarnedHosts {
		g.warnMu.Unlock()
		return
	}
	g.warned[host] = true
	g.warnMu.Unlock()
	g.log.Warn("refused a request for a host name this service does not answer to. "+
		"If you reach the service by this name, add it to ALLOWED_HOSTS "+
		"(comma-separated; \".example.com\" allows a domain and its subdomains). "+
		"Otherwise a web page tried to reach the service under its own name (DNS rebinding).",
		"host", host, "header", header)
}

// normalizeHost lowercases a host and strips its port, IPv6 brackets and one
// trailing dot. It returns "" for something that is not a host.
func normalizeHost(raw string) string {
	h := strings.TrimSpace(raw)
	if host, _, err := net.SplitHostPort(h); err == nil {
		h = host
	} else if strings.HasPrefix(h, "[") && strings.HasSuffix(h, "]") {
		h = h[1 : len(h)-1]
	}
	h = strings.TrimSuffix(strings.ToLower(h), ".")
	// An empty label ("a..b", ".a", "a..") is not a name.
	if h == "" || strings.ContainsAny(h, "/\\@[]") || strings.IndexFunc(h, notHostRune) >= 0 ||
		strings.Contains(h, "..") || strings.HasPrefix(h, ".") || strings.HasSuffix(h, ".") {
		return ""
	}
	if strings.Contains(h, ":") { // only an IPv6 address may carry one here
		if _, err := netip.ParseAddr(h); err != nil {
			return ""
		}
	}
	return h
}

// validHost reports whether a normalized host is an IP address or a name of
// DNS labels, the only things a Host header can match.
func validHost(h string) bool {
	if h == "" {
		return false
	}
	if _, err := netip.ParseAddr(h); err == nil {
		return true
	}
	for _, r := range h {
		if (r < 'a' || r > 'z') && (r < '0' || r > '9') && r != '-' && r != '_' && r != '.' {
			return false
		}
	}
	return true
}

// notHostRune is whitespace or a control character, which no host contains.
func notHostRune(r rune) bool { return r <= ' ' || r == 0x7f || unicode.IsSpace(r) }

// hostOfEntry is the host an Allowed entry or a Dynamic URL names.
func hostOfEntry(entry string) string {
	if strings.Contains(entry, "://") {
		u, err := url.Parse(strings.TrimSpace(entry))
		if err != nil {
			return ""
		}
		return normalizeHost(u.Host)
	}
	return normalizeHost(entry)
}

// privateHost reports whether a normalized host is one no stranger can own.
func privateHost(host string) bool {
	if _, err := netip.ParseAddr(host); err == nil {
		return true
	}
	if host == "localhost" || strings.HasSuffix(host, ".localhost") || !strings.Contains(host, ".") {
		return true
	}
	for _, s := range privateSuffixes {
		if host == s || strings.HasSuffix(host, "."+s) {
			return true
		}
	}
	return false
}
