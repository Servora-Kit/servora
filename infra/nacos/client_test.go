package nacos

import (
	"path/filepath"
	"strings"
	"testing"

	nacosv1 "github.com/Servora-Kit/servora/api/go/servora/infra/nacos/v1"
	"google.golang.org/protobuf/proto"
)

func TestBuildClientParam_ValidationAndDefaults(t *testing.T) {
	t.Parallel()

	if _, err := BuildClientParam(nil); err == nil || !strings.Contains(err.Error(), "config is nil") {
		t.Fatalf("nil config error = %v", err)
	}
	if _, err := BuildClientParam(&nacosv1.Nacos{}); err == nil || !strings.Contains(err.Error(), "addr is required") {
		t.Fatalf("missing addr error = %v", err)
	}
	if _, err := BuildClientParam(&nacosv1.Nacos{Addr: proto.String("127.0.0.1"), Port: proto.Uint64(70000)}); err == nil {
		t.Fatal("expected out-of-range port error")
	}

	tmp := t.TempDir()
	param, err := BuildClientParam(&nacosv1.Nacos{
		Addr:      proto.String("nacos.internal"),
		Namespace: "prod-ns",
		LogDir:    proto.String(filepath.Join(tmp, "log")),
		CacheDir:  proto.String(filepath.Join(tmp, "cache")),
	})
	if err != nil {
		t.Fatalf("BuildClientParam() error = %v", err)
	}
	if len(param.ServerConfigs) != 1 || param.ServerConfigs[0].IpAddr != "nacos.internal" || param.ServerConfigs[0].Port != 8848 {
		t.Fatalf("unexpected ServerConfigs: %+v", param.ServerConfigs)
	}
	if param.ClientConfig.NamespaceId != "prod-ns" || param.ClientConfig.TimeoutMs != 5000 {
		t.Fatalf("unexpected ClientConfig: %+v", param.ClientConfig)
	}
}
