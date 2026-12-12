// Package nacos 提供基于 nacos-sdk-go/v2 IConfigClient 的远端配置中心 Source 与显式驱动注入选项。
package nacos

import (
	"context"
	"errors"
	"fmt"
	"path/filepath"
	"strings"
	"sync"

	nacoscfgv1 "github.com/Servora-Kit/servora/api/go/servora/config/nacos/v1"
	svrconfig "github.com/Servora-Kit/servora/config"
	infranacos "github.com/Servora-Kit/servora/infra/nacos"
	kconfig "github.com/go-kratos/kratos/v3/config"
	"github.com/nacos-group/nacos-sdk-go/v2/clients/config_client"
	"github.com/nacos-group/nacos-sdk-go/v2/vo"
	"google.golang.org/protobuf/proto"
)

// Name 是 YAML source.<Name> 对应的固定驱动名称。
const Name = "nacos"

// Option 配置编程式构造的 Nacos v2 配置源。
type Option func(*options)

type options struct {
	group  string
	dataID string
	format string
}

// WithGroup 指定 Nacos 配置分组（默认 DEFAULT_GROUP）。
func WithGroup(group string) Option {
	return func(o *options) { o.group = group }
}

// WithDataID 指定 Nacos 配置集 Data ID（默认 config.yaml）。
func WithDataID(dataID string) Option {
	return func(o *options) { o.dataID = dataID }
}

// WithFormat 显式指定内容格式（如 yaml、json；留空从 Data ID 扩展名推导）。
func WithFormat(format string) Option {
	return func(o *options) { o.format = format }
}

// Driver 返回供 config.WithRemoteSource / bootstrap.WithConfigSource 使用的显式驱动定义。
func Driver() svrconfig.SourceDriver {
	return svrconfig.SourceDriver{
		Name: Name,
		Build: func(val kconfig.Value) (kconfig.Source, error) {
			cfg := &nacoscfgv1.Source{}
			if err := val.Scan(cfg); err != nil {
				return nil, err
			}
			return NewSource(cfg)
		},
	}
}

// NewSource 从 Proto 配置校验并创建 Nacos v2 远端配置源；当 enable 显式为 false 时返回 (nil, nil)。
func NewSource(cfg *nacoscfgv1.Source) (kconfig.Source, error) {
	if cfg == nil {
		return nil, errors.New("config/nacos: config is nil")
	}
	if cfg.Enable != nil && !*cfg.Enable {
		return nil, nil
	}
	cloned := proto.Clone(cfg).(*nacoscfgv1.Source)
	if err := cloned.Apply(); err != nil {
		return nil, fmt.Errorf("config/nacos: config: %w", err)
	}

	client, err := infranacos.NewConfigClient(cloned.GetClient())
	if err != nil {
		return nil, fmt.Errorf("config/nacos: %w", err)
	}

	src, err := New(
		client,
		WithGroup(cloned.GetGroup()),
		WithDataID(cloned.GetDataId()),
		WithFormat(cloned.GetFormat()),
	)
	if err != nil {
		client.CloseClient()
		return nil, err
	}
	src.(*source).ownsClient = true
	return src, nil
}

// New 基于外部提供的 Nacos v2 IConfigClient 构造 Kratos 配置源（借用客户端，Close 不关闭外部 client）。
func New(client config_client.IConfigClient, opts ...Option) (kconfig.Source, error) {
	if client == nil {
		return nil, errors.New("config/nacos: client is nil")
	}
	o := options{
		group:  "DEFAULT_GROUP",
		dataID: "config.yaml",
	}
	for _, opt := range opts {
		if opt != nil {
			opt(&o)
		}
	}
	group := strings.TrimSpace(o.group)
	if group == "" {
		return nil, errors.New("config/nacos: group is empty")
	}
	dataID := strings.TrimSpace(o.dataID)
	if dataID == "" {
		return nil, errors.New("config/nacos: data_id is empty")
	}
	return &source{
		client: client,
		group:  group,
		dataID: dataID,
		format: resolveFormat(dataID, o.format),
	}, nil
}

func resolveFormat(dataID, explicit string) string {
	if f := strings.TrimPrefix(strings.ToLower(strings.TrimSpace(explicit)), "."); f != "" {
		return f
	}
	if ext := strings.TrimPrefix(strings.ToLower(filepath.Ext(dataID)), "."); ext != "" {
		return ext
	}
	return "yaml"
}

type source struct {
	client     config_client.IConfigClient
	group      string
	dataID     string
	format     string
	ownsClient bool
	closeOnce  sync.Once
}

func (s *source) Load() ([]*kconfig.KeyValue, error) {
	content, err := s.client.GetConfig(vo.ConfigParam{
		DataId: s.dataID,
		Group:  s.group,
	})
	if err != nil {
		return nil, fmt.Errorf("config/nacos: get config (group=%s, data_id=%s): %w", s.group, s.dataID, err)
	}
	return []*kconfig.KeyValue{{
		Key:    s.dataID,
		Value:  []byte(content),
		Format: s.format,
	}}, nil
}

func (s *source) Watch() (kconfig.Watcher, error) {
	ctx, cancel := context.WithCancel(context.Background())
	w := &watcher{
		source:  s,
		ctx:     ctx,
		cancel:  cancel,
		changes: make(chan string, 1),
	}
	err := s.client.ListenConfig(vo.ConfigParam{
		DataId: s.dataID,
		Group:  s.group,
		OnChange: func(_, _, _, data string) {
			w.notify(data)
		},
	})
	if err != nil {
		cancel()
		return nil, fmt.Errorf("config/nacos: listen config (group=%s, data_id=%s): %w", s.group, s.dataID, err)
	}
	return w, nil
}

func (s *source) Close() error {
	s.closeOnce.Do(func() {
		if s.ownsClient {
			s.client.CloseClient()
		}
	})
	return nil
}

// watcher 使用容量为 1 的永不 close 缓冲 channel 合并最新变更快照，
// 避免并发 OnChange 与 Stop 交错时向已关闭 channel 发送导致 panic。
type watcher struct {
	source   *source
	ctx      context.Context
	cancel   context.CancelFunc
	changes  chan string
	stopOnce sync.Once
	stopErr  error
}

func (w *watcher) notify(data string) {
	select {
	case <-w.ctx.Done():
		return
	default:
	}
	for {
		select {
		case w.changes <- data:
			return
		case <-w.changes:
		case <-w.ctx.Done():
			return
		}
	}
}

func (w *watcher) Next() ([]*kconfig.KeyValue, error) {
	if err := w.ctx.Err(); err != nil {
		return nil, err
	}
	select {
	case <-w.ctx.Done():
		return nil, w.ctx.Err()
	case data := <-w.changes:
		return []*kconfig.KeyValue{{
			Key:    w.source.dataID,
			Value:  []byte(data),
			Format: w.source.format,
		}}, nil
	}
}

func (w *watcher) Stop() error {
	w.stopOnce.Do(func() {
		w.cancel()
		w.stopErr = w.source.client.CancelListenConfig(vo.ConfigParam{
			DataId: w.source.dataID,
			Group:  w.source.group,
		})
	})
	return w.stopErr
}
