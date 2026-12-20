// Package tracing wires OpenTelemetry distributed tracing for the HTTP server.
//
// Init always installs the W3C Trace Context propagator, so a `traceparent`
// header from a trusted upstream proxy continues the same trace. It exports
// spans to an OTLP/HTTP collector (Tempo) only when an OTLP endpoint is set.
// The per-request Middleware opens one server span; logx then stamps that
// span's trace_id/span_id onto every log line, which is what lets Grafana jump
// Loki ⇄ Tempo ("logs to trace" and back).
package tracing

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"net/url"
	"os"
	"regexp"
	"strings"

	"go.opentelemetry.io/otel"
	"go.opentelemetry.io/otel/attribute"
	"go.opentelemetry.io/otel/codes"
	"go.opentelemetry.io/otel/exporters/otlp/otlptrace/otlptracehttp"
	"go.opentelemetry.io/otel/propagation"
	"go.opentelemetry.io/otel/sdk/resource"
	sdktrace "go.opentelemetry.io/otel/sdk/trace"
	semconv "go.opentelemetry.io/otel/semconv/v1.41.0"
	"go.opentelemetry.io/otel/trace"
	"go.opentelemetry.io/otel/trace/noop"

	"github.com/gofiber/fiber/v3"

	"github.com/neodata-io/neokit/logx"
)

// The instrumentation scope of the Middleware's spans.
const scopeName = "github.com/neodata-io/neokit/tracing"

// Config is the application-supplied identity for the traced service. Everything
// else — endpoint, sampler, headers, protocol — comes from the standard OTEL_*
// env vars read by the SDK, so this package adds no tracing knobs of its own.
type Config struct {
	ServiceName string
	Version     string

	// Log receives the enabled/disabled lines. Nil means slog.Default().
	Log *slog.Logger
}

// Init installs the W3C propagator and, when an OTLP endpoint is configured via
// OTEL_EXPORTER_OTLP_ENDPOINT (or the traces-specific override), an OTLP
// exporter + tracer provider. The returned shutdown flushes and stops the
// exporter; it is safe to call even when tracing is disabled. Enabling tracing
// never fails startup: an exporter error is logged and tracing stays off.
func Init(ctx context.Context, cfg Config) (shutdown func(context.Context) error, err error) {
	log := cfg.Log
	if log == nil {
		log = slog.Default()
	}

	// Always propagate: even with no local exporter a trusted proxy's traceparent
	// is honoured, so trace_id still flows through logs behind a proxy that
	// starts the trace. No baggage: a proxy relays the client's, and httpc would
	// send it on to every upstream.
	otel.SetTextMapPropagator(propagation.TraceContext{})

	// Enablement gate, read in the SDK's order so the log names the real target.
	endpoint := os.Getenv("OTEL_EXPORTER_OTLP_TRACES_ENDPOINT")
	if endpoint == "" {
		endpoint = os.Getenv("OTEL_EXPORTER_OTLP_ENDPOINT")
	}
	if endpoint == "" {
		return func(context.Context) error { return nil }, nil
	}

	// OTLP/HTTP only. The exporter reads the endpoint and the other transport
	// knobs it supports (headers, TLS) from the environment; we pass nothing so
	// standard OTel configuration works unchanged. Note OTEL_EXPORTER_OTLP_PROTOCOL
	// is not honored — the transport is fixed to HTTP by construction here.
	exp, err := otlptracehttp.New(ctx)
	if err != nil {
		log.Warn("tracing disabled: OTLP exporter init failed", logx.Err(err))
		return func(context.Context) error { return nil }, nil
	}

	res := newResource(ctx, cfg)

	// No WithSampler: the SDK's default sampler honors OTEL_TRACES_SAMPLER /
	// OTEL_TRACES_SAMPLER_ARG (default parentbased_always_on), so sampling is
	// tuned by standard env vars rather than a bespoke knob.
	tp := sdktrace.NewTracerProvider(
		sdktrace.WithBatcher(exporter{SpanExporter: exp, log: log, host: hostOf(endpoint)}),
		sdktrace.WithResource(res),
	)
	otel.SetTracerProvider(tp)
	log.Info("tracing enabled", "endpoint", hostOf(endpoint))

	return tp.Shutdown, nil
}

// hostOf names an endpoint by its host: userinfo and path can hold credentials.
func hostOf(endpoint string) string {
	if u, err := url.Parse(endpoint); err == nil && u.Host != "" {
		return u.Host
	}
	return "(unparseable)"
}

// exporter logs a failed batch itself, redacted, at WARN. It reports success to
// the SDK, whose default handler would log.Print the raw error: the full URL and
// the collector's response body.
type exporter struct {
	sdktrace.SpanExporter
	log  *slog.Logger
	host string
}

func (e exporter) ExportSpans(ctx context.Context, spans []sdktrace.ReadOnlySpan) error {
	if err := e.SpanExporter.ExportSpans(ctx, spans); err != nil {
		e.log.Warn("traces export failed", "endpoint", e.host, "spans", len(spans), "error", redact(err))
	}
	return nil
}

var urlPattern = regexp.MustCompile(`[a-zA-Z][a-zA-Z0-9+.-]*://[^\s"']+`)

// redact replaces every URL in err with its host and drops a response body.
func redact(err error) string {
	msg, _, _ := strings.Cut(err.Error(), " (body:")
	return urlPattern.ReplaceAllStringFunc(msg, func(u string) string {
		trimmed := strings.TrimRight(u, ":,;.)")
		return hostOf(trimmed) + u[len(trimmed):]
	})
}

// pristine is the global provider before anyone installs one. Spans started on
// it are discarded, so [Middleware] skips the work of making them.
var pristine = otel.GetTracerProvider()

// off reports whether spans would go nowhere.
func off() bool {
	tp := otel.GetTracerProvider()
	if _, ok := tp.(noop.TracerProvider); ok {
		return true
	}
	return tp == pristine
}

// upstream extracts the trace context a trusted proxy sent, if any. A client's
// own traceparent is not honoured: it picks the trace id and the sampling
// decision, so it could force sampling, hide requests, or forge the id in logs.
// A proxy may relay the client's, so its "not sampled" flag is ignored too.
func upstream(c fiber.Ctx) (context.Context, bool) {
	// IsProxyTrusted is false unless Config.TrustProxy is set and the peer matches.
	if !c.IsProxyTrusted() {
		return nil, false
	}
	var carrier propagation.MapCarrier
	for _, k := range propagated {
		if v := c.Get(k); v != "" {
			if carrier == nil {
				carrier = make(propagation.MapCarrier, len(propagated))
			}
			// Cloned: Fiber's string aliases a pooled buffer, and the parsed
			// tracestate keeps substrings of it.
			carrier[k] = strings.Clone(v)
		}
	}
	if carrier == nil {
		return nil, false
	}
	ctx := otel.GetTextMapPropagator().Extract(c.Context(), carrier)
	if sc := trace.SpanContextFromContext(ctx); sc.IsValid() && !sc.IsSampled() {
		ctx = trace.ContextWithRemoteSpanContext(ctx, sc.WithTraceFlags(sc.TraceFlags().WithSampled(true)))
	}
	return ctx, true
}

var propagated = [...]string{"traceparent", "tracestate"}

// Middleware opens one server span per request, continuing an upstream trace
// when a trusted proxy (Fiber's TrustProxy configuration) sent one. The span
// context is placed on the request context so downstream handlers, services,
// and every log line share the same trace_id. Register it after requestid and
// before the metrics/logger middleware so the summary line carries the trace ids.
//
// With no tracer provider installed it only forwards a trusted proxy's trace
// context to the logs, and otherwise costs nothing.
func Middleware() fiber.Handler {
	// Resolved once: the SDK's Tracer takes a provider-wide lock. Before any
	// provider is installed this is otel's delegate, which follows the first one.
	tracer := otel.Tracer(scopeName)
	return func(c fiber.Ctx) error {
		parent, continued := upstream(c)
		if off() {
			if continued {
				c.SetContext(parent)
			}
			return c.Next()
		}
		if !continued {
			parent = c.Context()
		}

		method := c.Method()
		// Named by method alone for now: the route is not matched until c.Next().
		ctx, span := tracer.Start(parent, method,
			trace.WithSpanKind(trace.SpanKindServer),
			// No url.path: a raw path can carry a token. http.route is set below.
			trace.WithAttributes(attribute.String("http.request.method", method)),
		)
		// One deferred function, so the span is named and marked before it ends
		// whether the handler returned or panicked.
		defer func() {
			// Low-cardinality name: METHOD + route template, e.g. "GET
			// /api/invites/:id" — the same label the metrics and the log line use.
			route := c.Route().Path
			span.SetName(method + " " + route)
			span.SetAttributes(attribute.String("http.route", route))

			// A handler panic unwinds through here before the outer recover
			// middleware; mark the span and re-panic so that still responds.
			if r := recover(); r != nil {
				span.SetStatus(codes.Error, "panic")
				span.RecordError(fmt.Errorf("%v", r))
				span.End()
				panic(r)
			}
			span.End()
		}()

		c.SetContext(ctx)
		err := c.Next()

		// A returned error is not rendered yet, so the response still says 200.
		if err != nil {
			markError(span, err)
			return err
		}
		status := c.Response().StatusCode()
		span.SetAttributes(attribute.Int(statusKey, status))
		if status >= 500 {
			span.SetStatus(codes.Error, "")
		}
		return nil
	}
}

// markError records how a returned error will end the request. A status an inner
// middleware stamped (fiberx's, from the app's mapping) wins; otherwise a
// *fiber.Error carries its own, and any other error renders as a 500.
func markError(span trace.Span, err error) {
	status, stamped := stampedStatus(span)
	if !stamped {
		status = fiber.StatusInternalServerError
		if fe, ok := errors.AsType[*fiber.Error](err); ok {
			status = fe.Code
			span.SetAttributes(attribute.Int(statusKey, status))
		}
		if status >= 500 {
			span.SetStatus(codes.Error, "")
		}
	}
	// A 4xx is the client's mistake, not an exception worth an event.
	if status >= 500 {
		span.RecordError(err)
	}
}

const statusKey = "http.response.status_code"

func stampedStatus(span trace.Span) (int, bool) {
	ro, ok := span.(sdktrace.ReadOnlySpan)
	if !ok {
		return 0, false
	}
	for _, a := range ro.Attributes() {
		if a.Key == statusKey {
			return int(a.Value.AsInt64()), true
		}
	}
	return 0, false
}

// newResource names the service for every span. Empty name and version are left
// out so OTEL_SERVICE_NAME and OTEL_RESOURCE_ATTRIBUTES still apply.
func newResource(ctx context.Context, cfg Config) *resource.Resource {
	var attrs []attribute.KeyValue
	if cfg.ServiceName != "" {
		attrs = append(attrs, semconv.ServiceName(cfg.ServiceName))
	}
	if cfg.Version != "" {
		attrs = append(attrs, semconv.ServiceVersion(cfg.Version))
	}
	// WithAttributes is last, so the application's name wins over the env's.
	res, err := resource.New(ctx,
		resource.WithFromEnv(),
		resource.WithTelemetrySDK(),
		resource.WithAttributes(attrs...),
	)
	if err != nil {
		// A malformed OTEL_RESOURCE_ATTRIBUTES: keep at least the application's own.
		res = resource.NewSchemaless(attrs...)
	}
	return res
}
