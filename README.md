# self-healing-canary-app

The application code repository for my self-healing canary deployment project.

A small Go HTTP service built to be deployed as a canary. It exposes
Prometheus metrics that a canary analysis (for example Argo Rollouts with an
`AnalysisTemplate`) can query, and it can inject errors and latency on demand,
so you can ship a "bad" release and watch the rollout roll itself back.

The Kubernetes manifests live in the companion GitOps repository,
[self-healing-canary-gitops](https://github.com/Ritik-Raj-Gupta/self-healing-canary-gitops).

## Endpoints

| Method | Path           | Purpose                                                   | Faults apply |
|--------|----------------|-----------------------------------------------------------|:------------:|
| GET    | `/`            | Greeting with version and hostname                        | yes          |
| GET    | `/api/info`    | Version, hostname, uptime and current fault settings      | yes          |
| GET    | `/healthz`     | Liveness probe                                            | no           |
| GET    | `/readyz`      | Readiness probe; returns 503 while the pod drains         | no           |
| GET    | `/metrics`     | Prometheus metrics                                        | no           |
| GET    | `/admin/chaos` | Current fault settings (needs `ADMIN_TOKEN`)              | no           |
| PUT    | `/admin/chaos` | Change fault settings at runtime (needs `ADMIN_TOKEN`)    | no           |

The `/admin` routes exist only when `ADMIN_TOKEN` is set, and take it as
`Authorization: Bearer <token>`.

## Configuration

All settings come from environment variables.

| Variable           | Default | Description                                                         |
|--------------------|---------|---------------------------------------------------------------------|
| `PORT`             | `8080`  | Port to listen on                                                   |
| `APP_VERSION`      | build   | Overrides the version baked in at build time                        |
| `ERROR_RATE`       | `0`     | Fraction (0–1) of `/` and `/api/*` requests that return a 500       |
| `LATENCY_MS`       | `0`     | Extra delay in milliseconds for `/` and `/api/*` requests (max 60000) |
| `ADMIN_TOKEN`      | empty   | Enables the `/admin` routes when set                                |
| `SHUTDOWN_DELAY`   | `5s`    | Time spent failing readiness before the server stops accepting connections |
| `SHUTDOWN_TIMEOUT` | `10s`   | Time in-flight requests get to finish on shutdown                   |

On `SIGTERM` the server fails `/readyz`, waits `SHUTDOWN_DELAY` so Kubernetes
can take the pod out of its Service, then shuts down gracefully.

## Metrics

| Metric                          | Type      | Labels                     |
|---------------------------------|-----------|----------------------------|
| `http_requests_total`           | counter   | `method`, `route`, `code`  |
| `http_request_duration_seconds` | histogram | `method`, `route`          |
| `http_requests_in_flight`       | gauge     |                            |
| `app_info`                      | gauge     | `version`                  |

Go runtime and process metrics are exported too. `route` is the matched route
pattern (such as `GET /api/info`), or `unmatched` for 404s, so cardinality
stays bounded.

Example queries for a canary analysis, where the canary's pods are selected by
whatever label your Rollout gives them (here `rollouts_pod_template_hash`):

```promql
# Success rate: should stay above, say, 0.95
sum(rate(http_requests_total{route!~"GET /(healthz|readyz|metrics)", code!~"5..", rollouts_pod_template_hash="{{args.canary-hash}}"}[1m]))
/
sum(rate(http_requests_total{route!~"GET /(healthz|readyz|metrics)", rollouts_pod_template_hash="{{args.canary-hash}}"}[1m]))

# p95 latency in seconds: should stay below, say, 0.5
histogram_quantile(0.95, sum by (le) (rate(http_request_duration_seconds_bucket{route!~"GET /(healthz|readyz|metrics)", rollouts_pod_template_hash="{{args.canary-hash}}"}[1m])))
```

## Simulating a bad release

Either bake the fault into the release by setting `ERROR_RATE=0.5` (or
`LATENCY_MS=800`) on the new version's pod spec in the GitOps repo, or flip
it on a running pod:

```bash
curl -X PUT -H "Authorization: Bearer $ADMIN_TOKEN" \
  -d '{"error_rate":0.5,"latency_ms":0}' http://localhost:8080/admin/chaos
```

The canary's success rate drops, the analysis fails, and the rollout aborts
back to the stable version.

## Running locally

Requires Go 1.27.

```bash
make run
```

```bash
make test
```

```bash
make lint
```

With Docker:

```bash
make docker-run
```

## CI/CD

`.github/workflows/ci.yml` runs on every push and pull request:

1. **test**: `go vet`, `go test -race` and golangci-lint.
2. **image** (pushes only): builds a multi-arch image (amd64, arm64) and
   pushes it to `ghcr.io/ritik-raj-gupta/self-healing-canary-app`, tagged
   `sha-<short sha>`, `latest` on `main`, and the version on `v*` tags.
3. **update-gitops** (`main` only): sets the new `sha-<short sha>` tag in the
   GitOps repo's `apps/canary-app/kustomization.yaml` and pushes the commit,
   which Argo CD then syncs as a new canary.

To turn on step 3, add a `GITOPS_TOKEN` repository secret: a fine-grained
token with *Contents: read and write* on the GitOps repo. Without it the job
is skipped. The kustomization needs an `images` entry for the app:

```yaml
images:
  - name: ghcr.io/ritik-raj-gupta/self-healing-canary-app
    newTag: sha-0000000
```

To keep the kustomization somewhere else, set a `GITOPS_PATH` repository
variable to its folder.

## Layout

```
cmd/server/        entry point, signal handling and graceful shutdown
internal/config/   environment configuration
internal/chaos/    runtime-adjustable error and latency injection
internal/server/   HTTP routes, middleware and Prometheus metrics
```
