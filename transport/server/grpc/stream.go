package grpc

import (
	"context"
	"fmt"
	"strings"

	"github.com/go-kratos/kratos/v3/middleware"
	gogrpc "google.golang.org/grpc"
	"google.golang.org/grpc/health/grpc_health_v1"
	"google.golang.org/protobuf/proto"
	"google.golang.org/protobuf/reflect/protoreflect"
	"google.golang.org/protobuf/reflect/protoregistry"
)

// newServerStreamInterceptor runs the configured Kratos middleware chain once
// around server-streaming RPCs (!IsClientStream && IsServerStream).
//
// Kratos v3's built-in kgrpc.StreamMiddleware ignores the middleware return error
// at stream entry and re-invokes the chain on every SendMsg/RecvMsg call. Running
// the chain here after prefetching the single request message gives gRPC server
// streams the exact same AuthN, AuthZ, Audit, Validation, and Observability
// semantics as HTTP SSE streams and unary RPCs.
func newServerStreamInterceptor(mws []middleware.Middleware) gogrpc.StreamServerInterceptor {
	chain := middleware.Chain(mws...)
	return func(srv any, ss gogrpc.ServerStream, info *gogrpc.StreamServerInfo, handler gogrpc.StreamHandler) error {
		if info.IsClientStream || !info.IsServerStream || info.FullMethod == grpc_health_v1.Health_Watch_FullMethodName {
			return handler(srv, ss)
		}
		var req proto.Message
		if msg, ok := newStreamInputMessage(info.FullMethod); ok {
			if err := ss.RecvMsg(msg); err != nil {
				return err
			}
			req = msg
		}
		_, err := chain(func(ctx context.Context, _ any) (any, error) {
			return nil, handler(srv, &prefetchedServerStream{
				ServerStream: ss,
				ctx:          ctx,
				first:        req,
			})
		})(ss.Context(), req)
		return err
	}
}

func newStreamInputMessage(fullMethod string) (proto.Message, bool) {
	trimmed := strings.TrimPrefix(fullMethod, "/")
	slash := strings.IndexByte(trimmed, '/')
	if slash <= 0 || slash == len(trimmed)-1 {
		return nil, false
	}
	desc, err := protoregistry.GlobalFiles.FindDescriptorByName(protoreflect.FullName(trimmed[:slash]))
	if err != nil {
		return nil, false
	}
	sd, ok := desc.(protoreflect.ServiceDescriptor)
	if !ok {
		return nil, false
	}
	md := sd.Methods().ByName(protoreflect.Name(trimmed[slash+1:]))
	if md == nil {
		return nil, false
	}
	mt, err := protoregistry.GlobalTypes.FindMessageByName(md.Input().FullName())
	if err != nil {
		return nil, false
	}
	return mt.New().Interface(), true
}

type prefetchedServerStream struct {
	gogrpc.ServerStream
	ctx   context.Context
	first proto.Message
}

func (s *prefetchedServerStream) Context() context.Context {
	return s.ctx
}

func (s *prefetchedServerStream) RecvMsg(m any) error {
	if s.first != nil {
		first := s.first
		s.first = nil
		dst, ok := m.(proto.Message)
		if !ok {
			return fmt.Errorf("grpc stream request %T does not implement proto.Message", m)
		}
		proto.Reset(dst)
		proto.Merge(dst, first)
		return nil
	}
	return s.ServerStream.RecvMsg(m)
}
