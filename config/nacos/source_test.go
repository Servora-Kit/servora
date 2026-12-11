package nacos

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"sync/atomic"
	"testing"

	nacoscfgv1 "github.com/Servora-Kit/servora/api/go/servora/config/nacos/v1"
	svrconfig "github.com/Servora-Kit/servora/config"
	"github.com/nacos-group/nacos-sdk-go/v2/model"
	"github.com/nacos-group/nacos-sdk-go/v2/vo"
	"google.golang.org/protobuf/proto"
)

type fakeConfigClient struct {
	mu           sync.Mutex
	content      string
	getErr       error
	listenErr    error
	onChange     func(namespace, group, dataId, data string)
	cancelCalled atomic.Int32
	closeCalled  atomic.Int32
}

func (f *fakeConfigClient) GetConfig(vo.ConfigParam) (string, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	return f.content, f.getErr
}

func (f *fakeConfigClient) PublishConfig(vo.ConfigParam) (bool, error) { return true, nil }
func (f *fakeConfigClient) DeleteConfig(vo.ConfigParam) (bool, error)  { return true, nil }

func (f *fakeConfigClient) ListenConfig(p vo.ConfigParam) error {
	f.mu.Lock()
	defer f.mu.Unlock()
	if f.listenErr != nil {
		return f.listenErr
	}
	f.onChange = p.OnChange
	return nil
}

func (f *fakeConfigClient) CancelListenConfig(vo.ConfigParam) error {
	f.cancelCalled.Add(1)
	return nil
}

func (f *fakeConfigClient) SearchConfig(vo.SearchConfigParam) (*model.ConfigPage, error) {
	return nil, nil
}

func (f *fakeConfigClient) CloseClient() {
	f.closeCalled.Add(1)
}

func (f *fakeConfigClient) fireChange(data string) {
	f.mu.Lock()
	cb := f.onChange
	f.mu.Unlock()
	if cb != nil {
		cb("ns", "DEFAULT_GROUP", "service.json", data)
	}
}

func TestSource_LoadWatchConcurrentNotifyAndStop(t *testing.T) {
	t.Parallel()

	cli := &fakeConfigClient{content: `{"app":{"name":"v1"}}`}
	src, err := New(cli, WithGroup("PROD_GROUP"), WithDataID("service.json"))
	if err != nil {
		t.Fatalf("New() error = %v", err)
	}

	kvs, err := src.Load()
	if err != nil {
		t.Fatalf("Load() error = %v", err)
	}
	if len(kvs) != 1 || kvs[0].Format != "json" || string(kvs[0].Value) != `{"app":{"name":"v1"}}` {
		t.Fatalf("unexpected kvs: %+v", kvs)
	}

	w, err := src.Watch()
	if err != nil {
		t.Fatalf("Watch() error = %v", err)
	}

	// 快速连续推送多次变更，验证最新快照合并且不阻塞回调线程。
	cli.fireChange(`{"app":{"name":"v2"}}`)
	cli.fireChange(`{"app":{"name":"v3"}}`)

	nextKVs, err := w.Next()
	if err != nil {
		t.Fatalf("Next() error = %v", err)
	}
	if len(nextKVs) != 1 || string(nextKVs[0].Value) != `{"app":{"name":"v3"}}` {
		t.Fatalf("expected coalesced v3 snapshot, got %+v", nextKVs)
	}

	// 并发触发 OnChange 与 Stop，在 -race 下验证无 channel panic 或数据竞争。
	var wg sync.WaitGroup
	for range 8 {
		wg.Go(func() {
			for range 32 {
				cli.fireChange(`{"app":{"name":"concurrent"}}`)
			}
		})
	}
	wg.Go(func() {
		_ = w.Stop()
		_ = w.Stop()
	})
	wg.Wait()

	if _, err := w.Next(); !errors.Is(err, context.Canceled) {
		t.Fatalf("Next() after Stop() = %v, want context.Canceled", err)
	}
	if cli.cancelCalled.Load() != 1 {
		t.Fatalf("CancelListenConfig calls = %d, want 1", cli.cancelCalled.Load())
	}

	// 借用客户端的 Close 不关闭外部 client；自有客户端仅关闭一次。
	_ = src.(interface{ Close() error }).Close()
	if cli.closeCalled.Load() != 0 {
		t.Fatalf("borrowed client CloseClient calls = %d, want 0", cli.closeCalled.Load())
	}

	owned, err := New(cli)
	if err != nil {
		t.Fatalf("New(owned) error = %v", err)
	}
	owned.(*source).ownsClient = true
	_ = owned.(*source).Close()
	_ = owned.(*source).Close()
	if cli.closeCalled.Load() != 1 {
		t.Fatalf("owned client CloseClient calls = %d, want 1", cli.closeCalled.Load())
	}
}

func TestNewSourceAndDriver_ValidationAndDormant(t *testing.T) {
	t.Parallel()

	if _, err := NewSource(nil); err == nil || !strings.Contains(err.Error(), "config is nil") {
		t.Fatalf("nil config error = %v", err)
	}
	if _, err := New(nil); err == nil || !strings.Contains(err.Error(), "client is nil") {
		t.Fatalf("nil client error = %v", err)
	}
	if _, err := New(&fakeConfigClient{}, WithGroup(" ")); err == nil {
		t.Fatal("expected empty group error")
	}
	if _, err := New(&fakeConfigClient{}, WithDataID(" ")); err == nil {
		t.Fatal("expected empty data_id error")
	}
	if got := resolveFormat("app-config", ""); got != "yaml" {
		t.Fatalf("resolveFormat fallback = %q, want yaml", got)
	}
	if got := resolveFormat("app-config", ".JSON"); got != "json" {
		t.Fatalf("resolveFormat explicit = %q, want json", got)
	}

	disabled, err := NewSource(&nacoscfgv1.Source{Enable: proto.Bool(false)})
	if err != nil || disabled != nil {
		t.Fatalf("disabled NewSource = (%v, %v), want (nil, nil)", disabled, err)
	}

	if _, err := NewSource(&nacoscfgv1.Source{}); err == nil || !strings.Contains(err.Error(), "client is required") {
		t.Fatalf("missing client error = %v", err)
	}

	yamlPath := filepath.Join(t.TempDir(), "bootstrap.yaml")
	if err := os.WriteFile(yamlPath, []byte("source:\n  nacos:\n    enable: false\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	cfg, err := svrconfig.Load(yamlPath, svrconfig.WithRemoteSource(Driver()))
	if err != nil {
		t.Fatalf("Load(enable=false) error = %v", err)
	}
	_ = cfg.Close()
}
