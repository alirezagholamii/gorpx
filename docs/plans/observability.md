# Gorpx v1.2.0 Observability

Add optional Prometheus metrics for completed requests, request duration,
in-flight requests, active upstream eligibility and probe outcomes. Preserve
application routing, rate limiting, streaming, upgrades and existing YAML.

## Done

- [x] Reviewed the v1.1.0 request chain, health workers and existing tests.
- [x] Created the `feat/observability` branch.
- [x] Added strict decoding and loopback address validation for `server.metrics`.
  Omission and YAML `null` disable it. An empty block selects `127.0.0.1:9090`.
- [x] Passed the focused configuration tests and `./scripts/verify.sh` with
  loopback access. A fresh diff review found no issues.
- [x] Documented the available metrics settings and pending listener in the
  README, configuration reference and architecture guide.
- [x] Added a private Prometheus registry with the maintainer-approved
  `client_golang` v1.25.0 dependency. HTTP metrics share the access logger's
  timer and status recorder. The route label comes from the selected handler.
  Prefixes containing invalid UTF-8 bytes are escaped for Prometheus labels.
- [x] Passed the focused metrics race tests, full race suite, `go vet ./...`,
  and CLI build. Updated the configuration reference with the HTTP metrics.
- [x] Exposed `GET /metrics` on the optional loopback management listener.
  Both listeners bind before health workers start, and both share the
  existing shutdown deadline.
- [x] Passed the listener tests, full race suite, vet and CLI build. A CLI
  smoke test exercised an application request, a separate scrape and SIGTERM.
- [x] Exposed upstream eligibility and probe outcomes on the same management
  listener. Documented startup values, labels, timeouts and shutdown behavior.
- [x] Verified startup, failure, timeout, recovery and canceled probes through
  the scrape endpoint. Focused race tests, the full race suite, vet and the CLI
  build passed. A fresh review found no blocking issues.

## Failed / Dead Ends

- The default Go build cache is outside the writable sandbox. Use a temporary
  `GOCACHE` for formatting and verification.
- The HTTP tests need loopback socket access. The verifier passed when rerun
  with that access.
- The full verifier reports dependency manifest changes as
  `module:78f02dde55b1e298f054e805` for `go.mod` and
  `module:edc69c0d688a11ea88de36b6` for `go.sum` after adding Prometheus HTTP
  exposition. The maintainer owns exception entries.

## Next Steps

- [ ] Maintainer review of the dependency exception entries and a clean run
  of `./scripts/verify.sh` before merge.
