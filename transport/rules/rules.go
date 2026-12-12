// Package rules merges generated RPC operation rule tables (keyed by
// "/pkg.v1.Service/Method") across multiple protobuf packages.
package rules

import (
	"maps"

	"google.golang.org/protobuf/proto"
)

// Option configures generated RPC route rules of protobuf message type R.
type Option[R proto.Message] func(*options[R])

type options[R proto.Message] struct {
	funcs []func() map[string]R
}

// WithFuncs registers generated route rule providers (AuthN, AuthZ, Audit, MCP, or custom rules).
// Go infers R directly from the passed Rules() functions.
func WithFuncs[R proto.Message](providers ...func() map[string]R) Option[R] {
	return func(o *options[R]) {
		o.funcs = append(o.funcs, providers...)
	}
}

// New applies opts and merges generated rule maps once; later providers
// win on duplicate operations.
func New[R proto.Message](opts ...Option[R]) map[string]R {
	var o options[R]
	for _, opt := range opts {
		if opt == nil {
			panic("rules: option is nil")
		}
		opt(&o)
	}

	merged := make(map[string]R)
	for _, provider := range o.funcs {
		if provider == nil {
			continue
		}
		maps.Copy(merged, provider())
	}
	return merged
}
