<p align="center">
  <img src="./docs/assets/logo.png" alt="Servora" width="720" />
</p>

<h1 align="center">Servora</h1>

<p align="center">
  声明是一切的契约
</p>

<p align="center">
  SERVORA = Servora Enables Reliable, Versioned, Observable Resource APIs
</p>

<p align="center">
  <a href="https://pkg.go.dev/github.com/Servora-Kit/servora"><img src="https://pkg.go.dev/badge/github.com/Servora-Kit/servora.svg" alt="Go Reference" /></a>
  <a href="https://github.com/Servora-Kit/servora/releases"><img src="https://img.shields.io/github/v/release/Servora-Kit/servora" alt="GitHub release" /></a>
  <a href="https://github.com/Servora-Kit/servora/actions/workflows/ci.yml"><img src="https://github.com/Servora-Kit/servora/actions/workflows/ci.yml/badge.svg?branch=main" alt="CI" /></a>
  <a href="./LICENSE"><img src="https://img.shields.io/github/license/Servora-Kit/servora" alt="License" /></a>
  <a href="https://deepwiki.com/Servora-Kit/servora"><img src="https://deepwiki.com/badge.svg" alt="Ask DeepWiki" /></a>
</p>

**Servora** 是一个以 ProtoBuf 为契约、高性能、模块化的 Go 快速开发框架。无论构建单体应用还是微服务项目，都能获得一致的契约驱动研发体验。

当前环境要求 **Go 1.27.3+** 与 **Git**。

## 快速开始🏃‍♂️

### 1. 30 秒创建并运行项目

无需 Docker 或外部数据库，4 条命令即可启动内置 `TodoList` 示例的服务端：

```bash
go install github.com/Servora-Kit/servora/cmd/sva@latest

sva new myapp          # 交互式选择单体 / 微服务布局（非交互可用: sva new myapp --layout monolith）
cd myapp
sva run --watch        # 编译并启动服务，源码变更自动热重载
```

启动后可直接体验：
- **Scalar API 文档与在线调试**：打开 `http://localhost:8000/docs`（REST 接口 `http://localhost:8000/v1/todos`，gRPC `:9000`）
- **启动前端联调（可选）**：另开终端执行 `pnpm install && pnpm --dir web run dev`（微服务布局为 `app/todo/web`），访问 `http://localhost:5173`

### 2. 新增第一个契约接口

首次执行代码生成前，可通过 [`mise`](https://mise.jdx.dev/) 在项目目录运行 `mise install` 一键安装固定版本的 `buf` 等工具（可运行 `sva doctor` 自检）：

```bash
sva add proto order/v1/order.proto        # 1. 生成 AIP-191 标准 Proto 契约
sva add server proto/order/v1/order.proto # 2. 生成或增量补齐 Service 实现骨架
sva gen                                   # 3. 一键生成 Go/TS SDK、配置、OpenAPI 与 Wire 装配
```

> 微服务布局（`micro`）下，可通过 `sva add service order` 新增独立服务并自动按端口段顺延分配端口。

### 3. 官方模板与生产参考架构

- **单体全栈模板**：[sva-layout-monolith](https://github.com/Servora-Kit/sva-layout-monolith)（根级 Go 服务 + `web/` 前端）
- **微服务全栈模板**：[sva-layout-micro](https://github.com/Servora-Kit/sva-layout-micro)（`app/<service>/{service,web}` 多应用工作区）
- **生产级参考架构**：[Plateau](https://github.com/HoronLee/plateau)（涵盖统一 OIDC 身份中心、OpenFGA 关系授权、CloudEvents 全链路审计、声明式 MCP、多租户控制面与 Kubernetes 原生编排）

## 特性✨

### 服务端

Servora 提供了极为方便的 HTTP、gRPC 服务端的浅层封装。`WithConfig` 直接接收从配置文件 scan 出来的 `serverv1.Server`，无需手工拼端口/网络/超时等参数。

```go
import (
    "log/slog"

    obsv1 "github.com/Servora-Kit/servora/api/go/servora/obs/v1"
    serverv1 "github.com/Servora-Kit/servora/api/go/servora/transport/server/v1"
    "github.com/Servora-Kit/servora/obs/metrics"
    svrgrpc "github.com/Servora-Kit/servora/transport/server/grpc"
    pb "myapp/api/gen/go/myapp/user/v1"
    kgrpc "github.com/go-kratos/kratos/v3/transport/grpc"
)

func NewGRPCServer(c *serverv1.Server, obs *obsv1.Observability, m *metrics.Metrics, l *slog.Logger, svc *UserService) (*kgrpc.Server, error) {
    return svrgrpc.NewServer(
        svrgrpc.WithConfig(c.GetGrpc()),
        svrgrpc.WithObservability(obs, m, l.With("scope", "myapp/server/grpc")),
        svrgrpc.WithServices(func(s *kgrpc.Server) {
            pb.RegisterUserServiceServer(s, svc)
        }),
    )
}
```

#### API 文档（Scalar）

通过现有 `svrhttp.WithConfig(c.Http)` 自动挂载 Scalar 文档，配置中显式开启即可：

```yaml
server:
  http:
    api_docs:
      enable: true
```

默认读取进程工作目录下的 `api/internal/assets/openapi.yaml`；访问 `/docs/` 查看文档，`/docs/openapi.yaml` 获取原文。未开启时不读取文件或暴露文档。

### 客户端

Servora 提供了极为方便的 HTTP、gRPC 客户端封装。`Dialer` 内置标准可观测中间件链、服务发现与按 `target` 共享底层连接通道，并在关闭时统一释放连接。

```go
import (
    "context"
    "log/slog"

    obsv1 "github.com/Servora-Kit/servora/api/go/servora/obs/v1"
    clientv1 "github.com/Servora-Kit/servora/api/go/servora/transport/client/v1"
    "github.com/Servora-Kit/servora/obs/metrics"
    clgrpc "github.com/Servora-Kit/servora/transport/client/grpc"
    pb "myapp/api/gen/go/myapp/user/v1"
    "github.com/go-kratos/kratos/v3/registry"
)

func CallUser(ctx context.Context, obs *obsv1.Observability, m *metrics.Metrics, l *slog.Logger, clientCfg *clientv1.Client, d registry.Discovery) error {
    dialer, cleanup, err := clgrpc.NewDialer(
        clgrpc.WithConfig(clientCfg),
        clgrpc.WithDiscovery(d),
        clgrpc.WithObservability(obs, m, l.With("scope", "myapp/client/grpc")),
    )
    if err != nil {
        return err
    }
    defer cleanup()

    conn, err := dialer.Dial(ctx, "user.service")
    if err != nil {
        return err
    }
    _, err = pb.NewUserServiceClient(conn).GetProfile(ctx, &pb.GetProfileRequest{})
    return err
}
```

### Proto 契约化⚖️

配置文件、日志脱敏与错误编码等框架行为都可以由 Proto contract 驱动。Servora 通过代码生成配合运行时能力，让普通请求之外的框架行为保持显式、版本化和可验证。

以下是 Servora 提供的 Proto 插件，多数采用代码生成 + 运行时解析配合的方式工作。

#### 配置文件

配置消息使用 `(servora.conf.v1.section) = true` 标记按段加载，段名由消息短名转换为小写下划线形式；未标记的对象扫描整份配置。字段通过 `(field)` 声明默认值或必填要求，插件只生成 `Apply() error`。默认值仅补缺失字段；标量需要 optional 才能区分未设置和显式零值。required 只要求明确设置，非空或范围要求使用 `buf.validate` 单独声明。

```proto
import "servora/conf/v1/annotations.proto";
import "google/protobuf/duration.proto";

message CORS {
  option (servora.conf.v1.section) = true;

  bool enable = 1;
  repeated string allowed_origins = 2;
  google.protobuf.Duration max_age = 7 [(servora.conf.v1.field) = { default: "24h" }];
}
```

`bootstrap.Scan(rt, targets...)` 对存在的配置段完成解码并调用 Apply；缺段直接跳过，不填默认值、不创建子对象。实际使用配置的独立构造入口仍须调用 Apply，并保留所属模块的安全检查：

```go
import (
    corsv1 "github.com/Servora-Kit/servora/api/go/servora/transport/http/cors/v1"
    "github.com/Servora-Kit/servora/bootstrap"
)

corsCfg := &corsv1.CORS{}
if err := bootstrap.Scan(rt, corsCfg); err != nil {
    return err
}
// cors 段存在时已解码并应用默认值；缺段时 corsCfg 保持原样。
```

Kratos `Config.Watch` 不会自动重新应用配置。自行解码、原始 Scan 或手工构造的配置，需在使用前显式调用 `Apply()` 并处理错误；不要在每个读取字段的函数重复调用。普通父配置缺失时保持缺失，只有明确提供的对象才处理内部规则。

### 服务治理与模块化按需引入

Servora 核心根模块保持纯净零治理 SDK 依赖与 DI 框架中立；服务治理驱动拆分为独立子 `go.mod`，按需引入并通过显式 `Option` 注入：

| 能力 | 独立子模块 |
|---|---|
| 服务注册与发现 | `registry/k8s` / `registry/etcd` / `registry/consul` / `registry/nacos` |
| 远端配置中心 | `config/etcd` / `config/consul` / `config/nacos`（纯 `nacos-sdk-go/v2`） |
| 共享底层客户端与存储驱动 | `infra/k8s` / `infra/etcd` / `infra/consul` / `infra/nacos` / `infra/entgo` / `infra/gorm` / `infra/redis` / `infra/cache/redis` / `infra/kafka` / `infra/openfga` / `infra/clickhouse` / `infra/meilisearch` / `infra/s3` |
| 令牌、会话与消息消费 | `security/jwt` / `security/session` / `security/session/postgres` / `transport/server/kafka` |
| Google Wire 桥接（可选） | `wire`（`svrwire.ProviderSet`） |
| 研发 CLI 工具 | `cmd/sva` |

配置中心通过 `bootstrap.WithConfigSource(...)` / `config.WithRemoteSource(...)` 显式挂载，注册中心通过 `bootstrap.WithRegistry(...)` 显式挂载；若 YAML 中配置了对应段但未在代码中注入驱动，启动期立即报错拒绝静默忽略。

### 可观测性🔭

Servora 默认接入 [OpenTelemetry](https://opentelemetry.io/) SDK，通过顶层 `obs` 配置段统一配置公共 `otlp` 连接与三信号开关，并由 `bootstrap.Runtime` 统一管理初始化与带上下文的 LIFO 关闭：

- **Metrics** — `obs/metrics.New` 同时支持私有 [Prometheus](https://prometheus.io/) `/metrics` 拉取与 OTLP（gRPC / HTTP）周期推送（默认附带官方 Go runtime metrics）；业务自定义指标通过 `metrics.Meter("your/import/path")` 创建
- **Tracing** — `obs/tracing.New` 通过 OTLP gRPC / HTTP exporter（支持自定义 `headers`、`tls` 与 `timeout`）推送到 [OTel Collector](https://opentelemetry.io/docs/collector/) 或任意兼容后端
- **Logging** — `obs/logger.New` 提供基于 `slog` 的结构化日志，支持 `stdout` / `file` / `otel` 多路输出；`stdout` / `file` 自动注入 `trace_id` / `span_id`，OTel 后端统一挂载服务 Resource 并严格遵守 `obs.log.level`

## 贡献🎉

### 辅助工具链

在 Servora 主仓开发时，工具版本由 [`mise.toml`](./mise.toml) 与 [`go.mod`](./go.mod) `tool` 统一固定，`justfile` 是唯一的任务入口：

```bash
mise install     # 安装固定版本的 just、buf、golangci-lint、node、pnpm、prek
just init        # 完成工具链、prek 本地钩子与前端依赖初始化
just --list      # 查看全部命令
just test        # 运行无外部依赖的 Go 竞态单元测试
just lint        # 运行前端、Proto 与 Go 静态检查
just gen         # 同步生成 Go 与 TypeScript Proto 代码
just gen-check   # 在 GOWORK=off 下校验生成产物无漂移
```

## 星的轨迹⭐

[![Star History Chart](https://api.star-history.com/chart?repos=Servora-Kit/servora&type=date&legend=top-left&sealed_token=H00oH2v4zGvRlY242_iefrjI09EcSuxdn7klwqaZrFY_N77OGV_bAN_zQoSaS6tKwSfhhwu7j4c0LtG8u2A0x4nbBp1sZ7AmfcpVr3kED9ogpQqocsohmA)](https://www.star-history.com/?type=date&repos=Servora-Kit%2Fservora)

## 鸣谢🙏

- 特别感谢 [go-kratos](https://github.com/go-kratos/kratos)，为 servora 提供了核心能力的支撑。
- 特别感谢 [go-wind-admin](https://github.com/tx7do/go-wind-admin)，为 servora 的组织架构提供了灵感。
- 感谢所有用户的建议和反馈。
- 感谢开源社区的所有贡献者和支持者。

[![Contributors](https://contrib.rocks/image?repo=Servora-Kit/servora)](https://github.com/Servora-Kit/servora/graphs/contributors)

## 许可证🔐

Apache License 2.0，详见 [`LICENSE`](./LICENSE)。本仓库依赖的第三方组件版权声明见 [`THIRD_PARTY_LICENSES`](./THIRD_PARTY_LICENSES)。
