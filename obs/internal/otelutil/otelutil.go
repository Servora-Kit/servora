// Package otelutil provides shared OpenTelemetry resource, OTLP transport, and shutdown helpers for obs subpackages.
package otelutil

import (
	"context"
	stdtls "crypto/tls"
	"fmt"
	"maps"
	"net/url"
	"strings"
	"time"

	bootstrapv1 "github.com/Servora-Kit/servora/api/go/servora/bootstrap/v1"
	obsv1 "github.com/Servora-Kit/servora/api/go/servora/obs/v1"
	tlspb "github.com/Servora-Kit/servora/api/go/servora/security/tls/v1"
	svrtls "github.com/Servora-Kit/servora/security/tls"

	"go.opentelemetry.io/otel/attribute"
	"go.opentelemetry.io/otel/sdk/resource"
	semconv "go.opentelemetry.io/otel/semconv/v1.37.0"
	"google.golang.org/grpc/credentials"
	"google.golang.org/protobuf/proto"
	"google.golang.org/protobuf/types/known/durationpb"
)

const (
	// DefaultShutdownTimeout bounds OTLP exporter shutdown when caller passes a context without deadline.
	DefaultShutdownTimeout = 5 * time.Second
	defaultServiceName     = "unknown-service"
)

// Transport holds validated runtime values resolved from an obsv1.Otlp proto message.
type Transport struct {
	Endpoint  string
	Protocol  obsv1.OtlpProtocol
	IsURL     bool
	Insecure  bool
	TLSConfig *stdtls.Config
	Headers   map[string]string
	Timeout   time.Duration
}

// NewResource builds a consistent OpenTelemetry Resource from bootstrap app identity.
func NewResource(app *bootstrapv1.App) *resource.Resource {
	serviceName := strings.TrimSpace(app.GetName())
	if serviceName == "" {
		serviceName = defaultServiceName
	}

	attrs := []attribute.KeyValue{
		semconv.ServiceName(serviceName),
	}
	if version := strings.TrimSpace(app.GetVersion()); version != "" {
		attrs = append(attrs, semconv.ServiceVersion(version))
	}
	if env := strings.TrimSpace(app.GetEnv()); env != "" {
		attrs = append(attrs, semconv.DeploymentEnvironmentName(env))
	}

	return resource.NewSchemaless(attrs...)
}

// MergeOtlp merges a signal-level Otlp override on top of the shared obs.otlp default.
func MergeOtlp(base, override *obsv1.Otlp) *obsv1.Otlp {
	if base == nil && override == nil {
		return nil
	}
	var out *obsv1.Otlp
	if base != nil {
		out = proto.Clone(base).(*obsv1.Otlp)
	} else {
		out = &obsv1.Otlp{}
	}
	if override == nil {
		return out
	}

	if strings.TrimSpace(override.GetEndpoint()) != "" {
		out.Endpoint = override.GetEndpoint()
	}
	if override.GetProtocol() != obsv1.OtlpProtocol_OTLP_PROTOCOL_UNSPECIFIED {
		out.Protocol = override.GetProtocol()
	}

	switch {
	case override.GetTls() != nil && override.GetInsecure():
		// Preserve explicit conflicting settings on override so ResolveTransport rejects them.
		out.Tls = proto.Clone(override.GetTls()).(*tlspb.TLS)
		out.Insecure = true
	case override.GetTls() != nil:
		out.Tls = proto.Clone(override.GetTls()).(*tlspb.TLS)
		if override.GetTls().GetEnable() {
			out.Insecure = false
		}
	case override.GetInsecure():
		out.Insecure = true
		out.Tls = nil
	}

	if len(override.GetHeaders()) > 0 {
		if out.Headers == nil {
			out.Headers = make(map[string]string, len(override.GetHeaders()))
		}
		maps.Copy(out.Headers, override.GetHeaders())
	}

	if override.GetTimeout() != nil {
		out.Timeout = proto.Clone(override.GetTimeout()).(*durationpb.Duration)
	}

	return out
}

// ResolveTransport validates an obsv1.Otlp proto message into runtime exporter settings.
func ResolveTransport(cfg *obsv1.Otlp) (Transport, error) {
	if cfg == nil {
		return Transport{}, fmt.Errorf("otlp config is required")
	}
	if err := cfg.Apply(); err != nil {
		return Transport{}, err
	}

	endpoint := strings.TrimSpace(cfg.GetEndpoint())
	if endpoint == "" {
		return Transport{}, fmt.Errorf("otlp endpoint is required")
	}

	tlsEnabled := cfg.GetTls().GetEnable()
	if cfg.GetInsecure() && tlsEnabled {
		return Transport{}, fmt.Errorf("otlp config cannot enable insecure transport and tls at the same time")
	}

	out := Transport{
		Endpoint: endpoint,
		Protocol: cfg.GetProtocol(),
		Insecure: cfg.GetInsecure(),
	}

	if strings.Contains(endpoint, "://") {
		u, err := url.Parse(endpoint)
		if err != nil || u.Host == "" {
			return Transport{}, fmt.Errorf("otlp endpoint %q is not a valid URL", endpoint)
		}
		switch u.Scheme {
		case "http":
			if tlsEnabled {
				return Transport{}, fmt.Errorf("otlp config cannot enable tls with http endpoint")
			}
			out.Insecure = true
		case "https":
			if cfg.GetInsecure() {
				return Transport{}, fmt.Errorf("otlp config cannot enable insecure transport with https endpoint")
			}
		default:
			return Transport{}, fmt.Errorf("otlp endpoint scheme %q is unsupported (want http or https)", u.Scheme)
		}
		out.IsURL = true
	}

	if tlsEnabled {
		tlsCfg, err := svrtls.BuildClientTLS(cfg.GetTls())
		if err != nil {
			return Transport{}, err
		}
		out.TLSConfig = tlsCfg
	}

	if len(cfg.GetHeaders()) > 0 {
		headers := make(map[string]string, len(cfg.GetHeaders()))
		for k, v := range cfg.GetHeaders() {
			key := strings.TrimSpace(k)
			if key == "" {
				return Transport{}, fmt.Errorf("otlp header key must not be empty")
			}
			headers[key] = strings.TrimSpace(v)
		}
		out.Headers = headers
	}

	if timeout := cfg.GetTimeout(); timeout != nil {
		out.Timeout = timeout.AsDuration()
	}

	return out, nil
}

// WithShutdownTimeout applies a fallback deadline when ctx has none, so exporter flush cannot hang indefinitely.
func WithShutdownTimeout(ctx context.Context, d time.Duration) (context.Context, context.CancelFunc) {
	if _, hasDeadline := ctx.Deadline(); hasDeadline {
		return ctx, func() {}
	}
	return context.WithTimeout(ctx, d)
}

// GRPCBuilders binds signal-specific OTLP gRPC exporter option constructors.
type GRPCBuilders[O any] struct {
	Endpoint    func(string) O
	EndpointURL func(string) O
	Insecure    func() O
	TLS         func(credentials.TransportCredentials) O
	Headers     func(map[string]string) O
	Timeout     func(time.Duration) O
}

// HTTPBuilders binds signal-specific OTLP HTTP exporter option constructors.
type HTTPBuilders[O any] struct {
	Endpoint    func(string) O
	EndpointURL func(string) O
	Insecure    func() O
	TLS         func(*stdtls.Config) O
	Headers     func(map[string]string) O
	Timeout     func(time.Duration) O
}

// BuildGRPCOptions maps a validated Transport into signal-specific OTLP gRPC options.
func BuildGRPCOptions[O any](t Transport, b GRPCBuilders[O]) []O {
	opts := buildCommonOptions(t, b.Endpoint, b.EndpointURL, b.Insecure, b.Headers, b.Timeout)
	if t.TLSConfig != nil {
		opts = append(opts, b.TLS(credentials.NewTLS(t.TLSConfig)))
	}
	return opts
}

// BuildHTTPOptions maps a validated Transport into signal-specific OTLP HTTP options.
func BuildHTTPOptions[O any](t Transport, b HTTPBuilders[O]) []O {
	opts := buildCommonOptions(t, b.Endpoint, b.EndpointURL, b.Insecure, b.Headers, b.Timeout)
	if t.TLSConfig != nil {
		opts = append(opts, b.TLS(t.TLSConfig))
	}
	return opts
}

func buildCommonOptions[O any](
	t Transport,
	endpoint func(string) O,
	endpointURL func(string) O,
	insecure func() O,
	headers func(map[string]string) O,
	timeout func(time.Duration) O,
) []O {
	var opts []O
	if t.IsURL {
		opts = append(opts, endpointURL(t.Endpoint))
	} else {
		opts = append(opts, endpoint(t.Endpoint))
		if t.Insecure {
			opts = append(opts, insecure())
		}
	}
	if len(t.Headers) > 0 {
		opts = append(opts, headers(t.Headers))
	}
	if t.Timeout > 0 {
		opts = append(opts, timeout(t.Timeout))
	}
	return opts
}
