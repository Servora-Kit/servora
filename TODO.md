# TODO

## 移除 Kratos HTTP 流（SSE / WebSocket）客户端断连取消信号过渡垫片

- **关联文件**：
  - [`transport/server/http/stream.go`](transport/server/http/stream.go)（`requestDisconnectFilter`、`StreamContext`）
  - [`transport/server/http/stream_test.go`](transport/server/http/stream_test.go)
  - [`transport/server/http/server.go`](transport/server/http/server.go)（`NewServer` 默认追加 `requestDisconnectFilter`）
- **上游 PR**：<https://github.com/go-kratos/kratos/pull/3912>
- **背景与根因**：
  - 在 `github.com/go-kratos/kratos/v3@v3.0.0` 中，`transport/http/server.go` 的 `Server.filter()` 会先使用 `context.WithTimeout(req.Context(), s.timeout)` 包装原始请求上下文并覆盖回 `req`。
  - 随后 `transport/http/stream.go` 的 `NewServerSentEventServerStream`、`NewWebSocketServerStream` 及 `serverStream.SetContext` 为避免长连接流被一元请求超时（`s.timeout`）中断，调用了 `context.WithoutCancel(ctx)`。
  - 该操作在剥离一元超时的同时，一并剥离了底层 `net/http` 的 TCP 连接断开取消信号与 `Server.Shutdown` 信号，导致 `stream.Context().Done()` 恒为 `nil`。当服务端流（如日志监听或异步操作进度推送）处于无消息发送的静默等待期时，客户端关闭连接后服务端无法通过 `<-stream.Context().Done()` 感知断连并及时释放下游资源。
- **当前过渡方案**：
  - `svrhttp.NewServer` 在路由一元超时拦截器外侧默认挂载 `requestDisconnectFilter`，保存未附加一元超时的底层 `r.Context()`。
  - `svrhttp.StreamContext(stream.Context())` 通过 `context.WithCancelCause` 与 `context.AfterFunc` 将底层 HTTP 连接断开通知重新绑定到流上下文上，同时完整保留中间件写入的键值；且当检测到 `ctx.Done() != nil`（如 gRPC 服务端流，或未来已包含修复的 Kratos 版本）时自动直通 `context.WithCancel(ctx)`。
- **上游合入发版后的清理步骤**：
  1. 在 `go.mod` 中升级 `github.com/go-kratos/kratos/v3` 至包含该修复的正式版本；
  2. 将下游业务仓（如 `plateau` 的 `infra/lro` 与 `app/cloudrun`）中的 `svrhttp.StreamContext(stream.Context())` 迁回原生 `stream.Context()`；
  3. 删除 [`transport/server/http/server.go`](transport/server/http/server.go) 中的 `requestDisconnectFilter` 挂载及 [`transport/server/http/stream.go`](transport/server/http/stream.go)、[`transport/server/http/stream_test.go`](transport/server/http/stream_test.go)，并移除本条目。
