package proxy

import (
	"context"
	"net/http"
	"strings"

	"github.com/ethpandaops/dugtrio/types"
)

type billingContextKey struct{}

// getBillingCode reads the billing code stored by APIKeyRouter from ctx.
// Returns empty string if the request did not come through an APIKeyRouter.
func getBillingCode(ctx context.Context) string {
	v, _ := ctx.Value(billingContextKey{}).(string)
	return v
}

// APIKeyRouter validates per-customer API keys embedded in the URL path prefix,
// strips the key before forwarding, and stores the billing code on the
// request context. Unknown keys return 401 (or fall through to fallback).
type APIKeyRouter struct {
	handler  http.Handler
	fallback http.Handler
	keys     map[string]*types.ClientConfig
}

// NewAPIKeyRouter builds an APIKeyRouter from a slice of client configs.
// handler is the downstream proxy (BeaconProxy) that receives stripped requests.
func NewAPIKeyRouter(handler http.Handler, clients []*types.ClientConfig) *APIKeyRouter {
	keys := make(map[string]*types.ClientConfig, len(clients))
	for _, c := range clients {
		keys[c.APIKey] = c
	}

	return &APIKeyRouter{handler: handler, keys: keys}
}

// WithFallback sets an optional handler called when the first path segment is
// not a registered API key. Use this to pass static-file requests through to the
// frontend handler when both features are active.
func (tr *APIKeyRouter) WithFallback(h http.Handler) *APIKeyRouter {
	tr.fallback = h
	return tr
}

func (tr *APIKeyRouter) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	path := strings.TrimPrefix(r.URL.Path, "/")
	sep := strings.IndexByte(path, '/')

	var key, rest string
	if sep < 0 {
		key = path
		rest = "/"
	} else {
		key = path[:sep]
		rest = path[sep:]
	}

	cfg, ok := tr.keys[key]
	if !ok {
		if tr.fallback != nil {
			tr.fallback.ServeHTTP(w, r)
			return
		}

		w.Header().Set("Content-Type", "text/plain")
		w.WriteHeader(http.StatusUnauthorized)

		_, _ = w.Write([]byte("Unauthorized"))

		return
	}

	/* Clone request: strip API key prefix and attach billing code to context.
	   The raw key is not stored or forwarded. */
	newURL := *r.URL
	newURL.Path = rest

	if r.URL.RawPath != "" {
		rawRest := strings.TrimPrefix(r.URL.RawPath, "/"+key)
		if rawRest == "" {
			rawRest = "/"
		}

		newURL.RawPath = rawRest
	}

	r2 := r.Clone(context.WithValue(r.Context(), billingContextKey{}, cfg.BillingCode))
	r2.URL = &newURL

	tr.handler.ServeHTTP(w, r2)
}
