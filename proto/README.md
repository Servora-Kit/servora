# servora

Shared protobuf definitions for the [Servora](https://github.com/Servora-Kit/servora) microservice framework.

## Layout

Proto files are organized in these top-level groups under `proto/servora/`:

| Group | Purpose | Members |
|-------|---------|---------|
| Annotations | Extension annotations consumed by `protoc-gen-servora-*` and `protoc-gen-go-errors` plugins. | `conf/v1` / `errors/v1` |
| `redact/v3/` | Field-level log-redaction annotations consumed by `protoc-gen-redact`. | `redact.proto` |
| `bootstrap/v1/` | Application identity and environment section (`app`). | `app.proto` |
| `obs/v1/` | Unified observability section (`obs`: OTLP, logs, traces, metrics). | `observability.proto` |
| `security/<domain>/v1/` | Shared runtime security configuration. | `tls/v1` |
| `transport/<domain>/v1/` | Inbound server (`server`), outbound client (`client`), and HTTP extensions (`http/apidocs`, `http/cors`). | `server/v1` / `client/v1` / `http/apidocs/v1` / `http/cors/v1` |
| `infra/<backend>/v1/` | Minimal database DSN (`database`: `driver` + `source`) and governance client connection configs. | `db/v1` / `k8s/v1` / `etcd/v1` / `consul/v1` / `nacos/v1` |
| `config/<backend>/v1/` | Remote config center source configs (`source.<backend>`). | `etcd/v1` / `consul/v1` / `nacos/v1` |
| `registry/<backend>/v1/` | Service registrar & discovery configs (`registry.<backend>`). | `k8s/v1` / `etcd/v1` / `consul/v1` / `nacos/v1` |

## 业务服务加载配置

业务 `main.go` 通过显式 `Option` 注入所需驱动，并按描述符中的 `section` 标记按需扫描配置段（缺段跳过，不填默认值）：

```go
rt, err := bootstrap.NewRuntime(flagconf,
    bootstrap.Name(Name),
    bootstrap.Version(Version),
    bootstrap.WithRegistry(k8sreg.Driver()),
)
if err != nil {
    return err
}

serverCfg := &serverv1.Server{}
corsCfg := &corsv1.CORS{}
if err := bootstrap.Scan(rt, serverCfg, corsCfg); err != nil {
    return errors.Join(err, rt.Close(context.Background()))
}

return rt.Run(func() (*kratos.App, func(), error) {
    return wireApp(rt, serverCfg, corsCfg)
})
```

## Usage

Add to your `buf.yaml`:

```yaml
deps:
  - buf.build/servora/servora
```

Then run:

```bash
buf dep update
```

## Links

- [GitHub](https://github.com/Servora-Kit/servora)
- [Go Package](https://pkg.go.dev/github.com/Servora-Kit/servora)
