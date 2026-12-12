module github.com/Servora-Kit/servora/security/jwt

go 1.27.3

toolchain go1.27.4

require (
	github.com/MicahParks/keyfunc/v3 v3.9.2
	github.com/Servora-Kit/servora v0.16.1
	github.com/go-jose/go-jose/v4 v4.1.9
	github.com/golang-jwt/jwt/v5 v5.4.0
)

require (
	github.com/MicahParks/jwkset v0.11.4 // indirect
	golang.org/x/time v0.15.0 // indirect
	google.golang.org/protobuf v1.36.12 // indirect
)

replace github.com/Servora-Kit/servora => ../..
