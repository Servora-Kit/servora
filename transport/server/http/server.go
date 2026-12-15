package http

import (
	"fmt"
	"strings"

	apidocsv1 "github.com/Servora-Kit/servora/api/go/servora/transport/http/apidocs/v1"
	svrtls "github.com/Servora-Kit/servora/security/tls"
	"github.com/Servora-Kit/servora/transport"
	"github.com/Servora-Kit/servora/transport/internal/endpoint"
	"github.com/Servora-Kit/servora/transport/server/http/internal/apidocs"
	"github.com/Servora-Kit/servora/transport/server/http/internal/cors"
	_ "github.com/go-kratos/kratos/contrib/encoding/json/v3"
	_ "github.com/go-kratos/kratos/v3/encoding/protojson"
	khttp "github.com/go-kratos/kratos/v3/transport/http"
	"google.golang.org/protobuf/proto"
)

var defaultAPIDocsPath = func() string {
	var cfg apidocsv1.APIDocs
	_ = cfg.Apply()
	return cfg.GetPath()
}()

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

	filters := make([]khttp.FilterFunc, 0, len(o.filters)+2)
	if corsMW := cors.Middleware(o.cors); corsMW != nil {
		filters = append(filters, corsMW)
	}
	filters = append(filters, o.filters...)
	// TODO: (https://github.com/go-kratos/kratos/pull/3912): 待上游合入断连与 Shutdown 长流取消修复并升级 Kratos 后移除，详见仓库根目录 TODO.md。
	streamFilter, cancelStreams := newServerStreamFilter()
	filters = append(filters, streamFilter)
	serverOpts = append(serverOpts, khttp.Filter(filters...))

	docs, err := apidocs.NewHandler(resolveAPIDocsConfig(o.conf.GetApiDocs(), o.apiDocsData))
	if err != nil {
		return nil, fmt.Errorf("server.http.api_docs: %w", err)
	}

	srv := khttp.NewServer(serverOpts...)
	srv.RegisterOnShutdown(cancelStreams)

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

func resolveAPIDocsConfig(cfg *apidocsv1.APIDocs, embedded []byte) *apidocsv1.APIDocs {
	if !cfg.GetEnable() || len(embedded) == 0 || len(cfg.GetDocuments()) > 0 {
		return cfg
	}
	if cfg.Path != nil {
		p := strings.TrimSpace(cfg.GetPath())
		if p != "" && p != defaultAPIDocsPath {
			return cfg
		}
	}
	cloned := proto.Clone(cfg).(*apidocsv1.APIDocs)
	cloned.Documents = []*apidocsv1.Document{
		{Source: &apidocsv1.Document_Data{Data: embedded}},
	}
	return cloned
}
