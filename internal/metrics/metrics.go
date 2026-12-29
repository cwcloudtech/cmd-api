// Package metrics wires up OpenTelemetry metrics like imalive and
// storage-bridge: two readers sharing the same instruments, a Prometheus
// exporter served on GET /metrics and GET /v1/metrics, and (when configured) a
// periodic OTLP exporter pushing to the same endpoint as the traces and logs.
//
// Series exposed (besides the Go / process collectors):
//
//	http_server_requests_total{route,method,status}
//	http_server_request_duration_seconds{route,method,status}
//	cmd_api_commands_total{mode,argv,status}            command invocations (status: ok, error, forbidden, bad_request)
//	cmd_api_command_duration_seconds{mode,argv,status}  execution time of the commands which ran
//	cmd_api_async_commands_running                      async commands still running
package metrics

import (
	"context"
	"fmt"
	"log/slog"
	"net/http"
	"strconv"
	"sync/atomic"
	"time"

	"github.com/go-chi/chi/v5"
	"github.com/prometheus/client_golang/prometheus"
	"github.com/prometheus/client_golang/prometheus/collectors"
	"github.com/prometheus/client_golang/prometheus/promhttp"
	"go.opentelemetry.io/otel"
	"go.opentelemetry.io/otel/attribute"
	"go.opentelemetry.io/otel/exporters/otlp/otlpmetric/otlpmetricgrpc"
	"go.opentelemetry.io/otel/exporters/otlp/otlpmetric/otlpmetrichttp"
	otelprometheus "go.opentelemetry.io/otel/exporters/prometheus"
	"go.opentelemetry.io/otel/metric"
	"go.opentelemetry.io/otel/metric/noop"
	sdkmetric "go.opentelemetry.io/otel/sdk/metric"

	"cmd-api/internal/telemetry"
)

type instruments struct {
	requests metric.Int64Counter
	duration metric.Float64Histogram
	commands metric.Int64Counter
	cmdTime  metric.Float64Histogram
}

var (
	inst         atomic.Pointer[instruments]
	asyncRunning atomic.Int64
)

func init() {
	i, _ := newInstruments(noop.NewMeterProvider().Meter(telemetry.ServiceName))
	inst.Store(i)
}

func newInstruments(meter metric.Meter) (*instruments, error) {
	var (
		i   instruments
		err error
	)
	if i.requests, err = meter.Int64Counter("http_server_requests_total",
		metric.WithDescription("Count of HTTP requests per endpoint")); err != nil {
		return nil, err
	}
	if i.duration, err = meter.Float64Histogram("http_server_request_duration_seconds",
		metric.WithDescription("Duration of HTTP requests per endpoint"), metric.WithUnit("s")); err != nil {
		return nil, err
	}
	if i.commands, err = meter.Int64Counter("cmd_api_commands_total",
		metric.WithDescription("Count of command invocations per mode (sync, async), argv usage and status")); err != nil {
		return nil, err
	}
	if i.cmdTime, err = meter.Float64Histogram("cmd_api_command_duration_seconds",
		metric.WithDescription("Execution time of the commands"), metric.WithUnit("s")); err != nil {
		return nil, err
	}
	return &i, nil
}

// Metrics bundles the Prometheus handler and the shutdown hook.
type Metrics struct {
	Handler  http.Handler
	Shutdown func(context.Context) error
}

// Setup registers the Go / process collectors and the instruments on a
// dedicated Prometheus registry, plus the OTLP periodic reader when an
// endpoint is configured.
func Setup(ctx context.Context, cfg telemetry.Config) (*Metrics, error) {
	registry := prometheus.NewRegistry()
	registry.MustRegister(
		collectors.NewGoCollector(),
		collectors.NewProcessCollector(collectors.ProcessCollectorOpts{}),
	)
	promExporter, err := otelprometheus.New(otelprometheus.WithRegisterer(registry), otelprometheus.WithoutScopeInfo())
	if err != nil {
		return nil, fmt.Errorf("metrics: building prometheus exporter: %w", err)
	}

	opts := []sdkmetric.Option{sdkmetric.WithResource(cfg.Resource()), sdkmetric.WithReader(promExporter)}
	if cfg.Enabled() {
		exp, err := buildExporter(ctx, cfg)
		if err != nil {
			return nil, fmt.Errorf("metrics: building OTLP exporter: %w", err)
		}
		opts = append(opts, sdkmetric.WithReader(sdkmetric.NewPeriodicReader(exp)))
	}
	mp := sdkmetric.NewMeterProvider(opts...)
	otel.SetMeterProvider(mp)

	meter := mp.Meter(telemetry.ServiceName)
	i, err := newInstruments(meter)
	if err != nil {
		return nil, err
	}
	gauge, err := meter.Int64ObservableGauge("cmd_api_async_commands_running",
		metric.WithDescription("Async commands still running"))
	if err != nil {
		return nil, err
	}
	if _, err := meter.RegisterCallback(func(_ context.Context, o metric.Observer) error {
		o.ObserveInt64(gauge, asyncRunning.Load())
		return nil
	}, gauge); err != nil {
		return nil, err
	}
	inst.Store(i)

	return &Metrics{
		// A series that can't be served is logged and left out, the others are served.
		Handler: promhttp.HandlerFor(registry, promhttp.HandlerOpts{Registry: registry, ErrorHandling: promhttp.ContinueOnError,
			ErrorLog: slog.NewLogLogger(slog.Default().Handler(), slog.LevelError)}),
		Shutdown: mp.Shutdown,
	}, nil
}

func buildExporter(ctx context.Context, cfg telemetry.Config) (sdkmetric.Exporter, error) {
	if cfg.Proto == telemetry.ProtoHTTP {
		opts := []otlpmetrichttp.Option{otlpmetrichttp.WithHeaders(cfg.Headers)}
		if cfg.IsURL() {
			opts = append(opts, otlpmetrichttp.WithEndpointURL(cfg.Endpoint))
		} else {
			opts = append(opts, otlpmetrichttp.WithEndpoint(cfg.Endpoint))
		}
		if cfg.Insecure {
			opts = append(opts, otlpmetrichttp.WithInsecure())
		}
		return otlpmetrichttp.New(ctx, opts...)
	}
	opts := []otlpmetricgrpc.Option{otlpmetricgrpc.WithHeaders(cfg.Headers)}
	if cfg.IsURL() {
		opts = append(opts, otlpmetricgrpc.WithEndpointURL(cfg.Endpoint))
	} else {
		opts = append(opts, otlpmetricgrpc.WithEndpoint(cfg.Endpoint))
	}
	if cfg.Insecure {
		opts = append(opts, otlpmetricgrpc.WithInsecure())
	} else {
		opts = append(opts, otlpmetricgrpc.WithTLSCredentials(cfg.TLSCredentials()))
	}
	return otlpmetricgrpc.New(ctx, opts...)
}

func cmdAttrs(mode string, argv bool, status string) metric.MeasurementOption {
	return metric.WithAttributes(
		attribute.String("mode", mode),
		attribute.String("argv", strconv.FormatBool(argv)),
		attribute.String("status", status),
	)
}

// CommandRefused records an invocation refused before running anything
// (status forbidden or bad_request).
func CommandRefused(ctx context.Context, mode string, argv bool, status string) {
	inst.Load().commands.Add(ctx, 1, cmdAttrs(mode, argv, status))
}

// CommandDone records a command which ran ("ok" or "error") and its duration.
func CommandDone(ctx context.Context, mode string, argv bool, status string, d time.Duration) {
	i := inst.Load()
	attrs := cmdAttrs(mode, argv, status)
	i.commands.Add(ctx, 1, attrs)
	i.cmdTime.Record(ctx, d.Seconds(), attrs)
}

// AsyncStarted / AsyncFinished maintain the running async commands gauge.
func AsyncStarted()  { asyncRunning.Add(1) }
func AsyncFinished() { asyncRunning.Add(-1) }

type statusRecorder struct {
	http.ResponseWriter
	status int
}

func (r *statusRecorder) WriteHeader(code int) {
	r.status = code
	r.ResponseWriter.WriteHeader(code)
}

// Route is the chi route pattern of the request ("none" when unmatched, to
// keep the label cardinality bounded).
func Route(r *http.Request) string {
	if rc := chi.RouteContext(r.Context()); rc != nil {
		if p := rc.RoutePattern(); p != "" {
			return p
		}
	}
	return "none"
}

// metricMethod keeps the metrics' methods to the known ones (a client can send
// any word as a method, and each would be a series).
func metricMethod(m string) string {
	switch m {
	case http.MethodGet, http.MethodHead, http.MethodPost, http.MethodPut, http.MethodPatch, http.MethodDelete, http.MethodOptions, http.MethodConnect, http.MethodTrace:
		return m
	}
	return "OTHER"
}

// Middleware counts and times every request by route, method and status.
func Middleware(next http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		start := time.Now()
		rec := &statusRecorder{ResponseWriter: w, status: http.StatusOK}
		next.ServeHTTP(rec, r)
		attrs := metric.WithAttributes(
			attribute.String("route", Route(r)),
			attribute.String("method", metricMethod(r.Method)),
			attribute.Int("status", rec.status),
		)
		i := inst.Load()
		i.requests.Add(r.Context(), 1, attrs)
		i.duration.Record(r.Context(), time.Since(start).Seconds(), attrs)
	})
}
