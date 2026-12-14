package config

import (
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	bootstrapv1 "github.com/Servora-Kit/servora/api/go/servora/bootstrap/v1"
	etcdcfgv1 "github.com/Servora-Kit/servora/api/go/servora/config/etcd/v1"
	clickhousev1 "github.com/Servora-Kit/servora/api/go/servora/infra/clickhouse/v1"
	dbv1 "github.com/Servora-Kit/servora/api/go/servora/infra/db/v1"
	kafkav1 "github.com/Servora-Kit/servora/api/go/servora/infra/kafka/v1"
	mailv1 "github.com/Servora-Kit/servora/api/go/servora/infra/mail/v1"
	openfgav1 "github.com/Servora-Kit/servora/api/go/servora/infra/openfga/v1"
	obsv1 "github.com/Servora-Kit/servora/api/go/servora/obs/v1"
	apidocsv1 "github.com/Servora-Kit/servora/api/go/servora/transport/http/apidocs/v1"
	corsv1 "github.com/Servora-Kit/servora/api/go/servora/transport/http/cors/v1"
	serverv1 "github.com/Servora-Kit/servora/api/go/servora/transport/server/v1"
	kconfig "github.com/go-kratos/kratos/v3/config"
)

type staticSource struct {
	kvs   []*kconfig.KeyValue
	close func() error
}

func (s *staticSource) Load() ([]*kconfig.KeyValue, error) {
	return s.kvs, nil
}

func (s *staticSource) Watch() (kconfig.Watcher, error) {
	return noopWatcher{stopCh: make(chan struct{})}, nil
}

func (s *staticSource) Close() error {
	if s.close != nil {
		return s.close()
	}
	return nil
}

type noopWatcher struct {
	stopCh chan struct{}
}

func (w noopWatcher) Next() ([]*kconfig.KeyValue, error) {
	<-w.stopCh
	return nil, errWatcherStopped
}

func (w noopWatcher) Stop() error {
	select {
	case <-w.stopCh:
	default:
		close(w.stopCh)
	}
	return nil
}

var errWatcherStopped = errors.New("watcher stopped")

func writeYAML(t *testing.T, content string) string {
	t.Helper()
	p := filepath.Join(t.TempDir(), "bootstrap.yaml")
	if err := os.WriteFile(p, []byte(content), 0o600); err != nil {
		t.Fatalf("write yaml: %v", err)
	}
	return p
}

func TestLoadAndScan_SingleFileAndDirectory(t *testing.T) {
	path := writeYAML(t, `
app:
  name: from-file
server:
  http:
    listen:
      addr: ":8080"
  grpc:
    listen:
      addr: ":9090"
`)
	cfg, err := Load(path)
	if err != nil {
		t.Fatalf("Load() error = %v", err)
	}
	defer func() { _ = cfg.Close() }()

	app := &bootstrapv1.App{}
	srv := &serverv1.Server{}
	if err := Scan(cfg, app, srv); err != nil {
		t.Fatalf("Scan() error = %v", err)
	}
	if app.GetName() != "from-file" {
		t.Fatalf("app.name = %q, want from-file", app.GetName())
	}
	if srv.GetHttp().GetListen().GetNetwork() != "tcp" || srv.GetHttp().GetListen().GetAddr() != ":8080" {
		t.Fatalf("server.http.listen = %+v", srv.GetHttp().GetListen())
	}

	dir := t.TempDir()
	if err := os.WriteFile(filepath.Join(dir, "01-app.yaml"), []byte("app:\n  name: from-dir\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(dir, "02-cors.yaml"), []byte("cors:\n  enable: true\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	dirCfg, err := Load(dir)
	if err != nil {
		t.Fatalf("Load(dir) error = %v", err)
	}
	defer func() { _ = dirCfg.Close() }()

	dirApp := &bootstrapv1.App{}
	cors := &corsv1.CORS{}
	if err := Scan(dirCfg, dirApp, cors); err != nil {
		t.Fatalf("Scan(dir) error = %v", err)
	}
	if dirApp.GetName() != "from-dir" || !cors.GetEnable() || cors.GetMaxAge().AsDuration() != 24*time.Hour {
		t.Fatalf("unexpected merged sections: app=%v cors=%v", dirApp, cors)
	}
}

func TestLoad_RemoteSourceFailFastDormantAndEnvExpansion(t *testing.T) {
	t.Run("unregistered driver fails fast", func(t *testing.T) {
		path := writeYAML(t, "source:\n  etcd:\n    key: /svc.yaml\n")
		_, err := Load(path)
		if err == nil || !strings.Contains(err.Error(), "source.etcd is configured") {
			t.Fatalf("expected fail-fast error for missing driver, got %v", err)
		}
	})

	t.Run("multiple configured source drivers rejected", func(t *testing.T) {
		path := writeYAML(t, "source:\n  etcd:\n    key: /a\n  consul:\n    key: b\n")
		_, err := Load(path,
			WithRemoteSource(
				SourceDriver{Name: "etcd", Build: func(kconfig.Value) (kconfig.Source, error) { return nil, nil }},
				SourceDriver{Name: "consul", Build: func(kconfig.Value) (kconfig.Source, error) { return nil, nil }},
			),
		)
		if err == nil || !strings.Contains(err.Error(), "multiple drivers configured (consul, etcd)") {
			t.Fatalf("expected ambiguity error, got %v", err)
		}
	})

	t.Run("registered driver stays dormant when source section omitted", func(t *testing.T) {
		called := false
		path := writeYAML(t, "app:\n  name: local.service\n")
		cfg, err := Load(path, WithRemoteSource(SourceDriver{
			Name: "etcd",
			Build: func(kconfig.Value) (kconfig.Source, error) {
				called = true
				return nil, nil
			},
		}))
		if err != nil {
			t.Fatalf("Load() error = %v", err)
		}
		_ = cfg.Close()
		if called {
			t.Fatal("driver Build must not be called when source section is omitted")
		}
	})

	t.Run("stage 1 expands env vars inside source section and overlays remote config", func(t *testing.T) {
		t.Setenv("TEST_ETCD_ENDPOINTS", "10.0.0.8:2379")
		path := writeYAML(t, `
app:
  name: local-name
source:
  etcd:
    client:
      endpoints:
        - "${TEST_ETCD_ENDPOINTS:127.0.0.1:2379}"
    key: "/app/prod.yaml"
`)
		var gotEndpoint, gotKey string
		var remoteClosed int
		cfg, err := Load(path, WithRemoteSource(SourceDriver{
			Name: "etcd",
			Build: func(val kconfig.Value) (kconfig.Source, error) {
				srcCfg := &etcdcfgv1.Source{}
				if err := val.Scan(srcCfg); err != nil {
					return nil, err
				}
				if err := srcCfg.Apply(); err != nil {
					return nil, err
				}
				gotEndpoint = srcCfg.GetClient().GetEndpoints()[0]
				gotKey = srcCfg.GetKey()
				return &staticSource{
					kvs: []*kconfig.KeyValue{{
						Key:    "remote.yaml",
						Format: "yaml",
						Value:  []byte("app:\n  name: remote-name\n"),
					}},
					close: func() error {
						remoteClosed++
						return nil
					},
				}, nil
			},
		}))
		if err != nil {
			t.Fatalf("Load() error = %v", err)
		}
		if gotEndpoint != "10.0.0.8:2379" || gotKey != "/app/prod.yaml" {
			t.Fatalf("stage-1 source config = (%q, %q)", gotEndpoint, gotKey)
		}

		app := &bootstrapv1.App{}
		if err := Scan(cfg, app); err != nil {
			t.Fatalf("Scan() error = %v", err)
		}
		if app.GetName() != "remote-name" {
			t.Fatalf("app.name = %q, want remote-name", app.GetName())
		}

		if err := cfg.Close(); err != nil {
			t.Fatalf("Close() error = %v", err)
		}
		if err := cfg.Close(); err != nil {
			t.Fatalf("second Close() error = %v", err)
		}
		if remoteClosed != 1 {
			t.Fatalf("remoteClosed = %d, want 1", remoteClosed)
		}
	})
}

func TestLoadedConfigClosesWatcherBeforeRemoteSourceOnce(t *testing.T) {
	var order []string
	watchErr, sourceErr := errors.New("watcher close"), errors.New("source close")
	c := &loadedConfig{
		Config: recordingConfig{close: func() error {
			order = append(order, "watcher")
			return watchErr
		}},
		source: &staticSource{close: func() error {
			order = append(order, "source")
			return sourceErr
		}},
	}
	for range 2 {
		err := c.Close()
		if !errors.Is(err, watchErr) || !errors.Is(err, sourceErr) {
			t.Fatalf("Close error = %v, want both errors", err)
		}
	}
	if len(order) != 2 || order[0] != "watcher" || order[1] != "source" {
		t.Fatalf("Close order = %v, want watcher then source once", order)
	}
}

type recordingConfig struct {
	kconfig.Config
	close func() error
}

func (c recordingConfig) Close() error { return c.close() }

func TestScan_SectionKeysMissingAndErrors(t *testing.T) {
	if got := sectionKey(&apidocsv1.APIDocs{}); got != "api_docs" {
		t.Fatalf("sectionKey(APIDocs) = %q, want api_docs", got)
	}
	if got := sectionKey(&corsv1.CORS{}); got != "cors" {
		t.Fatalf("sectionKey(CORS) = %q, want cors", got)
	}
	if got := sectionKey(&obsv1.Observability{}); got != "obs" {
		t.Fatalf("sectionKey(Observability) = %q, want obs", got)
	}
	if got := sectionKey(&openfgav1.OpenFGA{}); got != "openfga" {
		t.Fatalf("sectionKey(OpenFGA) = %q, want openfga", got)
	}
	if got := sectionKey(&clickhousev1.ClickHouse{}); got != "clickhouse" {
		t.Fatalf("sectionKey(ClickHouse) = %q, want clickhouse", got)
	}

	if err := Scan(nil); err == nil || !strings.Contains(err.Error(), "nil config") {
		t.Fatalf("nil config error = %v", err)
	}

	cfg, err := Load(writeYAML(t, "obs:\n  trace:\n    enable: true\n"))
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = cfg.Close() }()

	if err := Scan(cfg, nil); err == nil || !strings.Contains(err.Error(), "target[0]: nil") {
		t.Fatalf("nil target error = %v", err)
	}
	var typedNil *corsv1.CORS
	if err := Scan(cfg, typedNil); err == nil || !strings.Contains(err.Error(), "typed nil") {
		t.Fatalf("typed nil error = %v", err)
	}

	cors := &corsv1.CORS{Enable: true}
	obs := &obsv1.Observability{}
	if err := Scan(cfg, cors, obs); err != nil {
		t.Fatalf("Scan() error = %v", err)
	}
	if cors.MaxAge != nil {
		t.Fatalf("missing cors section unexpectedly applied defaults: %v", cors.MaxAge)
	}
	if !obs.GetTrace().GetEnable() {
		t.Fatalf("obs section via section_key='obs' was not loaded: %v", obs)
	}

	badTypeCfg, err := Load(writeYAML(t, "cors: 42\n"))
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = badTypeCfg.Close() }()
	if err := Scan(badTypeCfg, &corsv1.CORS{}); err == nil || !strings.Contains(err.Error(), `section "cors"`) {
		t.Fatalf("expected section type error, got %v", err)
	}

	badRuleCfg, err := Load(writeYAML(t, "obs:\n  log:\n    backends:\n      - file: {}\n"))
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = badRuleCfg.Close() }()
	if err := Scan(badRuleCfg, &obsv1.Observability{}); err == nil || !strings.Contains(err.Error(), "path") {
		t.Fatalf("expected missing required file path error, got %v", err)
	}

	infraCfg, err := Load(writeYAML(t, `
database:
  dsn: "postgres://postgres:secret@127.0.0.1:5432/app?sslmode=disable"
clickhouse:
  addrs:
    - "127.0.0.1:9000"
  compression: COMPRESSION_LZ4HC
kafka:
  brokers:
    - "127.0.0.1:9092"
  required_acks: REQUIRED_ACKS_NONE
  compression: COMPRESSION_ZSTD
  sasl:
    mechanism: MECHANISM_SCRAM_SHA_256
    username: alice
    password: kafka-secret-password
mail:
  smtp:
    host: smtp.example.com
    password: smtp-secret-password
`))
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = infraCfg.Close() }()

	dbTarget := &dbv1.Database{}
	chTarget := &clickhousev1.ClickHouse{}
	kafkaTarget := &kafkav1.Kafka{}
	mailTarget := &mailv1.Mail{}
	if err := Scan(infraCfg, dbTarget, chTarget, kafkaTarget, mailTarget); err != nil {
		t.Fatalf("Scan(infra sections) error = %v", err)
	}
	if chTarget.GetCompression() != clickhousev1.Compression_COMPRESSION_LZ4HC {
		t.Fatalf("clickhouse.compression = %v, want COMPRESSION_LZ4HC", chTarget.GetCompression())
	}
	if kafkaTarget.GetRequiredAcks() != kafkav1.RequiredAcks_REQUIRED_ACKS_NONE || kafkaTarget.GetCompression() != kafkav1.Compression_COMPRESSION_ZSTD {
		t.Fatalf("unexpected kafka enums: acks=%v compression=%v", kafkaTarget.GetRequiredAcks(), kafkaTarget.GetCompression())
	}
	if redacted := dbTarget.Redact(); strings.Contains(redacted, "secret") {
		t.Fatalf("Database.Redact() leaked dsn: %s", redacted)
	}
	if redacted := kafkaTarget.Redact(); strings.Contains(redacted, "kafka-secret-password") {
		t.Fatalf("Kafka.Redact() leaked sasl password: %s", redacted)
	}
	if redacted := mailTarget.Redact(); strings.Contains(redacted, "smtp-secret-password") {
		t.Fatalf("Mail.Redact() leaked smtp password: %s", redacted)
	}
}
