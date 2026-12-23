module github.com/Servora-Kit/servora/infra/gorm

go 1.27.3

toolchain go1.27.5

require (
	github.com/Servora-Kit/servora v0.20.0
	github.com/mattn/go-sqlite3 v1.14.53
	google.golang.org/protobuf v1.36.12
	gorm.io/gorm v1.31.2
)

require (
	github.com/go-kratos/kratos/v3 v3.0.0 // indirect
	github.com/google/uuid v1.6.0 // indirect
	github.com/jinzhu/inflection v1.0.0 // indirect
	github.com/jinzhu/now v1.1.5 // indirect
	go.einride.tech/aip v0.87.0 // indirect
	golang.org/x/sys v0.50.0 // indirect
	golang.org/x/text v0.44.0 // indirect
	google.golang.org/genproto/googleapis/api v0.0.0-20261214173527-5f09e1c32006 // indirect
	google.golang.org/genproto/googleapis/rpc v0.0.0-20261208174415-ec42e8b014cb // indirect
	google.golang.org/grpc v1.85.0 // indirect
)

replace github.com/Servora-Kit/servora => ../..
