# Gorpx v1.3.0 configuration reload

Prepare complete generations for explicit Unix SIGHUP reload. Keep listeners,
request lifetimes and cumulative metrics stable. Reject invalid configurations
and changes to process settings. Preserve existing YAML and shutdown behaviour.

## Done

- [x] Reviewed architecture against 083ab378. Task 1 covered construction and
  transport ownership. Task 5 transferred runner ownership to generations.

- [x] Task 1 extracted the handler chain in internal/server/generation.go.
  internal/router/router.go retains the runners and proxy handlers built in
  internal/proxy/proxy.go. No probes or dials start during construction.
  Discarding an incomplete router requires no active transport shutdown.
- [x] TestIntegrationGenerationResources passed ten runs. TestBuildDiscardsPartialRouter
  passed under the race detector. The integration race suite, fresh-context
  review and ./scripts/verify.sh HEAD passed with Go 1.27.4.

- [x] Task 2 added generation.prepareReload in internal/server/reload.go.
  It compares normalized process settings and reports
  only safe diagnostics. Unchanged limits reuse the middleware client table.
  internal/metrics now prepares private health gauges and binds counters at
  activation. Call activateMetrics exactly once before starting runners.
- [x] Focused config, metrics, limiter and candidate tests passed. The uncached
  server integration and preparation tests passed under the race detector.
  Fresh-context review found no issues and ./scripts/verify.sh HEAD passed.

- [x] Task 3 installed internal/server/runtime.go as the stable application
  handler. Registration and publication use the same RWMutex. Only wait on
  requests after publish returns the retired generation. Never republish it.
  The manager activates gauges before replacement runners start.
- [x] Runtime and generation tests passed ten runs under the race detector.
  The full HTTP integration race suite passed, including proxy streaming,
  keep-alive reuse, metric continuity and the existing upgrade tests.
  Fresh-context review found no issues and ./scripts/verify.sh HEAD passed.

- [x] Task 4 added cmd/gorpx/reload.go and platform-specific subscription
  helpers. The worker reads the startup path through config.LoadForReload,
  which uses the existing strict loader and strips sensitive diagnostics.
  generation.prepareReload now accepts the validated configuration.
- [x] An isolated Unix subprocess received SIGHUP. The Windows amd64 CLI
  cross-build, help and missing-file checks and HTTP integration race tests passed.
  Worker race tests passed 20 runs. CLI and server race tests and
  ./scripts/verify.sh HEAD passed. Fresh review found no blocking issues.

- [x] Task 5 wired SIGHUP to the running CLI after listener binding.
  internal/server/runtime.go starts generation health workers, rejects late
  publication, retires previous probes independently of HTTP requests and
  waits for transport cleanup. The CLI bounds the reload worker wait by the
  shared shutdown deadline. Health runners must honor context cancellation.
- [x] Focused runtime and stream tests passed ten times under the race detector.
  A race-enabled CLI smoke test rejected malformed YAML, applied five SIGHUP
  reloads on a single keep-alive connection and exited cleanly on SIGTERM.
  CLI help, missing-file and full CLI and server race checks passed.
  Fresh review found no blockers and ./scripts/verify.sh HEAD passed.
- [x] Updated the README, architecture and configuration reference for the
  now-enabled Unix signal path. No automatic watching or HTTP trigger.

- [x] Task 6 registered reload results and the last successful reload timestamp
  once per runtime. Updated README.md, docs/configuration.md and docs/architecture.md.
- [x] cmd/gorpx/reload_integration_unix_test.go passed five consecutive runs
  with the race detector. The CLI subprocess kept a stream and an upgraded
  connection open across two rejected and two successful reloads, preserved
  request counts and drained the retired upgrade during SIGTERM.
- [x] Final checks passed with Go 1.27.4 on macOS arm64. The independent
  review found no blockers. ./scripts/verify.sh HEAD, the integration race
  suite, go test -race -count=1 ./cmd/gorpx ./internal/server, CLI help and
  missing-file checks, and the Windows amd64 cross-build passed.

## Failed / Dead Ends

- The sandbox blocked Go cache writes. Formatting and tests passed with elevated cache access.

## Next Steps

All six implementation tasks are complete. Changes remain uncommitted in
the working tree. No dependency, branch, release or tag changes were made.
