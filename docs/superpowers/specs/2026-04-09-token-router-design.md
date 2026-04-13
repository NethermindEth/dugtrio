# API Key Router — Per-Client Static API Keys with Per-Path Metrics

## Overview

Add per-customer static API key authentication to dugtrio. Each customer gets a unique URL prefix containing their API key. Dugtrio validates the key, strips it from the path, and proxies the request through the existing backend pool with full failover. Requests are tracked per customer and per beacon API path via Prometheus metrics.

## Goals

- Unique URL per customer: `https://dugtrio.example.com/<api_key>/eth/v1/...`
- Static API keys configured in `config.yaml` (no restart-free mutations for now)
- All customers share the same upstream pool and global settings (rate limits, blocked paths)
- Prometheus metrics broken down by billing code × normalized beacon API path × HTTP method × status
- Raw API keys never appear in logs — only `billing_code` is used as the log/metrics identifier

## Non-Goals

- Per-key rate limits (future — 429 groundwork noted)
- Per-key backend routing (future — all keys share the same pool)
- Dynamic key management API (future)
- Removing or replacing existing Basic Auth (stays untouched)

---

## Config

New `clients` list under `proxy`:

```yaml
proxy:
  clients:
    - api_key: "abc123def456"
      name: "Acme Corp"
      billing_code: "ACM-ETH-01"
    - api_key: "xyz789ghi012"
      name: "Globex"
      billing_code: "GLB-ETH-01"
```

Fields:
- `api_key` — secret embedded in the URL path; never logged
- `name` — human-readable display label (used in frontend UI)
- `billing_code` — structured ops identifier (format `AAA-BBB-NN`); used in all log fields and metric labels

New Go types added to `types/config.go`:

```go
type ClientConfig struct {
    APIKey      string `yaml:"api_key"`
    Name        string `yaml:"name"`
    BillingCode string `yaml:"billing_code"`
}
```

`ClientConfig` slice added to `ProxyConfig`:

```go
Clients []*ClientConfig `yaml:"clients"`
```

Two additional flags control migration mode:

```yaml
proxy:
  require_api_keys: false   # default; set true to enforce api-key-only access
  clients:
    - api_key: "abc123def456"
      name: "Acme Corp"
      billing_code: "ACM-ETH-01"
```

- `require_api_keys: false` (default) — API key URLs work alongside existing direct access (`/eth/v1/...`); zero breaking change for current clients
- `require_api_keys: true` — direct `/eth/`, `/lighthouse/`, etc. routes return `401 Unauthorized`; only API key-prefixed URLs are accepted

At startup, `APIKeyRouter` builds `map[string]*types.ClientConfig` (api_key → config) for O(1) lookup. Raw API key strings never appear in logs or metric labels — `BillingCode` is used everywhere a machine-readable identifier is needed; `Name` is display-only.

---

## APIKeyRouter

New file: `proxy/apikeyrouter.go`

```go
type APIKeyRouter struct {
    handler  http.Handler
    fallback http.Handler
    keys     map[string]*types.ClientConfig
}
```

### Request flow

```
GET /<api_key>/eth/v1/beacon/blocks/head
         ↓
APIKeyRouter.ServeHTTP
  1. Extract first path segment as api_key candidate
  2. Lookup key in map → 401 Unauthorized if not found
  3. Strip key prefix → r.URL.Path = /eth/v1/beacon/blocks/head
  4. Store billing_code on request context (unexported key) — never the raw api_key
  5. Delegate to beaconProxy.processCall(w, r, UnspecifiedClient)
```

### HTTP registration

Registered in `main.go` using gorilla/mux, **after** all specific prefix routes (`/eth/`, `/lighthouse/`, `/metrics`, etc.) and **before** the frontend catch-all:

```go
router.PathPrefix("/").Handler(apiKeyRouter)
```

Because gorilla/mux matches in registration order, all known prefixes take priority. The catch-all only fires for paths that haven't already matched. `APIKeyRouter.ServeHTTP` then validates the first path segment against the key map and returns 401 if unknown.

When `require_api_keys: false` (default), the existing `/eth/` and client-specific prefix routes remain fully functional — no changes for current clients. When `require_api_keys: true`, a guard middleware wraps those routes and returns `401` before they are reached.

### Context key

```go
type billingContextKey struct{}
```

Unexported type prevents collisions with other packages.

### Error responses

| Condition | Status |
|---|---|
| API key missing or invalid | 401 Unauthorized |
| Rate limit exceeded (future) | 429 Too Many Requests |

---

## Per-Key + Per-Path Metrics

### New counter

Added to `metrics/metrics.go`:

```go
billingRequests *prometheus.CounterVec
// labels: billing_code, path, method, status
```

Labels:
- `billing_code` — client's `BillingCode` field (e.g. `ACM-ETH-01`); empty string for Basic Auth sessions
- `path` — normalized beacon API path (see below)
- `method` — `GET` or `POST`
- `status` — `success`, `upstream_error`, `blocked`, `no_upstream`

### Path normalization

New function `NormalizePath(path string) string` in `proxy/pathutil.go`. Replaces hex and numeric path segments with `{hex}` and `{id}` placeholders to bound metric cardinality.

Representative normalizations:

```
/eth/v1/beacon/blocks/12345           → /eth/v1/beacon/blocks/{id}
/eth/v1/beacon/blob_sidecars/12345    → /eth/v1/beacon/blob_sidecars/{id}
/eth/v1/beacon/states/head/...        → /eth/v1/beacon/states/head/...
/eth/v1/validator/duties/attester/5   → /eth/v1/validator/duties/attester/{id}
/eth/v1/beacon/headers/0xabc...       → /eth/v1/beacon/headers/{hex}
```

Unknown paths are passed through as-is. Since only registered clients can reach this code path, cardinality is bounded.

### Increment point

The counter is incremented in a deferred call inside `BeaconProxy.processCall`, after the response is committed. The `billing_code` is read from the request context. If absent (Basic Auth path), the label is set to `""` so existing sessions are unaffected.

### Exposure

Existing `/metrics` Prometheus endpoint — no new endpoint required.

---

## File Changes Summary

| File | Change |
|---|---|
| `types/config.go` | Add `ClientConfig`, add `Clients []*ClientConfig` and `RequireAPIKeys bool` to `ProxyConfig` |
| `proxy/apikeyrouter.go` | New — `APIKeyRouter` struct and `ServeHTTP` |
| `proxy/pathutil.go` | New — `NormalizePath` function |
| `proxy/beaconproxy.go` | Read billing code from context, increment metric in `processCall` |
| `metrics/metrics.go` | Add `billingRequests` counter vec |
| `cmd/dugtrio-proxy/main.go` | Register catch-all route for `APIKeyRouter`; wrap legacy routes with guard when `require_api_keys: true` |

---

## Challenges & Notes

- **Path normalization completeness** — the Beacon API has ~80+ paths; the normalizer only needs to cover paths that are actually called, so it can grow incrementally. Unrecognized paths are safe (just high-cardinality if called with many unique IDs).
- **API key masking** — `APIKeyRouter` strips the key from `r.URL.Path` before any log statement or upstream request. All log fields and metric labels use `billing_code` exclusively. The raw key only exists in memory at the moment of lookup and is never forwarded or recorded. Operators should still configure their reverse proxy (nginx/Caddy) to redact the first URL path segment if access logs are retained.
- **Basic Auth coexistence** — both auth mechanisms are independent code paths. Operators can run both during migration or use one exclusively.

---

## Rollout Plan

Migration from direct access to API key-prefixed URLs in three phases, each independently deployable.

### Phase 1 — Deploy with API keys configured, direct access still open

`require_api_keys: false` (default). Add `proxy.clients` to config and redeploy.

- Existing clients are unaffected — all direct `/eth/v1/...` calls continue to work
- New API key URLs become available immediately
- Metrics start recording per-`billing_code` breakdowns for key-using clients
- Goal: validate that API key routing and metrics work in production before touching existing clients

### Phase 2 — Migrate clients to API key URLs

Distribute an API key URL to each client and ask them to update their endpoint config. No dugtrio change required.

- Run Phase 1 and Phase 2 in parallel: some clients on API key URLs, some still on direct access
- `billing_code` metrics give visibility into which clients have migrated (non-empty label) vs. not (empty label)
- Direct access remains fully functional during this window

### Phase 3 — Enforce API key-only access

Once all clients confirm they are on API key URLs, flip `require_api_keys: true` and redeploy.

- Legacy routes (`/eth/`, `/lighthouse/`, etc.) return `401` for unauthenticated requests
- Any client that missed migration gets an immediate, clear error (not a silent failure)
- Basic Auth (`proxy.auth`) is unaffected if still in use alongside API key auth

**Rollback at any phase:** set `require_api_keys: false` (or remove it entirely) and redeploy — zero data loss, zero downtime.
