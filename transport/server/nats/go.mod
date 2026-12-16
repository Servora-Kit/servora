module github.com/Servora-Kit/servora/transport/server/nats

go 1.27.3

toolchain go1.27.5

require (
	github.com/Servora-Kit/servora v0.19.0
	github.com/Servora-Kit/servora/infra/nats v0.19.0
	github.com/go-kratos/kratos/v3 v3.0.0
	github.com/nats-io/nats-server/v2 v2.15.4
	github.com/nats-io/nats.go v1.56.0
	google.golang.org/protobuf v1.36.12
)

require (
	buf.build/gen/go/bufbuild/protovalidate/protocolbuffers/go v1.36.12-20260825204119-511051f7f437.2 // indirect
	buf.build/go/protovalidate v1.4.1 // indirect
	cel.dev/cel-go v0.33.2 // indirect
	cel.dev/expr v0.25.3 // indirect
	github.com/antithesishq/antithesis-sdk-go v0.9.0-default-no-op // indirect
	github.com/antlr4-go/antlr/v4 v4.13.1 // indirect
	github.com/go-playground/form/v4 v4.3.0 // indirect
	github.com/google/go-tpm v0.9.8 // indirect
	github.com/klauspost/compress v1.21.0 // indirect
	github.com/minio/highwayhash v1.0.4 // indirect
	github.com/nats-io/jwt/v2 v2.9.1 // indirect
	github.com/nats-io/nkeys v0.5.1 // indirect
	github.com/nats-io/nuid v1.0.1 // indirect
	go.yaml.in/yaml/v3 v3.0.5 // indirect
	golang.org/x/crypto v0.61.0 // indirect
	golang.org/x/exp v0.0.0-20260908205506-85c1c2202aba // indirect
	golang.org/x/sys v0.51.0 // indirect
	golang.org/x/text v0.45.0 // indirect
	golang.org/x/time v0.16.0 // indirect
	google.golang.org/genproto/googleapis/api v0.0.0-20261214173527-5f09e1c32006 // indirect
	google.golang.org/genproto/googleapis/rpc v0.0.0-20261208174415-ec42e8b014cb // indirect
	gopkg.in/yaml.v3 v3.0.1 // indirect
)

replace github.com/Servora-Kit/servora => ../../..

replace github.com/Servora-Kit/servora/infra/nats => ../../../infra/nats
