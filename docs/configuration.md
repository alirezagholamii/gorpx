# Configuration

Gorpx uses YAML configuration files.

Specify the configuration file when starting the application:

```bash
./gorpx -config gorpx.yaml
```

## Example

```yaml
server:
  address: "127.0.0.1:8080"
  read_header_timeout: 5s
  idle_timeout: 60s
  max_header_bytes: 16384
  max_body_bytes: 10485760

routes:
  - path: /api/
    upstreams:
      - http://localhost:3000
      - http://localhost:3001
    response_header_timeout: 15s

  - path: /app/
    upstreams:
      - http://localhost:4200

  - path: /static/
    root: ./public
```

## Server

| Field | Description |
|---|---|
| `server.address` | Address and port on which Gorpx listens |

Set `server.address` in the configuration file. Use `:8080` to listen on all interfaces.

For local development on the host, prefer `127.0.0.1:8080` to avoid exposing the listener on external network interfaces.

### Metrics

With the optional `server.metrics` block present, Gorpx serves application HTTP
and upstream health metrics at `GET /metrics` on a separate loopback listener.

```yaml
server:
  address: "127.0.0.1:8080"
  metrics:
    address: "127.0.0.1:9090"
```

Omit `metrics` or set it to `null` to leave metrics disabled. An empty block
(`metrics: {}`) selects `127.0.0.1:9090`. An explicit `address` must use a
numeric loopback IP and a port from 1 to 65535. For IPv6, use brackets around
the address, for example `[::1]:9090`.

From Gorpx's network namespace, fetch the metrics with:

```bash
curl --fail http://127.0.0.1:9090/metrics
```

Point Prometheus at the management address. In a container, loopback is scoped
to that container's network namespace. The endpoint uses plain HTTP and relies
on loopback binding for access control. For remote scraping, use a separately
managed authenticated access path. Scrapes bypass application rate limiting
and access logging and are excluded from application HTTP metrics.

| Metric | Type | Labels |
|---|---|---|
| `gorpx_http_requests_total` | Counter | `route`, `method`, `status` |
| `gorpx_http_request_duration_seconds` | Histogram | `route` |
| `gorpx_http_requests_in_flight` | Gauge | None |
| `gorpx_upstream_healthy` | Gauge | `route`, `upstream` |
| `gorpx_upstream_health_checks_total` | Counter | `route`, `upstream`, `outcome` |
| `gorpx_config_reloads_total` | Counter | `result` |
| `gorpx_config_last_reload_success_timestamp_seconds` | Gauge | None |

The HTTP counter and histogram record requests whose handlers return normally.
The in-flight gauge includes active streams and upgraded connections until the handler exits.
Successfully hijacked connections use `status="hijacked"`.

Upstream metrics are exported for routes with active health checks. The
`upstream` label is the one-based position in the route's `upstreams` list,
so reordering the list changes the label mapping. The health gauge starts at
`1`, matching initial eligibility. It falls to `0` on a failed probe and
returns to `1` after a successful probe. Both outcome counters start at zero.
Every completed probe increments either `success` or `failure`, including
repeated outcomes. Probe timeouts count as failures. Shutdown-canceled probes
leave the previous gauge and counters in place.

The reload counter starts at zero for both `result="success"` and
`result="failure"`. It counts completed attempts. Startup, coalesced signals
and attempts abandoned during shutdown do not count. The last-success gauge
is zero until the first activation, then records Unix time in seconds.
A rejection leaves that timestamp unchanged.

HTTP counters, histograms and probe counters accumulate across reloads.
Health gauges reflect only the active upstream positions. Reusing a route
and position continues its counter history even if the destination changes.
Distinct historical route labels remain in the registry until process exit.

## Docker

Set `server.address` to `":8080"` so Gorpx accepts traffic on the container's
network interfaces. Publish the same container port with Docker. For example,
`-p 127.0.0.1:8080:8080` makes the published port accessible on the host's
loopback interface. If you change the YAML port, update the container port in
the mapping.

Mount your YAML file at `/app/gorpx.yaml`, or pass `-config /path/to/file.yaml`
after the image name to use a different mounted path. The working directory is
`/app`, so a relative static root such as `./public` resolves to `/app/public`.
A bind mount or named volume can supply the static directory. The container's
non-root user needs read access to the YAML file and static files, and traverse
access to the static directories. Both mounts can be read-only.

An upstream address using `localhost` refers to the Gorpx container. Use an
address reachable from the container, such as the upstream container's name
on a shared user-defined Docker network.

## Routes

Each route contains a `path` and exactly one destination type.

| Field | Description |
|---|---|
| `path` | URL path prefix, beginning and ending with `/` |
| `upstreams` | Non-empty list of HTTP or HTTPS destinations |
| `root` | Local directory containing static files |
| `response_header_timeout` | Optional timeout for reverse-proxy routes |
| `health_check` | Optional [upstream health checks](#upstream-health-checks) for reverse-proxy routes |

Routes use literal URL path prefixes. Wildcard patterns are not supported.

### Reverse proxy

```yaml
routes:
  - path: /api/
    upstreams:
      - http://localhost:3000
```

A request to `/api/users` is forwarded to `http://localhost:3000/api/users`.

Gorpx preserves the incoming request path.

The `upstreams` field must contain at least one URL, even when a route has only one backend.

### Round-robin load balancing

Gorpx supports multiple upstream servers using round-robin load balancing.

```yaml
routes:
  - path: /api/
    upstreams:
      - http://localhost:3000
      - http://localhost:3001
      - http://localhost:3002
```

For sequential requests, Gorpx selects upstreams in the following order:

| Request | Selected upstream |
|---|---|
| 1 | `localhost:3000` |
| 2 | `localhost:3001` |
| 3 | `localhost:3002` |
| 4 | `localhost:3000` |
| 5 | `localhost:3001` |
| 6 | `localhost:3002` |

Each route maintains an independent, concurrency-safe round-robin selector.

Under concurrent traffic, selection remains balanced, but responses may complete in a different order.

**Failure behaviour:**

- When health checks are disabled, unavailable upstreams remain in the round-robin rotation.
- When Gorpx cannot connect to the selected upstream or times out waiting for its response headers, it normally returns HTTP 502 Bad Gateway.
- Gorpx does not retry failed requests against another upstream.

Round-robin distributes requests by selection count. It does not consider backend load, response times or connection counts.

### Upstream health checks

Starting in v0.5.0, reverse-proxy routes can enable active health checks with a `health_check` block. The block works with one or more upstreams. Omitting it disables health checks for the route.

```yaml
routes:
  - path: /api/
    upstreams:
      - http://localhost:9001
      - http://localhost:9002
    health_check:
      path: /health
      interval: 10s
      timeout: 2s
```

Within an enabled block, omitted or empty settings use these defaults.

| Setting | Default | Description |
|---|---|---|
| `path` | `/health` | Path requested directly on each upstream |
| `interval` | `10s` | Interval between probe ticks |
| `timeout` | `2s` | Time limit for the probe to receive response headers |

All upstreams are initially treated as healthy. Gorpx sends an HTTP GET probe to the configured path on each upstream as soon as monitoring starts, then probes periodically. An HTTP 2xx status marks the upstream healthy. Any other status, a timeout or a connection error marks it unhealthy. Gorpx does not follow redirects.

Round-robin selection skips unhealthy upstreams. A successful probe returns a recovered upstream to the rotation. When all upstreams on a route are marked unhealthy, Gorpx returns HTTP 503 Service Unavailable for requests to that route.

**Validation rules**

- Only reverse-proxy routes with `upstreams` can use `health_check`.
- The probe path must start with `/`. It cannot start with `//` or contain `?`, `#`, `{`, `}`, `%`, backslashes, spaces, tabs, carriage returns or line feeds. Path segments of `.` or `..` are also rejected.
- `interval` and `timeout` must be positive Go durations. The timeout must not exceed the interval.

Invalid health-check settings prevent Gorpx from starting.

### Static files

```yaml
routes:
  - path: /static/
    root: ./public
```

A request to `/static/style.css` serves `./public/style.css`.

Relative filesystem paths are resolved from the process's working directory.

Static-file serving is restricted to the configured root directory. Directory listings are disabled, and paths that escape the configured root through symbolic links are rejected.

Only use directories containing files intended for public access.

## Route validation

Gorpx validates routes at startup.

- Route paths must start and end with `/`. The root prefix `/` is valid.
- Route paths cannot contain spaces, tabs, `.` or `..` segments, or repeated slashes.
- Route paths use literal prefixes. Wildcard patterns and percent escapes are rejected.
- Duplicate route paths are rejected.
- Each route must define exactly one of `upstreams` or `root`.
- The `upstreams` list must contain at least one URL.
- Every upstream URL must use `http` or `https`.
- Upstream URLs cannot contain custom base paths, query strings, fragments or user information.
- Explicit upstream ports must be valid TCP port numbers.
- Static-file roots must exist and be directories.
- `response_header_timeout` is allowed only on reverse-proxy routes.

Invalid configurations cause Gorpx to return an error during startup.
Errors for rejected upstream URLs include the route path, the upstream's
one-based position in the list, and a reason. The URL itself is omitted.

### Breaking configuration change in v0.4.0

Gorpx v0.4.0 uses `upstreams` for all reverse-proxy routes.

The previous singular `upstream` field is no longer supported.

Old configuration:

```yaml
routes:
  - path: /api/
    upstream: http://localhost:3000
```

New configuration:

```yaml
routes:
  - path: /api/
    upstreams:
      - http://localhost:3000
```

Existing configuration files must be updated to use the new format.

## Server timeouts

Gorpx supports configurable HTTP server timeouts.

```yaml
server:
  address: ":8080"
  read_header_timeout: 5s
  body_read_timeout: 30s
  idle_timeout: 60s
```

All timeout settings are optional.

| Setting | Default | Description |
|---|---|---|
| `read_header_timeout` | `5s` | Maximum time allowed to read incoming HTTP request headers |
| `body_read_timeout` | `30s` | Maximum time Gorpx waits for each request-body read or for HTTP/1 request-body cleanup |
| `idle_timeout` | `60s` | Maximum time to wait for another request on an idle keep-alive connection |

### Supported duration formats

Timeout values use Go duration syntax:

- `500ms` — 500 milliseconds
- `10s` — 10 seconds
- `2m` — 2 minutes
- `1h` — 1 hour

Timeout values must be greater than zero. Invalid, zero or negative durations cause Gorpx to reject the configuration at startup.

### Default values

Omitted or empty timeout settings use the defaults in the table.

### Streaming

These settings do not impose a maximum duration on an entire proxied request or response.

Each read of a streamed upload gets a fresh `body_read_timeout`. An upload can
take longer than this setting in total while reads keep making progress. If a
body read times out after forwarding starts, the upstream may already have
received part of the body. The client may receive a proxy error or a closed
connection.

For HTTP/1, Gorpx also starts the deadline before dispatching a request with a
body. If the handler leaves data unread, the HTTP server's cleanup uses the
active deadline. Once the handler reads to the end of the body, Gorpx clears
the deadline.

Gorpx deliberately avoids a general write timeout for now to preserve streaming behaviour.

## HTTP request size limits

Gorpx supports configurable HTTP request-header and body-size limits.

```yaml
server:
  address: ":8080"
  max_header_bytes: 16384
  max_body_bytes: 10485760
```

Both settings are optional.

| Setting | Default | Description |
|---|---|---|
| `max_header_bytes` | 16384 (16 KiB) | Maximum HTTP request-header size in bytes |
| `max_body_bytes` | 10485760 (10 MiB) | Maximum HTTP request-body size in bytes |

### Configuration rules

- Values must be non-negative integers representing bytes.
- Omitting a setting uses its default value.
- Setting a value to `0` also uses the default.
- Negative values are rejected during configuration validation.
- Values such as `10MB` are not supported.

### Request-body behaviour

Requests with a declared `Content-Length` greater than `max_body_bytes` are rejected with HTTP 413 Content Too Large.

For requests with an unknown body size, Gorpx enforces the limit while streaming the body.

Gorpx does not buffer complete request bodies in memory.

If a streamed request exceeds the limit after forwarding has begun, the client may receive a transport error or a different HTTP status, such as 502.

The upstream server may receive part of the request before the limit is reached.

### Header limits

Gorpx uses Go's `http.Server.MaxHeaderBytes` setting to limit incoming request headers.

The HTTP server may use a small amount of additional internal buffering beyond the configured header limit.

## HTTP rate limiting

Add a `rate_limit` block under `server` to enable request rate limiting.

```yaml
server:
  rate_limit:
    requests_per_second: 10
    burst: 20
    max_clients: 10000
```

| Field | Description |
|---|---|
| `requests_per_second` | Required positive integer. Tokens added to each client's bucket per second. |
| `burst` | Required positive integer, up to 9,223,372,036 on 64-bit builds. Bucket capacity and the number of immediate requests a full bucket allows. |
| `max_clients` | Positive integer. Maximum number of client buckets per instance. Defaults to 10,000 when omitted or set to YAML `null`. |

Rate limiting is disabled when the block is omitted or set to YAML `null`.
Each direct TCP peer IP
gets a bucket shared across all configured proxy and static routes in a Gorpx
instance. A new bucket starts full and each admitted request uses one token,
including requests that the configured router redirects or answers with a 404.
The built-in `GET` and `HEAD` handlers for `/` and `/health` bypass the limiter,
as do active upstream probes. A body whose declared size exceeds the configured
limit receives HTTP 413 before spending a token.

Clients behind the same NAT or forward proxy share a budget. If Gorpx runs
behind an ingress proxy or load balancer, the limiter sees that proxy's TCP
peer address. Gorpx derives the bucket solely from that address, ignoring
incoming `Forwarded` and `X-Forwarded-For` values. Enforce end-user IP limits
at the ingress when it provides the client identity.

When a bucket has fewer than one token, Gorpx returns HTTP 429 with
`Retry-After` in whole seconds, rounded up. Requests sharing the same IP can
compete for the next token. When the client table is full, a new peer can
reclaim the oldest entry once enough time has passed since its last admitted
request to refill the entire bucket. If an entry cannot be reclaimed, a new
peer receives HTTP 503 without a `Retry-After` header. Both responses carry a
request ID and `Cache-Control: no-store`.

## HTTP request logging

Gorpx uses Go's `log/slog` package for structured HTTP request logging.

Access logs include:

| Field | Description |
|---|---|
| `method` | HTTP request method |
| `path` | Request URL path |
| `status` | HTTP response status code |
| `duration_ms` | Request duration in milliseconds |
| `client_ip` | IP address of the direct client connection |
| `request_id` | Gorpx-generated request correlation ID |
| `aborted` | Whether the handler terminated through a panic, including an aborted response |

Gorpx generates a unique request ID for each incoming request.

The ID is returned to clients through the `X-Request-ID` response header and forwarded to upstream services.

Client-provided request IDs are replaced by Gorpx-generated identifiers.

The generated request ID is restored in outgoing proxy requests after hop-by-hop headers have been removed.

### Upstream error logging

When a request to a selected upstream fails before response headers are sent, Gorpx records a structured error log containing:

- The selected upstream host.
- The request path.
- The generated request ID.
- The underlying error details.

The selected upstream is tracked per request, so concurrent requests do not overwrite each other's error context.

### Aborted responses

A proxied response may begin successfully but fail while its body is being transferred.

For example, an upstream might send HTTP 200 and then close its connection before completing the response.

In this situation, Gorpx preserves the committed HTTP status and records the aborted outcome separately.

An aborted response is not necessarily an HTTP 502 response, because response headers may already have been sent to the client.

### Privacy considerations

Gorpx does not intentionally log request bodies, authorisation headers or URL query parameters in its access logs.

The `client_ip` field is derived from the direct connection address rather than untrusted forwarding headers.

## Upstream response-header timeout

Gorpx allows each reverse-proxy route to configure its own upstream response-header timeout.

```yaml
routes:
  - path: /api/
    upstreams:
      - http://localhost:3000
      - http://localhost:3001
    response_header_timeout: 30s

  - path: /reports/
    upstreams:
      - http://localhost:4000
    response_header_timeout: 2m
```

### Configuration

| Setting | Default | Description |
|---|---|---|
| `response_header_timeout` | `15s` | Maximum time to wait for upstream response headers |

The setting is optional and applies only to reverse-proxy routes.

Supported values follow Go's duration syntax, including `500ms`, `15s`, `1m` and `2m`.

Timeout values must be greater than zero. Invalid, zero or negative values cause Gorpx to reject the configuration at startup.

### Behaviour

If the selected upstream does not return response headers before the configured timeout expires, Gorpx normally returns HTTP 502 Bad Gateway.

The timeout does not limit the time required to stream the upstream response body.

For routes with multiple upstreams, the same timeout applies to each selected upstream.

A timeout does not automatically trigger a retry against another upstream.

### Static routes

`response_header_timeout` is not supported for static-file routes.

The following configuration is invalid:

```yaml
routes:
  - path: /static/
    root: ./public
    response_header_timeout: 30s
```

Configurations that omit the timeout use the default of 15 seconds.

## Configuration reload

On Unix, Gorpx rereads the original `-config` path (default `gorpx.yaml`)
when it receives SIGHUP. Other platforms require a restart. There is no file
watcher or reload HTTP endpoint.

1. Write the complete configuration. To avoid reading a partial edit, write
   a temporary file in the same directory and rename it over the original.
   Keep the file readable by the Gorpx process.
2. Send `kill -HUP <pid>` to the running Gorpx process. Use its actual process
   ID. Gorpx processes one reload at a time and keeps at most one pending
   notification. Each attempt reads the file again.
3. Check the JSON logs. `configuration reload validated` means the YAML passed
   validation. Wait for `configuration reload activated` before relying on the
   change. If you see `configuration reload rejected`, correct the file and
   send SIGHUP again. The previous configuration continues serving requests.

| Settings | Behaviour |
|---|---|
| All `routes` fields | Add, remove or replace routes, static roots, upstreams, response-header timeouts and health checks live |
| `server.body_read_timeout`, `server.max_body_bytes` | Apply to newly dispatched requests |
| `server.rate_limit` | Enable, disable or change the policy live |
| `server.address`, `server.read_header_timeout`, `server.idle_timeout`, `server.max_header_bytes` | Restart required |
| Enabling or disabling `server.metrics`, changing `server.metrics.address` | Restart required |

A change requiring restart rejects the entire file, including any route
changes. Gorpx compares settings after defaults and duration parsing, so
`5s` and `5000ms` are equivalent.

Both listeners stay open. New requests on existing keep-alive connections
see the replacement. In-flight requests, streams and upgraded connections
keep their original handlers until they finish. Old static handlers still
read from the filesystem, so keep their files available during the transition.

Each activation resets round-robin positions and initially treats all
upstreams as eligible. A previously unhealthy upstream can receive traffic
until its first new probe completes. Obsolete probes stop even while old
streams remain active. Client rate-limit balances survive when all effective
policy settings are unchanged. A changed or re-enabled policy starts fresh.

## Limitations

- No automatic HTTPS or certificate management.
- No passive upstream health checks or circuit breakers.
- No automatic retries of failed proxied requests at the routing layer.
- No weighted or least-connections load balancing.
- No URL prefix rewriting.
- No built-in authentication or access-control system.

Gorpx is currently intended for development and controlled testing environments.
