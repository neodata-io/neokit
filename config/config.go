// Package config holds the environment settings every service has, and the one
// call that parses them.
//
// It is deliberately only the *generic* half. An application embeds [Base] and
// adds its own fields, so there is one struct, one parse, and one error path —
// rather than a neokit config and an application config that can disagree about
// which file was loaded.
package config

import (
	"errors"
	"fmt"
	"io/fs"
	"strings"

	"github.com/caarlos0/env/v11"
	"github.com/joho/godotenv"
)

// Base is the settings that are the same in every service.
//
// DatabasePath is carried as a value only: app.New opens no database. Which
// store an application uses, if any, is its own decision; the root neokit
// package's App.Database is the one place that opens it, when called.
type Base struct {
	// Port is the application listener's port.
	Port int `env:"PORT" envDefault:"8080"`

	// BindAddr is the interface to listen on. Empty binds all IPv4 interfaces;
	// set it to "127.0.0.1" to keep an unauthenticated API on loopback behind a
	// reverse proxy that adds auth.
	BindAddr string `env:"BIND_ADDR"`

	// LogLevel is debug|info|warn|error.
	LogLevel string `env:"LOG_LEVEL" envDefault:"info"`

	// LogFormat selects the slog handler: "auto" (colored console on a TTY, JSON
	// when redirected), or "text"/"json" to force one.
	LogFormat string `env:"LOG_FORMAT" envDefault:"auto"`

	// CorsOrigins is the browser origins allowed to call the API and to write
	// past the cross-origin guard. None by default: a dev frontend on another
	// port sets CORS_ORIGINS=http://localhost:3000 itself.
	CorsOrigins []string `env:"CORS_ORIGINS" envSeparator:","`

	// AllowedHosts is the host names this service answers to beyond those no
	// stranger can own (IP addresses, localhost, single labels, .lan, .local, …),
	// comma-separated: "app.example.com", ".example.com" for a domain and its
	// subdomains, a URL, or "*" to answer to any name. Any other name gets 403,
	// which is what stops DNS rebinding; any other entry fails at boot. See
	// fiberx.HostGuard.
	AllowedHosts []string `env:"ALLOWED_HOSTS" envSeparator:","`

	// TrustedProxies is the addresses or CIDR ranges of the reverse proxies in
	// front of this service, comma-separated: "10.0.0.2" or "172.16.0.0/12".
	//
	// Empty means no proxy is believed, which is the only safe default: the client
	// address is then the connection's own peer, so behind a proxy every caller
	// looks like the proxy. Name the proxy here and three things become true at
	// once — the client address is read from X-Forwarded-For, walking past the
	// proxies named and no further, so a caller cannot choose its own; the scheme
	// is read from X-Forwarded-Proto, which is what Secure cookies and HSTS key
	// off; and both headers are ignored from every other peer.
	//
	// An entry that is not an address or a range fails at boot. A list that
	// silently trusted nobody would leave rate limits keyed on the proxy, and one
	// that silently trusted everybody would hand the client address to the client.
	TrustedProxies []string `env:"TRUSTED_PROXIES" envSeparator:","`

	// MetricsToken requires `Authorization: Bearer <token>` on the Prometheus
	// endpoint, which the app builder always serves at /metrics.
	//
	// There is deliberately no switch to turn that endpoint off. A service that
	// cannot be scraped by the Prometheus already running next to it is one nobody
	// graphs, and the exposure a switch would be protecting you from is what this
	// token closes properly. What the endpoint publishes is route templates,
	// counts, latencies and Go runtime stats — no request contents, no
	// configuration.
	//
	// Empty serves it only to a direct peer asking by a name the host guard
	// allows (ALLOWED_HOSTS): a request from a TRUSTED_PROXIES proxy or carrying a
	// forwarding header gets 403. A proxy that adds no such header looks direct,
	// so set it behind one, and wherever the port is reachable from anywhere you
	// would not hand a traffic profile to; Prometheus sends it with
	// `authorization:`. Empty with BindAddr off loopback logs a warning at boot.
	MetricsToken string `env:"METRICS_TOKEN"`

	// DatabasePath is passed through to whatever store the application opens.
	DatabasePath string `env:"DATABASE_PATH"`
}

// Load parses T from the environment. T is normally a struct embedding [Base].
//
// Name dotenv files (usually ".env") to fill gaps from them first; variables
// already set always win and a missing file is skipped. Nothing is read unless
// you ask, so a stray .env in a container image cannot change settings.
func Load[T any](dotenv ...string) (T, error) {
	for _, f := range dotenv {
		err := godotenv.Load(f)
		var pathErr *fs.PathError
		switch {
		case err == nil, errors.Is(err, fs.ErrNotExist):
		case errors.As(err, &pathErr):
			var zero T
			return zero, fmt.Errorf("load %s: %w", f, err)
		default:
			// godotenv quotes the file from the bad line on: every secret after a typo.
			var zero T
			return zero, fmt.Errorf("load %s: malformed: every line must be KEY=value", f)
		}
	}

	cfg, err := env.ParseAs[T]()
	if err != nil {
		var zero T
		return zero, fmt.Errorf("parse environment: %w", withoutValues(err))
	}
	return cfg, nil
}

// withoutValues names each field that did not parse but drops the value, which
// may be a secret in the wrong variable or a URL with credentials.
func withoutValues(err error) error {
	var agg env.AggregateError
	if !errors.As(err, &agg) {
		return err
	}
	msgs := make([]string, len(agg.Errors))
	for i, e := range agg.Errors {
		var pe env.ParseError
		if !errors.As(e, &pe) {
			msgs[i] = e.Error()
			continue
		}
		reason := "the value does not parse"
		if pve, ok := errors.AsType[env.ParseValueError](pe.Err); ok {
			reason = pve.Msg
		}
		msgs[i] = fmt.Sprintf("field %s (%s): %s", pe.Name, pe.Type, reason)
	}
	return errors.New(strings.Join(msgs, "; "))
}
