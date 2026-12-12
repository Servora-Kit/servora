module github.com/Servora-Kit/servora/infra/meilisearch

go 1.27.3

toolchain go1.27.4

require (
	github.com/Servora-Kit/servora v0.16.0
	github.com/meilisearch/meilisearch-go v0.37.0
	google.golang.org/protobuf v1.36.12
)

require (
	github.com/andybalholm/brotli v1.1.1 // indirect
	github.com/golang-jwt/jwt/v5 v5.3.1 // indirect
)

replace github.com/Servora-Kit/servora => ../..
