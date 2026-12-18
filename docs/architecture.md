# Gorpx Architecture

Gorpx is a lightweight HTTP reverse proxy and web server written in Go.

## Design Principles

- Simplicity over complexity.
- Use Go's standard library whenever possible.
- Keep packages focused on a single responsibility.
- Avoid unnecessary abstractions and dependencies.
- Prioritise reliability, maintainability, and testability.

See the [repository map](../AGENTS.md#repository-map) for package ownership.

## Startup and shutdown

The CLI loads a single YAML document, rejects unknown fields, applies defaults,
and validates the configuration. It passes the configuration to
`server.NewWithManagement`, which assembles the application server, any health
runners for configured proxy routes, and the optional metrics server. The CLI
binds the configured listeners before starting health runners. A bind failure
closes any listener already bound.

On Unix, a single SIGHUP worker rereads the startup path. Its one-slot signal
channel coalesces bursts. YAML loading, process setting checks and construction
of a replacement handler happen outside the dispatch lock. The application
handler registers each request with the active generation under a read lock,
then releases the lock before dispatch. Publication takes the write lock.
Retirement cancels obsolete probes and waits for workers and registered
requests before closing idle upstream connections. Both listeners stay open.

On interrupt or termination, the CLI blocks publication under the same lock
and stops accepting new connections and upgrades. A late candidate is discarded.
The reload worker shares the shutdown deadline in case filesystem I/O stalls.
In-flight HTTP requests and established upgrades share a ten-second
grace period with the management listener. Gorpx closes connections still open
when the budget expires, including both ends of upgraded proxy sessions. On
exit from serving, it cancels the health runners and waits for them to stop.

## HTTP Request Lifecycle

Gorpx applies the header size, header read timeout, and idle timeout through
`net/http`. Requests that reach the handler pass through this chain.

```text
Client
  |
  v
net/http server
  |
  v
Upgrade tracking -> generation dispatch
  |
  v
Logging -> Request ID -> Body read deadline -> Body size limit
  |
  v
Server mux
  |
  +-- GET / and HEAD /             -> built-in greeting
  +-- GET /health and HEAD /health -> built-in health response
  |
  +-- Other requests -> optional rate limiter -> configured route mux
                          +-- Static handler -> open files within the configured root
                          +-- Proxy handler  -> select and forward to an upstream
                          +-- No match       -> 404 Not Found
```

The body read deadline applies to each read from the client and bounds HTTP/1
request-body cleanup when the handler leaves data unread. Static routes
serve files under their configured roots. Proxy routes select upstreams in
round-robin order and rebuild the forwarding headers. Optional active probes
update which upstreams are eligible for selection. If no upstream is eligible,
the proxy returns HTTP 503.

The optional rate limiter keeps a bounded, in-memory token bucket table keyed
by the TCP peer IP. It reclaims fully refilled entries on demand when the table
reaches capacity. Quota and capacity rejections occur before configured route
dispatch and go through the existing request ID and logging middleware.

See the [configuration reference](configuration.md) for route syntax, limits,
timeouts, and health-check settings.

## Observability

The management server serves `GET /metrics` from a separate loopback listener
with its own HTTP timeouts. Scrapes bypass application rate limiting and access
logging.

With metrics enabled, the application server creates a private Prometheus
registry. HTTP instrumentation shares the access logger's request timer and
response recorder. It uses configured route prefixes where a handler is
selected. Requests that end before selection use `unrouted`. Streams and
upgrades count as in flight until the handler exits. Each completed active
probe updates the upstream eligibility gauge and increments its outcome
counter after the scheduler updates the selector.

The process owns one registry. Each generation prepares private health gauges.
Activation switches the gauge collection atomically and binds the new probes
to cumulative outcome counters. A late observation from a retired worker can
update only its own generation’s gauges. The CLI records the result of each
completed reload, including file and validation failures.
[Metrics configuration](configuration.md#metrics)

## Testing

Gorpx uses Go's standard `testing` and `net/http/httptest` packages.

Tests are organised into two categories:

- **Unit tests:** Verify individual packages, including configuration, routing, proxying, and middleware.
- **Integration tests:** Verify that multiple components work together to process HTTP requests correctly.

Integration tests use temporary HTTP servers and filesystem directories to avoid dependencies on external services.

Run all tests using:

```bash
go test ./...
```

Run tests with race detection:

```bash
go test -race ./...
```

## Dependencies

Gorpx uses Go's standard library wherever possible. External dependencies should be introduced only when they provide clear value.

## License

ISC License.
