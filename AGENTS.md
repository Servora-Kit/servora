# Servora

Proto contract 驱动的模块化 Go 微服务与独立应用框架，由纯净核心根 `go.mod`（`bootstrap/`、`config/`、`codegen/`、`crud/`、`infra/cache/`、`transport/`、`obs/`、`security/{tls,loopback,authz}/`、`cmd/`、`api/go/`）、28 个按职责拆分的独立子 `go.mod`（`wire/`、`cmd/sva/`、`security/{jwt,session,session/postgres}`、`infra/{k8s,etcd,consul,nacos,entgo,gorm,redis,cache/redis,kafka,nats,openfga,clickhouse,meilisearch,s3}`、`config/{etcd,consul,nacos}`、`registry/{k8s,etcd,consul,nacos}`、`transport/server/{kafka,nats}`）、公开源 Proto（`proto/`）以及前端共享单包（`web/packages/proto-utils/`）组成。

## 模块约束

- **核心根模块纯净、DI 中立与零业务 `Actor`**：根 `go.mod` 严禁引入重型治理/基础设施/密码学 SDK（如 `k8s.io/*`、`etcd`、`consul`、`nacos`、`entgo`、`gorm`、`redis`、`franz-go`、`nats.go`、`openfga`、`clickhouse`、`aws-sdk-go-v2`、`scs`、`argon2id`、`golang-jwt`）及特定 DI 框架（如 `github.com/google/wire`），不引入业务层身份模型（`Actor`），亦不维护任何 `init()` 全局可变驱动表；`security/` 根目录作为纯领域分组目录保持零 `.go` 文件；远端配置源与注册中心统一通过显式 `Option`（`bootstrap.WithConfigSource`、`bootstrap.WithRegistry`、`config.WithRemoteSource`）按需注入，未传驱动但配置对应段时必须立即报错。
- **独立子模块与锁版本管理**：可选 Google Wire 桥接（`wire/`）、开发者 CLI（`cmd/sva/`）、令牌与会话存储（`security/*`）、基础设施客户端与存储 CRUD 适配（`infra/*`，含 `infra/{entgo,gorm,k8s,clickhouse}/crud`）、消息消费服务（`transport/server/{kafka,nats}`）、远端配置源驱动（`config/*`）及注册发现合一驱动（`registry/*`）各自拥有独立 `go.mod`。存在仓内依赖的子模块通过相对路径 `replace` 与统一锁版本 `require` 对齐，纯叶子子模块（如 `cmd/sva`）保持零仓内依赖（统一通过 `just sync-version vX.Y.Z` 与 `just verify-versions` 维护）；`nacos` 体系仅使用 `nacos-sdk-go/v2`。
- **`security/tls` 归口**：服务端与客户端 TLS 配置统一经 `security/tls` 构造 `*crypto/tls.Config`，`transport/`、`obs/`、`infra/*` 等调用方直接消费其结果，默认最低版本维持 TLS 1.2。
- **公共 Proto 与生成产物分家**：`proto/servora/<domain>/v1/` 存放框架级公开源 Proto（配置类型 Proto 统一使用中文注释），所有 Buf 配置集中于仓库根目录（`buf.yaml`、`buf.lock`、`buf.*.gen.yaml`）。Go 生成产物输出至 `api/go/`（归属根 `go.mod`），TypeScript 生成产物输出至 `web/packages/proto-utils/src/gen/`，统一经 `just gen` 更新。
- **`@servora/proto-utils`**：`web/packages/proto-utils/` 保持框架中立单包与单职责文件组织（`src/transport.ts`、`src/errors/{api-error,kratos,classify}.ts`、`src/client/{http,stream,sse,websocket}.ts`、`src/crud/{resource-name,field-mask,filter,order-by,pagination}.ts`），公开 `.` / `./client`、`./transport`、`./errors`、`./crud`、`./proto/*` 与 `./error-reasons/*`；不包含任何特定前端框架绑定、页面路由或业务身份文案。

## Proto 规范

- package 形如 `servora.<domain>.v1`，目录路径与 package 一致。
- `go_package` 形如 `github.com/Servora-Kit/servora/api/go/servora/<domain>/v1`。
- annotation 号段按命名空间从 `5xx00` 起：方法/消息使用 `+0`，服务/字段使用 `+1`。

## 工具链与常用命令

CLI 版本固定于 `mise.toml`，`protoc` 插件固定于根 `go.mod` 的 `tool` 块（由 `buf generate` 经 `go tool` 直接调用），多模块拓扑遍历由 `scripts/gomod.{sh,ps1}` 统一驱动，本地 Git 钩子由 `prek.toml` 管理。完整配方见 `justfile`（`just --list`），高频入口如下：

- `just init`：安装固定版本工具链、prek 钩子与前端依赖
- `just gen` / `just gen-fresh`：生成 Go（`api/go`）与内建 Proto TypeScript 代码；删除、重命名 Proto 或调整插件后执行 `just gen-fresh` 全量重建
- `just gen-check`：在 `GOWORK=off` 下校验生成目录零差异
- `just build`：在 `GOWORK=off` 与 `CGO_ENABLED=0` 下按拓扑序编译全仓所有 Go 模块
- `just verify-versions` / `just sync-version <vX.Y.Z>`：校验或同步全仓子模块同仓依赖锁版本
- `just lint` / `just breaking`：依次执行前端、类型、Proto、锁版本一致性及全模块 Go 静态检查 / 检查相对 `origin/main` 的 Proto 兼容性
- `just test` / `just test-all`：按拓扑序在全仓所有 Go 模块运行纯本地竞态单测 / 全量竞态测试
- `just web-test`：构建、类型检查并运行 `@servora/proto-utils` 单元测试

仓库不提交 `go.work`，所有门禁与 CI 统一在 `GOWORK=off` 下运行，GitHub Actions 以 `ci-ok` 作为唯一必过状态检查。

## 发布与提交

- **根 module、子模块与 BSR**：发版前先执行 `just sync-version v0.x.y` 并合入 `main`；推送根 `v0.x.y` Git tag 时，`release.yml` 校验 `main` CI 成功与锁版本对齐后自动幂等创建并推送全部子模块的 `<subpath>/v0.x.y` 标签，同时 `buf-ci.yml` 自动推送当前 `proto/` schema 并维护 BSR `main` 与对应版本 label。
- **前端共享包**：更新 `web/packages/proto-utils/package.json` 版本号并推送 `proto-utils/v<version>` tag，由 GitHub Actions 自动执行 `npm publish --provenance`。
- **提交格式**：`type(scope): description`。

<!-- gitnexus:start -->
# GitNexus — Code Intelligence

This project is indexed by GitNexus as **servora** (8115 symbols, 20796 relationships, 287 execution flows).

> Index stale? Run `node .gitnexus/run.cjs analyze --index-only` from the project root — it auto-selects an available runner. No `.gitnexus/run.cjs` yet? Bootstrap with `npx`, `bunx`, or `pnpm dlx` — e.g. `bunx gitnexus@latest analyze` (npm 11 npx crash; #1939).

## Always Do

- **MUST run impact before editing.** Use `impact({target: "symbolName", direction: "upstream"})` or `node .gitnexus/run.cjs impact "symbolName" --direction upstream --repo .`; report callers, processes, and risk. Never substitute grep for graph analysis.
- **MUST analyze graph changes before committing.** Use `detect_changes({scope: "all"})` (MCP) or `node .gitnexus/run.cjs detect-changes --scope all --repo .` (CLI fallback). `partial: true` or `truncated: true` is not a clean check — a zero means unseen, not unaffected; re-run it. For regression review: `detect_changes({scope: "compare", base_ref: "main"})` or `node .gitnexus/run.cjs detect-changes --scope compare --base-ref "main" --repo .`.
- MUST warn on HIGH/CRITICAL `risk` pre-edit; never use `riskSharedAxes` to waive a HIGH/CRITICAL `risk` warning. Compare File/symbol: MCP File omits axes; Graph-RAG expands File.
- **MUST treat `risk: UNKNOWN` as unresolved, not as low.** An empty caller set is not evidence the symbol is unused — it can also mean the callers are not resolvable by the index (plain-object property access, dynamic dispatch, cross-language calls). `impact` pairs `UNKNOWN` with a `riskNote` saying so. Confirm with a text search before treating the symbol as safe to change or delete; do not proceed on the strength of a zero.
- **MUST use `query({search_query: "concept"})` for concepts/flows, `context({name: "symbolName"})` for a named symbol, or `impact` for blast radius, on read-only callers, dependencies, imports, or execution flow.** Graph first; text search only for empty/`UNKNOWN`/literals.
- For security review, `explain({target: "fileOrSymbol"})` lists taint findings (source→sink flows; needs `analyze --pdg`).

## Never Do

- NEVER edit a function, class, or method before MCP/CLI impact analysis.
- NEVER ignore HIGH or CRITICAL risk warnings from impact analysis, and never read `UNKNOWN` as an all-clear — it means the walk could not answer, which is the one verdict that requires confirming by other means.
- NEVER rename symbols with find-and-replace — use `rename` which understands the call graph.
- NEVER commit before MCP/CLI graph change analysis.

## Resources

| Resource | Use for |
| --- | --- |
| `gitnexus://repo/servora/context` | Codebase overview, check index freshness |
| `gitnexus://repo/servora/clusters` | All functional areas |
| `gitnexus://repo/servora/processes` | All execution flows |
| `gitnexus://repo/servora/process/{name}` | Step-by-step execution trace |

## CLI

| Task | Read this skill file |
| --- | --- |
| Understand architecture / "How does X work?" | `.claude/skills/gitnexus-exploring/SKILL.md` |
| Blast radius / "What breaks if I change X?" | `.claude/skills/gitnexus-impact-analysis/SKILL.md` |
| Trace bugs / "Why is X failing?" | `.claude/skills/gitnexus-debugging/SKILL.md` |
| Rename / extract / split / refactor | `.claude/skills/gitnexus-refactoring/SKILL.md` |
| Tools, resources, schema reference | `.claude/skills/gitnexus-guide/SKILL.md` |
| Index, status, clean, wiki CLI commands | `.claude/skills/gitnexus-cli/SKILL.md` |

<!-- gitnexus:end -->
