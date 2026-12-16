module github.com/Servora-Kit/servora/transport/server/nats

go 1.27.3

toolchain go1.27.5

require (
	github.com/Servora-Kit/servora v0.19.1
	github.com/Servora-Kit/servora/infra/nats v0.19.1
	github.com/go-kratos/kratos/v3 v3.0.0
	github.com/nats-io/nats-server/v2 v2.15.4
	github.com/nats-io/nats.go v1.56.0
	google.golang.org/protobuf v1.36.12
)

require (
	github.com/antithesishq/antithesis-sdk-go v0.9.0-default-no-op // indirect
	github.com/go-playground/form/v4 v4.3.0 // indirect
	github.com/google/go-tpm v0.9.8 // indirect
	github.com/klauspost/compress v1.21.0 // indirect
	github.com/minio/highwayhash v1.0.4 // indirect
	github.com/nats-io/jwt/v2 v2.9.1 // indirect
	github.com/nats-io/nkeys v0.5.1 // indirect
	github.com/nats-io/nuid v1.0.1 // indirect
	golang.org/x/crypto v0.61.0 // indirect
	golang.org/x/sys v0.51.0 // indirect
	golang.org/x/time v0.16.0 // indirect
	gopkg.in/yaml.v3 v3.0.1 // indirect
)

replace github.com/Servora-Kit/servora => ../../..

replace github.com/Servora-Kit/servora/infra/nats => ../../../infra/nats
