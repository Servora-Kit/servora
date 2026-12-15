package grpc

import (
	"fmt"
	"strings"

	svrtls "github.com/Servora-Kit/servora/security/tls"
	"github.com/Servora-Kit/servora/transport"
	"github.com/Servora-Kit/servora/transport/internal/endpoint"
	kgrpc "github.com/go-kratos/kratos/v3/transport/grpc"
)

func NewServer(opts ...ServerOption) (*kgrpc.Server, error) {
	var o serverOptions
	for _, opt := range opts {
		opt(&o)
	}

	mws := transport.ServerMiddleware(o.obs, o.metrics, o.logger, !o.disableRateLimit, o.middleware...)
	serverOpts := []kgrpc.ServerOption{
		kgrpc.Middleware(mws...),
		kgrpc.StreamInterceptor(newServerStreamInterceptor(mws)),
	}

	if o.conf != nil {
		listen := o.conf.GetListen()
		if network := strings.TrimSpace(listen.GetNetwork()); network != "" {
			serverOpts = append(serverOpts, kgrpc.Network(network))
		}
		bindAddr := strings.TrimSpace(listen.GetAddr())
		if bindAddr != "" {
			serverOpts = append(serverOpts, kgrpc.Address(bindAddr))
		}
		if timeout := listen.GetTimeout(); timeout != nil {
			serverOpts = append(serverOpts, kgrpc.Timeout(timeout.AsDuration()))
		}

		tlsCfg, err := svrtls.BuildServerTLS(o.conf.GetTls())
		if err != nil {
			return nil, fmt.Errorf("build grpc server TLS config: %w", err)
		}
		if tlsCfg != nil {
			serverOpts = append(serverOpts, kgrpc.TLSConfig(tlsCfg))
		}

		ep, err := endpoint.ResolveRegistry("grpc", bindAddr, tlsCfg != nil, o.conf.GetAdvertise())
		if err != nil {
			return nil, fmt.Errorf("resolve grpc registry endpoint: %w", err)
		}
		if ep != nil {
			serverOpts = append(serverOpts, kgrpc.Endpoint(ep))
		}
	}

	srv := kgrpc.NewServer(serverOpts...)
	for _, reg := range o.registrars {
		reg(srv)
	}
	return srv, nil
}
