# TODO

## 移除 Kratos HTTP 流（SSE / WebSocket）断连与优雅停机取消信号过渡垫片

- **关联文件**：
  - [`transport/server/http/stream.go`](transport/server/http/stream.go)（`newServerStreamFilter`、`StreamContext`）
  - [`transport/server/http/stream_test.go`](transport/server/http/stream_test.go)
  - [`transport/server/http/server.go`](transport/server/http/server.go)（`NewServer` 默认挂载 `newServerStreamFilter` 与 `srv.RegisterOnShutdown`）
- **上游 PR / 待提事项**：
  - 客户端断连信号：<https://github.com/go-kratos/kratos/pull/3912>
  - 服务端优雅停机（`http.Server.Shutdown`）长流取消信号：待向上游 `kratos` `transport/http` 补充 `RegisterOnShutdown` 流取消通知（可并入 `#3912` 或单独提 PR）
- **背景与根因**：
  - 在 `github.com/go-kratos/kratos/v3@v3.0.0` 中，`transport/http/server.go` 的 `Server.filter()` 会先使用 `context.WithTimeout(req.Context(), s.timeout)` 包装原始请求上下文并覆盖回 `req`。
  - 随后 `transport/http/stream.go` 的 `NewServerSentEventServerStream`、`NewWebSocketServerStream` 及 `serverStream.SetContext` 为避免长连接流被一元请求超时（`s.timeout`）中断，调用了 `context.WithoutCancel(ctx)`，导致 `stream.Context().Done()` 恒为 `nil`：
    1. **客户端断连不可感知**：当服务端流（如日志订阅或异步操作进度推送）处于静默等待期时，客户端关闭连接后服务端无法通过 `<-stream.Context().Done()` 感知断连。
    2. **服务端停机阻塞挂起**：标准库 `http.Server.Shutdown` 不会主动取消在途连接的 `req.Context()`，而是约定通过 `http.Server.RegisterOnShutdown` 通知长连接协议自行收尾；由于 Kratos `App` 默认 `stopTimeout == 0` 且未在 `transport/http` 注册 `RegisterOnShutdown` 取消活跃 `serverStream`，任何阻塞等待 `<-stream.Context().Done()` 的静默 SSE / WebSocket 流都会导致进程在优雅停机阶段永久挂起直至被强杀。
- **当前过渡方案**：
  - `svrhttp.NewServer` 在路由一元超时拦截器外侧默认挂载 `newServerStreamFilter` 保存底层 `r.Context()`，同时在 `srv.RegisterOnShutdown` 注册流停机取消回调（不取消普通一元请求的 `ctx`，保证在途短请求正常排空）。
  - `svrhttp.StreamContext(stream.Context())` 通过 `context.WithCancelCause` 与 `context.AfterFunc` 将「客户端连接断开」和「服务端 `Shutdown` 启动」两路取消通知合并绑定到流上下文上，同时完整保留中间件写入的键值；当检测到 `ctx.Done() != nil`（如 gRPC 服务端流）时直通 `context.WithCancel(ctx)`。
- **上游合入发版后的清理步骤**：
  1. 在 `go.mod` 中升级 `github.com/go-kratos/kratos/v3` 至包含客户端断连与 `RegisterOnShutdown` 流取消两项修复的正式版本；
  2. 将下游业务仓（如 `plateau` 的 `infra/lro` 与 `app/cloudrun`）中的 `svrhttp.StreamContext(stream.Context())` 迁回原生 `stream.Context()`；
  3. 删除 [`transport/server/http/server.go`](transport/server/http/server.go) 中的 `newServerStreamFilter` / `RegisterOnShutdown` 挂载，移除 `StreamContext` 过渡代码及对应单测（保留或按需评估 `SSEKeepAlive`），并移除本条目。

## 移除 Kratos gRPC 服务端流（Server Stream）中间件链过渡拦截器

- **关联文件**：
  - [`transport/server/grpc/stream.go`](transport/server/grpc/stream.go)（`newServerStreamInterceptor`）
  - [`transport/server/grpc/server.go`](transport/server/grpc/server.go)（`NewServer` 默认挂载 `kgrpc.StreamInterceptor`）
  - [`transport/server/grpc/server_test.go`](transport/server/grpc/server_test.go)
- **上游待提事项**：
  - 待向上游 `kratos` `transport/grpc` 修复服务端流中间件执行缺陷（`transport/grpc/interceptor.go` 的 `streamServerInterceptor` 调用 `middleware.Chain(next...)(h)` 时丢弃了错误返回值、未注入首帧请求消息，且在 `wrappedStream.SendMsg`/`RecvMsg` 中对每帧重复执行整条中间件链）。
- **当前过渡方案**：
  - `svrgrpc.NewServer` 通过 `kgrpc.StreamInterceptor(newServerStreamInterceptor(mws))` 对单请求服务端流（`!info.IsClientStream && info.IsServerStream`）预读首帧 `proto.Message` 请求体并完整执行一次 `middleware.Chain`，使 gRPC 服务端流与 HTTP SSE 流、一元 RPC 共享一致的认证、鉴权、参数校验、审计与可观测性中间件语义，无需在业务 `service` 层手动补偿流式鉴权。
- **上游合入发版后的清理步骤**：
  1. 升级 `github.com/go-kratos/kratos/v3` 至修复 gRPC 流中间件语义的正式版本；
  2. 切换为上游原生流中间件配置并删除 [`transport/server/grpc/stream.go`](transport/server/grpc/stream.go) 及本条目。
