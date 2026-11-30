package http

import (
	"fmt"
	"strings"

	svrtls "github.com/Servora-Kit/servora/security/tls"
	"github.com/Servora-Kit/servora/transport"
	"github.com/Servora-Kit/servora/transport/internal/endpoint"
	"github.com/Servora-Kit/servora/transport/server/http/internal/apidocs"
	"github.com/Servora-Kit/servora/transport/server/http/internal/cors"
	_ "github.com/go-kratos/kratos/contrib/encoding/json/v3"
	_ "github.com/go-kratos/kratos/v3/encoding/protojson"
	khttp "github.com/go-kratos/kratos/v3/transport/http"
)

func NewServer(opts ...ServerOption) (*khttp.Server, error) {
	var o serverOptions
	for _, opt := range opts {
		opt(&o)
	}

	serverOpts := []khttp.ServerOption{
		khttp.Middleware(transport.ServerMiddleware(o.obs, o.metrics, o.logger, !o.disableRateLimit, o.middleware...)...),
	}

	if o.conf != nil {
		listen := o.conf.GetListen()
		if network := strings.TrimSpace(listen.GetNetwork()); network != "" {
			serverOpts = append(serverOpts, khttp.Network(network))
		}
		bindAddr := strings.TrimSpace(listen.GetAddr())
		if bindAddr != "" {
			serverOpts = append(serverOpts, khttp.Address(bindAddr))
		}
		if timeout := listen.GetTimeout(); timeout != nil {
			serverOpts = append(serverOpts, khttp.Timeout(timeout.AsDuration()))
		}

		tlsCfg, err := svrtls.BuildServerTLS(o.conf.GetTls())
		if err != nil {
			return nil, fmt.Errorf("build http server TLS config: %w", err)
		}
		if tlsCfg != nil {
			serverOpts = append(serverOpts, khttp.TLSConfig(tlsCfg))
		}

		ep, err := endpoint.ResolveRegistry("http", bindAddr, tlsCfg != nil, o.conf.GetAdvertise())
		if err != nil {
			return nil, fmt.Errorf("resolve http registry endpoint: %w", err)
		}
		if ep != nil {
			serverOpts = append(serverOpts, khttp.Endpoint(ep))
		}
	}

	var filters []khttp.FilterFunc
	if corsMW := cors.Middleware(o.cors); corsMW != nil {
		filters = append(filters, corsMW)
	}
	filters = append(filters, o.filters...)
	if len(filters) > 0 {
		serverOpts = append(serverOpts, khttp.Filter(filters...))
	}

	docs, err := apidocs.NewHandler(o.conf.GetApiDocs())
	if err != nil {
		return nil, fmt.Errorf("server.http.api_docs: %w", err)
	}

	srv := khttp.NewServer(serverOpts...)

	if o.metrics != nil && o.metrics.Handler != nil {
		srv.Handle("/metrics", o.metrics.Handler)
	}

	if o.healthHandler != nil {
		srv.HandleFunc("/healthz", o.healthHandler.LivenessHandler())
		srv.HandleFunc("/readyz", o.healthHandler.ReadinessHandler())
	}

	if docs != nil {
		base := docs.BasePath()
		// 子树先匹配，避免 StrictSlash 将文档页面重定向到无斜线地址。
		srv.HandlePrefix(base+"/", docs)
		srv.Handle(base, docs)
	}

	for _, reg := range o.registrars {
		reg(srv)
	}

	return srv, nil
}
