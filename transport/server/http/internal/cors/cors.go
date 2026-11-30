package cors

import (
	"net/http"
	"slices"
	"strconv"
	"strings"

	corsv1 "github.com/Servora-Kit/servora/api/gen/go/servora/transport/http/cors/v1"
)

var (
	defaultOrigins = []string{"*"}
	defaultMethods = []string{"GET", "POST", "PUT", "DELETE", "OPTIONS"}
	defaultHeaders = []string{"Origin", "Content-Type", "Accept", "Authorization"}
)

type policy struct {
	origins     []string
	methods     string
	headers     string
	exposed     string
	credentials bool
	maxAge      string
}

// Middleware 创建 CORS HTTP 过滤器；未启用时返回 nil，构造期一次性预计算响应头字段。
func Middleware(config *corsv1.CORS) func(http.Handler) http.Handler {
	if !config.GetEnable() {
		return nil
	}

	origins := defaultOrigins
	if configured := config.GetAllowedOrigins(); len(configured) > 0 {
		origins = slices.Clone(configured)
	}
	methods := config.GetAllowedMethods()
	if len(methods) == 0 {
		methods = defaultMethods
	}
	headers := config.GetAllowedHeaders()
	if len(headers) == 0 {
		headers = defaultHeaders
	}

	p := policy{
		origins:     origins,
		methods:     strings.Join(methods, ", "),
		headers:     strings.Join(headers, ", "),
		exposed:     strings.Join(config.GetExposedHeaders(), ", "),
		credentials: config.GetAllowCredentials(),
	}
	if d := config.GetMaxAge(); d != nil && d.AsDuration() > 0 {
		p.maxAge = strconv.FormatInt(int64(d.AsDuration().Seconds()), 10)
	}

	return func(next http.Handler) http.Handler {
		return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			if origin := r.Header.Get("Origin"); isOriginAllowed(origin, p.origins) {
				w.Header().Set("Access-Control-Allow-Origin", origin)
			}
			w.Header().Set("Access-Control-Allow-Methods", p.methods)
			w.Header().Set("Access-Control-Allow-Headers", p.headers)
			if p.exposed != "" {
				w.Header().Set("Access-Control-Expose-Headers", p.exposed)
			}
			if p.credentials {
				w.Header().Set("Access-Control-Allow-Credentials", "true")
			}
			if p.maxAge != "" {
				w.Header().Set("Access-Control-Max-Age", p.maxAge)
			}
			if r.Method == http.MethodOptions {
				w.WriteHeader(http.StatusNoContent)
				return
			}
			next.ServeHTTP(w, r)
		})
	}
}

func isOriginAllowed(origin string, allowedOrigins []string) bool {
	if origin == "" {
		return false
	}
	for _, allowed := range allowedOrigins {
		if allowed == "*" || allowed == origin {
			return true
		}
		if suffix, ok := strings.CutPrefix(allowed, "*."); ok {
			if before, ok := strings.CutSuffix(origin, suffix); ok && strings.Count(before, ".") == 1 {
				return true
			}
		}
	}
	return false
}
