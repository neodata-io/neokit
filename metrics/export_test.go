package metrics

import (
	"bytes"
	"context"
	"log"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"os"
	"strings"
	"testing"
	"time"

	"go.opentelemetry.io/otel"
	semconv "go.opentelemetry.io/otel/semconv/v1.41.0"
)

// A collector that refuses a push answers with a body, and the exporter's error
// carries both that body and the full URL. Neither may reach a log line.
func TestAFailedPushIsLoggedAtWarnNamingOnlyTheHost(t *testing.T) {
	isolate(t)
	collector := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		http.Error(w, "collector-body-secret", http.StatusUnauthorized)
	}))
	defer collector.Close()
	host := strings.TrimPrefix(collector.URL, "http://")
	t.Setenv("OTEL_EXPORTER_OTLP_METRICS_ENDPOINT", "http://user:pw@"+host+"/secret-path-token/v1/metrics")

	var std bytes.Buffer
	log.SetOutput(&std)
	t.Cleanup(func() { log.SetOutput(os.Stderr) })
	var logged bytes.Buffer

	p, err := Init(t.Context(), Config{ServiceName: "svc", Log: slog.New(slog.NewJSONHandler(&logged, nil))})
	if err != nil {
		t.Fatalf("Init: %v", err)
	}
	counter, _ := otel.Meter("test").Int64Counter("probes")
	counter.Add(t.Context(), 1)
	ctx, cancel := context.WithTimeout(t.Context(), 5*time.Second)
	defer cancel()
	shutdownErr := p.Shutdown(ctx)

	all := logged.String() + std.String()
	if shutdownErr != nil {
		all += shutdownErr.Error()
	}
	for _, secret := range []string{"secret-path-token", "pw", "collector-body-secret"} {
		if strings.Contains(all, secret) {
			t.Errorf("%q reached the output:\n%s", secret, all)
		}
	}
	if !strings.Contains(logged.String(), `"level":"WARN"`) || !strings.Contains(logged.String(), host) {
		t.Errorf("want a WARN line naming %s, got:\n%s", host, logged.String())
	}
}

// The SDK gives the signal-specific variable precedence, so the startup line
// must name the collector the metrics actually go to.
func TestTheStartupLineNamesTheMetricsSpecificEndpoint(t *testing.T) {
	isolate(t)
	t.Setenv("OTEL_EXPORTER_OTLP_ENDPOINT", "http://general:4318")
	t.Setenv("OTEL_EXPORTER_OTLP_METRICS_ENDPOINT", "http://specific:4318/v1/metrics")
	var logged strings.Builder

	p, _ := Init(t.Context(), Config{ServiceName: "svc", Log: slog.New(slog.NewTextHandler(&logged, nil))})
	ctx, cancel := context.WithTimeout(t.Context(), time.Second)
	defer cancel()
	_ = p.Shutdown(ctx)

	if out := logged.String(); !strings.Contains(out, "push=specific:4318") || strings.Contains(out, "general") {
		t.Errorf("startup line = %q, want the metrics-specific host", out)
	}
}

// A zero Config must not blank out OTEL_SERVICE_NAME with an empty attribute.
func TestAnEmptyServiceNameLeavesTheEnvironmentsName(t *testing.T) {
	t.Setenv("OTEL_SERVICE_NAME", "from-env")
	res := newResource(t.Context(), Config{})
	if v, ok := res.Set().Value(semconv.ServiceNameKey); !ok || v.AsString() != "from-env" {
		t.Errorf("service.name = %q, want from-env", v.AsString())
	}
	if _, ok := res.Set().Value(semconv.ServiceVersionKey); ok {
		t.Error("an empty version was stamped")
	}
}
