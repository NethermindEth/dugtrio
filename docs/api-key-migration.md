# API Key Migration Guide

Dugtrio supports per-client API key routing where each customer accesses the proxy
via a unique URL prefix: `/<api_key>/eth/v1/...`. This allows per-client billing
metrics while sharing the same backend pool.

Migration is designed to be zero-downtime. Existing clients can keep using the
old `/eth/v1/...` paths until they have migrated to their API key URLs.

---

## Phase 1 — Deploy with API keys configured, backward compat on

Add `clients` to your config. Leave `require_api_keys: false` (the default).

```yaml
proxy:
  require_api_keys: false      # existing /eth/v1/... routes still work
  clients:
    - api_key: "abc123def456"
      name: "Acme Corp"
      billing_code: "ACM-ETH-01"
    - api_key: "xyz789uvw012"
      name: "Globex Inc"
      billing_code: "GLB-ETH-01"
```

At this point:
- Old clients using `/eth/v1/...` continue to work unchanged.
- New API key URLs `/<api_key>/eth/v1/...` are active immediately.
- Billing metrics (`dugtrio_billing_requests_total`) are emitted only for
  requests that arrive via an API key URL.

Deploy and hand out API key URLs to each client.

---

## Phase 2 — Clients migrate to API key URLs

Each client updates their base URL from:
```
http://dugtrio:8080/eth/v1/...
```
to:
```
http://dugtrio:8080/abc123def456/eth/v1/...
```

Verify billing metrics appear for each `billing_code` label before proceeding.
Both old and new URLs work during this phase.

---

## Phase 3 — Enforce API keys

Once all clients are on API key URLs, flip the flag:

```yaml
proxy:
  require_api_keys: true
```

Requests to `/eth/v1/...` without an API key prefix now return `401 Unauthorized`.
Only `/<api_key>/eth/v1/...` requests are forwarded to the backend pool.

---

## Billing metrics

Each request through an API key URL is counted in:

```
dugtrio_billing_requests_total{billing_code, path, method, status}
```

Labels:
- `billing_code` — from config (e.g. `ACM-ETH-01`); the raw API key is never exposed
- `path` — normalized beacon API path (hex/numeric segments replaced with `{hex}`/`{id}`)
- `method` — HTTP method
- `status` — `success`, `upstream_error`, `blocked`, or `no_upstream`

Example query for total calls per client:
```promql
sum by (billing_code) (dugtrio_billing_requests_total)
```
