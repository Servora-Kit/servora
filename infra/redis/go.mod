module github.com/Servora-Kit/servora/infra/redis

go 1.27.3

toolchain go1.27.4

require (
	github.com/Servora-Kit/servora v0.16.1
	github.com/alicebob/miniredis/v2 v2.41.0
	github.com/redis/go-redis/v9 v9.24.1
	google.golang.org/protobuf v1.36.12
)

require (
	github.com/cespare/xxhash/v2 v2.3.0 // indirect
	github.com/yuin/gopher-lua v1.1.1 // indirect
	go.uber.org/atomic v1.12.0 // indirect
	golang.org/x/sys v0.50.0 // indirect
)

replace github.com/Servora-Kit/servora => ../..
