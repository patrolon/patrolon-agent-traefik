# Patrolon Agent for Traefik

The [Patrolon](https://github.com/patrolon) agent for Traefik. It reads the
Traefik API, and optionally its Prometheus metrics, with `GET` requests only and
reports routes, services, certificates and request rates to Patrolon Core.

## What Traefik needs

### API

Enable the API in the static configuration with `--api=true`, then make it
reachable for the agent in one of two ways.

* A private Docker network shared with the agent: `--api.insecure=true` serves
  the API on port 8080 without authentication. Never publish that port.
* A router for `api@internal` with TLS and a `basicauth` middleware, for example
  these labels on the Traefik container:

  ```
  traefik.http.routers.api.rule=Host(`traefik.example.com`)
  traefik.http.routers.api.entrypoints=websecure
  traefik.http.routers.api.tls=true
  traefik.http.routers.api.service=api@internal
  traefik.http.routers.api.middlewares=api-auth
  traefik.http.middlewares.api-auth.basicauth.users=patrolon:<htpasswd hash>
  ```

### Metrics (optional)

Without metrics there are no request rates, error shares, latency or
certificates. Core computes the uptime of an app linked to a route from these
metric samples, so without `TRAEFIK_METRICS_URL` no uptime is shown.

```
--metrics.prometheus=true
--entrypoints.metrics.address=:8082
--metrics.prometheus.entrypoint=metrics
```

Keep that port private. The entry point labels, on by default, are what the
rates are counted from; the entry points named `traefik` and `metrics` are left
out.

## Run

Create a pairing code with `patrolon-core pair --agent`, then:

```sh
docker run -d --name patrolon-agent-traefik --restart unless-stopped \
  --network proxy \
  --read-only --cap-drop ALL --security-opt no-new-privileges \
  -v patrolon-traefik-data:/var/lib/patrolon \
  -e PATROLON_CORE_URL=https://patrolon.example.com \
  -e PATROLON_PAIRING_CODE=XXXXXXXX \
  -e TRAEFIK_URL=http://traefik:8080 \
  -e TRAEFIK_METRICS_URL=http://traefik:8082/metrics \
  ghcr.io/patrolon/patrolon-agent-traefik:0.0.1
```

For basic auth, mount a password file that user 64750 can read and add:

```sh
  -v /srv/patrolon/traefik-password:/run/secrets/traefik-password:ro \
  -e TRAEFIK_USERNAME=patrolon \
  -e TRAEFIK_PASSWORD_FILE=/run/secrets/traefik-password \
```

## Settings

| Variable | Default | Meaning |
|---|---|---|
| `TRAEFIK_URL` | required | `http(s)://host[:port][/path]`, the part before `/api` |
| `TRAEFIK_METRICS_URL` | none | Full URL of the Prometheus endpoint |
| `TRAEFIK_USERNAME` | none | Basic auth user |
| `TRAEFIK_PASSWORD_FILE`, `TRAEFIK_PASSWORD` | none | Basic auth password; the file wins |
| `TRAEFIK_POLL_INTERVAL` | `30s` | 10s to 1h |
| `PATROLON_CORE_URL` | required | Patrolon Core |
| `PATROLON_PAIRING_CODE` | none | Needed once |
| `PATROLON_ALLOW_HTTP` | `false` | Allow plain HTTP to a Core on another machine |
| `PATROLON_HOST_NAME` | host of `TRAEFIK_URL` | Name shown in Patrolon |
| `PATROLON_DATA_DIR` | `/var/lib/patrolon` | Agent key, buffer, last inventory |
| `PATROLON_BUFFER_MAX_BYTES` | `33554432` | Offline buffer |
| `PATROLON_LOG_LEVEL`, `PATROLON_LOG_FORMAT` | `info`, `json` | Logging |

## Security

* TLS certificates are always verified. For a private CA, mount it and set
  `SSL_CERT_FILE`.
* Redirects are not followed and answers are size limited.
* The password is sent only to the scheme and host of `TRAEFIK_URL`, never to a
  metrics endpoint elsewhere, and is never logged or sent to Core.
* Values of `Header`, `HeaderRegexp`, `Query` and `QueryRegexp` matchers in
  rules are masked before they leave the agent. Server addresses of services are
  not sent.

## What is reported

* Route URLs come from `Host()` rules, with `PathPrefix()` when there is one,
  and carry no port. `HostRegexp()` gives no URL.
* Server counts are sent only for services with a Traefik health check.
* Internal routers and services (`@internal`) are left out.
* At most 500 routes, 500 services and 200 certificates.
* While the API cannot be read, the system is down and the last known resources
  are kept.

## Development

`make fake` serves a made up Traefik on `127.0.0.1:8099`. Point the agent at it,
for example with a `.env` file and `make dev`:

```sh
TRAEFIK_URL=http://127.0.0.1:8099
TRAEFIK_METRICS_URL=http://127.0.0.1:8099/metrics
TRAEFIK_POLL_INTERVAL=10s
PATROLON_CORE_URL=http://127.0.0.1:8080
PATROLON_PAIRING_CODE=XXXXXXXX
PATROLON_DATA_DIR=.data
PATROLON_HOST_NAME=traefik-demo
```

Tests: `go test -race ./...`

## License

[GNU Affero General Public License v3.0 or later](LICENSE).

Copyright (C) 2026 Orkun KARAKUŞ

## 🏷️ Releasing

Merge a pull request. When it changes what is shipped (`feat`, `fix`, `perf`,
`refactor`, `revert` or a dependency update), CI releases the next patch version
of the image and tags it.
