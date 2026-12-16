// Package redis 将 servora.infra.redis.v1.Redis 配置转换为官方 go-redis 客户端（含 TLS 与 Ping 探活），并提供基于 SET NX + Lua 的通用分布式锁，不二次封装 KV 读写方法。
package redis

import (
	"context"
	"errors"
	"fmt"
	"net"
	"strings"

	redispb "github.com/Servora-Kit/servora/api/go/servora/infra/redis/v1"
	svrtls "github.com/Servora-Kit/servora/security/tls"
	goredis "github.com/redis/go-redis/v9"
	"google.golang.org/protobuf/proto"
)

// NewOptional constructs an optional Redis client from the shared Redis configuration.
//
// Return semantics:
//   - (nil, noop, nil) — Redis is not configured (cfg nil or blank addr).
//   - (nil, nil, err) — invalid configuration or connection failure.
//   - (client, cleanup, nil) — connected successfully; caller invokes cleanup on shutdown.
func NewOptional(cfg *redispb.Redis) (*goredis.Client, func(), error) {
	if cfg == nil || strings.TrimSpace(cfg.GetAddr()) == "" {
		return nil, func() {}, nil
	}
	return New(cfg)
}

// New creates a Redis client from the shared Redis configuration, verifies the connection, and returns cleanup.
func New(cfg *redispb.Redis) (*goredis.Client, func(), error) {
	if cfg == nil {
		return nil, nil, errors.New("redis config is nil")
	}
	cloned := proto.Clone(cfg).(*redispb.Redis)
	if err := cloned.Apply(); err != nil {
		return nil, nil, fmt.Errorf("redis: config: %w", err)
	}

	var serverName string
	if cloned.GetTls().GetEnable() {
		host, _, err := net.SplitHostPort(cloned.GetAddr())
		if err != nil || host == "" {
			return nil, nil, fmt.Errorf("redis TLS requires addr in host:port form: %q", cloned.GetAddr())
		}
		serverName = host
	}
	tlsConfig, err := svrtls.BuildClientTLSForServer(cloned.GetTls(), serverName)
	if err != nil {
		return nil, nil, fmt.Errorf("build redis TLS config: %w", err)
	}

	rdb := goredis.NewClient(&goredis.Options{
		Network:      cloned.GetNetwork(),
		Addr:         cloned.GetAddr(),
		Username:     cloned.GetUserName(),
		Password:     cloned.GetPassword(),
		DB:           int(cloned.GetDb()),
		DialTimeout:  cloned.GetDialTimeout().AsDuration(),
		ReadTimeout:  cloned.GetReadTimeout().AsDuration(),
		WriteTimeout: cloned.GetWriteTimeout().AsDuration(),
		TLSConfig:    tlsConfig,
	})

	pingCtx := context.Background()
	var cancel context.CancelFunc
	if d := rdb.Options().DialTimeout; d > 0 {
		pingCtx, cancel = context.WithTimeout(pingCtx, d)
		defer cancel()
	}
	if err := rdb.Ping(pingCtx).Err(); err != nil {
		_ = rdb.Close()
		return nil, nil, fmt.Errorf("redis ping: %w", err)
	}

	return rdb, func() { _ = rdb.Close() }, nil
}
