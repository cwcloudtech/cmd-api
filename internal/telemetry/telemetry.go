// Package telemetry wires up OpenTelemetry like imalive and
// storage-bridge: traces and logs exported to the single OTLP endpoint
// OTEL_COLLECTOR_ENDPOINT (gRPC by default, HTTP when OTEL_COLLECTOR_PROTO is
// "otlp/http"), metrics on the same endpoint (see internal/metrics), and a
// dual-sink slog logger: always stdout/stderr, plus OTLP when configured.
package telemetry

import (
	"context"
	"crypto/tls"
	"encoding/base64"
	"fmt"
	"log/slog"
	"strings"

	"go.opentelemetry.io/otel"
	"go.opentelemetry.io/otel/attribute"
	"go.opentelemetry.io/otel/exporters/otlp/otlplog/otlploggrpc"
	"go.opentelemetry.io/otel/exporters/otlp/otlplog/otlploghttp"
	"go.opentelemetry.io/otel/exporters/otlp/otlptrace/otlptracegrpc"
	"go.opentelemetry.io/otel/exporters/otlp/otlptrace/otlptracehttp"
	"go.opentelemetry.io/otel/propagation"
	sdklog "go.opentelemetry.io/otel/sdk/log"
	"go.opentelemetry.io/otel/sdk/resource"
	sdktrace "go.opentelemetry.io/otel/sdk/trace"
	"google.golang.org/grpc/credentials"

	"cmd-api/internal/utils"
)

// ServiceName identifies this process in every span / log / metric.
const ServiceName = "cmd-api"

// ProtoHTTP is the OTEL_COLLECTOR_PROTO value selecting OTLP/HTTP (gRPC otherwise).
const ProtoHTTP = "otlp/http"

// Config is the OTLP collector configuration, read from the environment.
type Config struct {
	Endpoint string
	Proto    string
	Insecure bool
	Headers  map[string]string
	Version  string
}

// ConfigFromEnv reads OTEL_COLLECTOR_ENDPOINT / _PROTO / _TLS_CHECK and the
// optional authentication (OTEL_COLLECTOR_USERNAME + _PASSWORD for basic
// auth, or OTEL_COLLECTOR_AUTH_HEADER as the raw Authorization value).
func ConfigFromEnv(version string) Config {
	cfg := Config{
		Endpoint: utils.GetEnv("OTEL_COLLECTOR_ENDPOINT", ""),
		Proto:    utils.GetEnv("OTEL_COLLECTOR_PROTO", "otlp/grpc"),
		Insecure: !utils.IsTrue(utils.GetEnv("OTEL_COLLECTOR_TLS_CHECK", "false")),
		Headers:  map[string]string{},
		Version:  version,
	}
	user, pass := utils.GetEnv("OTEL_COLLECTOR_USERNAME", ""), utils.GetEnv("OTEL_COLLECTOR_PASSWORD", "")
	if user != "" && pass != "" {
		cfg.Headers["Authorization"] = "Basic " + base64.StdEncoding.EncodeToString([]byte(user+":"+pass))
	} else if h := utils.GetEnv("OTEL_COLLECTOR_AUTH_HEADER", ""); h != "" {
		cfg.Headers["Authorization"] = h
	}
	return cfg
}

// Enabled is true when an OTLP endpoint is configured.
func (c Config) Enabled() bool { return utils.IsEnabled(c.Endpoint) }

// IsURL tells whether the endpoint has a scheme (http://host:4317) rather
// than being a bare host:port.
func (c Config) IsURL() bool { return strings.Contains(c.Endpoint, "://") }

// InstanceName is API_CMD_NAME: optional, the name of this instance (i.e.
// the cmd_name of the ansible role), in every log line, Discord notice and
// OTEL resource when it's set.
func InstanceName() string { return utils.GetEnv("API_CMD_NAME", "") }

// Resource is the OTEL resource shared by traces, metrics and logs.
func (c Config) Resource() *resource.Resource {
	attrs := []attribute.KeyValue{
		attribute.String("service.name", ServiceName),
		attribute.String("service.version", c.Version),
	}
	if name := InstanceName(); name != "" {
		attrs = append(attrs, attribute.String("service.instance.id", name), attribute.String("cmd_name", name))
	}
	return resource.NewSchemaless(attrs...)
}

// SlogLevel maps LOG_LEVEL (DEBUG/NOTICE, INFO, WARN/WARNING, ERROR/FATAL/CRIT).
func SlogLevel(level string) slog.Level {
	switch strings.ToLower(strings.TrimSpace(level)) {
	case "debug", "notice":
		return slog.LevelDebug
	case "warn", "warning":
		return slog.LevelWarn
	case "error", "fatal", "crit":
		return slog.LevelError
	}
	return slog.LevelInfo
}

// Setup installs the default slog logger (JSON on stdout/stderr, or text when
// LOG_FORMAT=text, at LOG_LEVEL), the tracer provider (always, so spans carry
// trace ids) and, when an endpoint is configured, the OTLP trace and log
// exporters. The returned function flushes and stops them.
func Setup(ctx context.Context, cfg Config) (func(context.Context) error, error) {
	level := SlogLevel(utils.GetEnv("LOG_LEVEL", "INFO"))
	text := strings.EqualFold(utils.GetEnv("LOG_FORMAT", "json"), "text")
	handlers := []slog.Handler{newStdHandler(level, text)}

	res := cfg.Resource()
	otel.SetTextMapPropagator(propagation.NewCompositeTextMapPropagator(propagation.TraceContext{}, propagation.Baggage{}))

	var shutdownFuncs []func(context.Context) error
	if cfg.Enabled() {
		traceExp, logExp, err := buildExporters(ctx, cfg)
		if err != nil {
			return nil, fmt.Errorf("telemetry: building OTLP exporters: %w", err)
		}
		tp := sdktrace.NewTracerProvider(sdktrace.WithResource(res), sdktrace.WithBatcher(traceExp))
		lp := sdklog.NewLoggerProvider(sdklog.WithResource(res), sdklog.WithProcessor(sdklog.NewBatchProcessor(logExp)))
		otel.SetTracerProvider(tp)
		handlers = append(handlers, &otelSlogHandler{logger: lp.Logger(ServiceName), level: level})
		shutdownFuncs = append(shutdownFuncs, tp.Shutdown, lp.Shutdown)
	} else {
		otel.SetTracerProvider(sdktrace.NewTracerProvider(sdktrace.WithResource(res)))
	}

	logger := slog.New(&contextHandler{next: newMultiHandler(handlers)}).With("service", ServiceName)
	if name := InstanceName(); name != "" {
		logger = logger.With("cmd_name", name)
	}
	slog.SetDefault(logger)

	return func(ctx context.Context) error {
		var errs []error
		for _, fn := range shutdownFuncs {
			if err := fn(ctx); err != nil {
				errs = append(errs, err)
			}
		}
		if len(errs) > 0 {
			return fmt.Errorf("telemetry shutdown: %v", errs)
		}
		return nil
	}, nil
}

// TLSCredentials are the gRPC transport credentials when TLS is checked.
func (c Config) TLSCredentials() credentials.TransportCredentials {
	return credentials.NewTLS(&tls.Config{MinVersion: tls.VersionTLS12})
}

func buildExporters(ctx context.Context, cfg Config) (sdktrace.SpanExporter, sdklog.Exporter, error) {
	if cfg.Proto == ProtoHTTP {
		topts := []otlptracehttp.Option{otlptracehttp.WithHeaders(cfg.Headers)}
		lopts := []otlploghttp.Option{otlploghttp.WithHeaders(cfg.Headers)}
		if cfg.IsURL() {
			topts = append(topts, otlptracehttp.WithEndpointURL(cfg.Endpoint))
			lopts = append(lopts, otlploghttp.WithEndpointURL(cfg.Endpoint))
		} else {
			topts = append(topts, otlptracehttp.WithEndpoint(cfg.Endpoint))
			lopts = append(lopts, otlploghttp.WithEndpoint(cfg.Endpoint))
		}
		if cfg.Insecure {
			topts = append(topts, otlptracehttp.WithInsecure())
			lopts = append(lopts, otlploghttp.WithInsecure())
		}
		traceExp, err := otlptracehttp.New(ctx, topts...)
		if err != nil {
			return nil, nil, err
		}
		logExp, err := otlploghttp.New(ctx, lopts...)
		if err != nil {
			return nil, nil, err
		}
		return traceExp, logExp, nil
	}

	topts := []otlptracegrpc.Option{otlptracegrpc.WithHeaders(cfg.Headers)}
	lopts := []otlploggrpc.Option{otlploggrpc.WithHeaders(cfg.Headers)}
	if cfg.IsURL() {
		topts = append(topts, otlptracegrpc.WithEndpointURL(cfg.Endpoint))
		lopts = append(lopts, otlploggrpc.WithEndpointURL(cfg.Endpoint))
	} else {
		topts = append(topts, otlptracegrpc.WithEndpoint(cfg.Endpoint))
		lopts = append(lopts, otlploggrpc.WithEndpoint(cfg.Endpoint))
	}
	if cfg.Insecure {
		topts = append(topts, otlptracegrpc.WithInsecure())
		lopts = append(lopts, otlploggrpc.WithInsecure())
	} else {
		topts = append(topts, otlptracegrpc.WithTLSCredentials(cfg.TLSCredentials()))
		lopts = append(lopts, otlploggrpc.WithTLSCredentials(cfg.TLSCredentials()))
	}
	traceExp, err := otlptracegrpc.New(ctx, topts...)
	if err != nil {
		return nil, nil, err
	}
	logExp, err := otlploggrpc.New(ctx, lopts...)
	if err != nil {
		return nil, nil, err
	}
	return traceExp, logExp, nil
}
