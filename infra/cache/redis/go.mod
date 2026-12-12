module github.com/Servora-Kit/servora/infra/cache/redis

go 1.27.3

toolchain go1.27.4

require (
	github.com/Servora-Kit/servora v0.16.1
	github.com/Servora-Kit/servora/infra/redis v0.16.1
	github.com/redis/go-redis/v9 v9.24.1
	github.com/stretchr/testify v1.12.1
)

require (
	github.com/cespare/xxhash/v2 v2.3.0 // indirect
	go.uber.org/atomic v1.12.0 // indirect
	go.yaml.in/yaml/v3 v3.0.5 // indirect
	golang.org/x/sync v0.25.0 // indirect
	golang.org/x/sys v0.50.0 // indirect
	google.golang.org/protobuf v1.36.12 // indirect
)

replace github.com/Servora-Kit/servora => ../../..

replace github.com/Servora-Kit/servora/infra/redis => ../../redis
