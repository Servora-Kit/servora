module github.com/Servora-Kit/servora/security/session/postgres

go 1.27.3

toolchain go1.27.4

require (
	github.com/Servora-Kit/servora v0.16.1
	github.com/Servora-Kit/servora/security/session v0.16.1
	github.com/alexedwards/scs/postgresstore v0.0.0-20261119174900-ed2e92329119
	github.com/alexedwards/scs/v2 v2.9.0
	github.com/mattn/go-sqlite3 v1.14.53
	google.golang.org/protobuf v1.36.12
)

require (
	buf.build/gen/go/bufbuild/protovalidate/protocolbuffers/go v1.36.12-20260825204119-511051f7f437.2 // indirect
	buf.build/go/protovalidate v1.4.1 // indirect
	cel.dev/cel-go v0.33.2 // indirect
	cel.dev/expr v0.25.3 // indirect
	github.com/antlr4-go/antlr/v4 v4.13.1 // indirect
	go.yaml.in/yaml/v3 v3.0.5 // indirect
	golang.org/x/exp v0.0.0-20260908205506-85c1c2202aba // indirect
	golang.org/x/text v0.44.0 // indirect
	google.golang.org/genproto/googleapis/api v0.0.0-20261201194521-28d205f37f71 // indirect
	google.golang.org/genproto/googleapis/rpc v0.0.0-20261123191846-1e707ab9fbc2 // indirect
)

replace github.com/Servora-Kit/servora => ../../..

replace github.com/Servora-Kit/servora/security/session => ..
