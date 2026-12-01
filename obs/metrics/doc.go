// Package metrics builds the Servora metrics runtime.
//
// The runtime uses OpenTelemetry metrics as the instrumentation API and
// supports Prometheus scrape (/metrics) and OTLP push independently or
// simultaneously. Service identity belongs to the shared OTel Resource built
// from bootstrap app fields; Meter names are instrumentation scopes and should
// normally be Go import paths.
//
// Servora uses a private Prometheus registry for its scrape handler. Metrics
// registered only on the Prometheus default registry, for example through
// promauto.New*, do not automatically appear in Servora /metrics or OTLP push.
// Business code that wants custom metrics should create OTel instruments from
// Metrics.Meter(name).
package metrics
