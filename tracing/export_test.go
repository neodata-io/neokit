package tracing

import (
	"bytes"
	"context"
	"errors"
	"log"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"os"
	"strings"
	"testing"
	"time"

	"github.com/gofiber/fiber/v3"
	"go.opentelemetry.io/otel"
	"go.opentelemetry.io/otel/codes"
	semconv "go.opentelemetry.io/otel/semconv/v1.41.0"
	"go.opentelemetry.io/otel/trace"
)

// A collector that refuses a batch answers with a body, and the exporter's
// error carries both that body and the full URL. Neither may reach a log line:
// the path can be a secret, and the body is the collector's.
func TestAFailedExportIsLoggedAtWarnNamingOnlyTheHost(t *testing.T) {
	noEndpoint(t)
	collector := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		http.Error(w, "collector-body-secret", http.StatusUnauthorized)
	}))
	defer collector.Close()
	host := strings.TrimPrefix(collector.URL, "http://")
	t.Setenv("OTEL_EXPORTER_OTLP_TRACES_ENDPOINT", "http://user:pw@"+host+"/secret-path-token/v1/traces")
	prev := otel.GetTracerProvider()
	t.Cleanup(func() { otel.SetTracerProvider(prev) })

	var std bytes.Buffer
	log.SetOutput(&std)
	t.Cleanup(func() { log.SetOutput(os.Stderr) })
	var logged bytes.Buffer
	logger := slog.New(slog.NewJSONHandler(&logged, nil))

	shutdown, err := Init(t.Context(), Config{ServiceName: "svc", Log: logger})
	if err != nil {
		t.Fatalf("Init: %v", err)
	}
	_, span := otel.Tracer("test").Start(t.Context(), "probe")
	span.End()
	ctx, cancel := context.WithTimeout(t.Context(), 5*time.Second)
	defer cancel()
	shutdownErr := shutdown(ctx)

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

func TestRedactKeepsOnlyTheHostOfAnyURLAndDropsTheBody(t *testing.T) {
	err := errors.New(`traces export: failed to send to http://u:p@collector:4318/tok/v1/traces: 401 Unauthorized (body: nope)`)
	got := redact(err)
	if want := "traces export: failed to send to collector:4318: 401 Unauthorized"; got != want {
		t.Errorf("redact = %q, want %q", got, want)
	}
}

// The SDK gives the signal-specific variable precedence, so the startup line
// must name the collector the spans actually go to.
func TestTheStartupLineNamesTheTracesSpecificEndpoint(t *testing.T) {
	t.Setenv("OTEL_EXPORTER_OTLP_ENDPOINT", "http://general:4318")
	t.Setenv("OTEL_EXPORTER_OTLP_TRACES_ENDPOINT", "http://specific:4318/v1/traces")
	prev := otel.GetTracerProvider()
	t.Cleanup(func() { otel.SetTracerProvider(prev) })
	var logged strings.Builder

	shutdown, _ := Init(t.Context(), Config{ServiceName: "svc", Log: slog.New(slog.NewTextHandler(&logged, nil))})
	defer func() { _ = shutdown(t.Context()) }()

	if out := logged.String(); !strings.Contains(out, "specific:4318") || strings.Contains(out, "general") {
		t.Errorf("startup line = %q, want the traces-specific host", out)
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

func spanFor(t *testing.T, handler fiber.Handler, inner ...fiber.Handler) (code codes.Code, status string, events int) {
	t.Helper()
	noEndpoint(t)
	rec := record(t)
	f := newServer(false)
	for _, h := range inner {
		f.Use(h)
	}
	f.Get("/x", handler)
	get(t, f, "/x", nil)
	s := rec.Ended()[0]
	return s.Status().Code, attr(s, "http.response.status_code"), len(s.Events())
}

// Without fiberx in the chain the span must still say how the request ended.
func TestAReturnedServerErrorMarksTheSpanWithItsStatus(t *testing.T) {
	code, status, events := spanFor(t, func(fiber.Ctx) error { return fiber.NewError(503, "down") })
	if code != codes.Error || status != "503" || events != 1 {
		t.Errorf("span = %v/%q with %d events, want Error/503 with one exception", code, status, events)
	}
}

// A scanner's 404 is not an exception, and a span full of them hides real ones.
func TestAReturnedClientErrorIsNotAnException(t *testing.T) {
	code, status, events := spanFor(t, func(fiber.Ctx) error { return fiber.ErrNotFound })
	if code != codes.Unset || status != "404" || events != 0 {
		t.Errorf("span = %v/%q with %d events, want Unset/404 and no exception", code, status, events)
	}
}

func TestAReturnedPlainErrorMarksTheSpan(t *testing.T) {
	code, _, events := spanFor(t, func(fiber.Ctx) error { return errors.New("disk on fire") })
	if code != codes.Error || events != 1 {
		t.Errorf("span = %v with %d events, want Error with one exception", code, events)
	}
}

// fiberx stamps the status its mapper chose; a plain error it mapped to 404 is
// not a server error, whatever Fiber's default would have rendered.
func TestAStatusStampedInsideTheChainWins(t *testing.T) {
	stamp := func(c fiber.Ctx) error {
		err := c.Next()
		trace.SpanFromContext(c.Context()).SetAttributes(semconv.HTTPResponseStatusCode(404))
		return err
	}
	code, status, events := spanFor(t, func(fiber.Ctx) error { return errors.New("no such task") }, stamp)
	if code != codes.Unset || status != "404" || events != 0 {
		t.Errorf("span = %v/%q with %d events, want Unset/404 and no exception", code, status, events)
	}
}
