# Gorpx

**Gorpx (Go Reverse Proxy)** is a lightweight, open-source HTTP reverse proxy and static web server written in Go.

Built for simplicity, Gorpx provides configurable routing, structured logging, and basic server lifecycle management with minimal dependencies.

> **Status:** Experimental. Gorpx is under active development and has not yet been hardened for public-facing production deployments.

## Features

- HTTP reverse proxy
- Path-based routing
- YAML configuration
- Static file serving
- Structured request logging
- [Explicit configuration reload on Unix](docs/configuration.md#configuration-reload) with SIGHUP
- Graceful shutdown for HTTP requests and upgraded connections
- Basic upstream error handling
- Optional active upstream health checks
- Optional per-IP request rate limiting ([configuration](docs/configuration.md#http-rate-limiting))
- Optional Prometheus HTTP, upstream health and reload metrics on a loopback listener ([configuration](docs/configuration.md#metrics))

## Getting Started

### Install a release binary

For a release that includes binaries, download the archive for your platform
and `SHA256SUMS` from that release's **Assets** section. Go is only required
when building from source. [GitHub Releases](https://github.com/alirezagholamii/gorpx/releases)

| Platform | Example archive for `v1.0.0` |
| --- | --- |
| Linux x86-64 | `gorpx_v1.0.0_linux_amd64.tar.gz` |
| Linux ARM64 (AArch64) | `gorpx_v1.0.0_linux_arm64.tar.gz` |
| macOS Intel | `gorpx_v1.0.0_darwin_amd64.tar.gz` |
| macOS Apple silicon | `gorpx_v1.0.0_darwin_arm64.tar.gz` |
| Windows x86-64 | `gorpx_v1.0.0_windows_amd64.zip` |

#### Linux and macOS

Open a terminal in the download directory, set `archive` to your downloaded
filename, and run the checksum command for your OS.

```bash
archive=gorpx_v1.0.0_darwin_arm64.tar.gz
# Linux
awk -v name="$archive" '$2 == name' SHA256SUMS | sha256sum -c -
# macOS
awk -v name="$archive" '$2 == name' SHA256SUMS | shasum -a 256 -c -
```

If verification reports `OK`, extract the binary to a directory you own and
add it to your current shell's `PATH`. To keep it on your `PATH` in new
terminals, add the export line to your shell's startup file.

```bash
mkdir -p "$HOME/.local/bin" && tar -xzf "$archive" -C "$HOME/.local/bin" gorpx
export PATH="$HOME/.local/bin:$PATH"
gorpx -h
```

#### Windows

Open PowerShell in the download directory and set `$archive` to your downloaded
filename. The commands verify the ZIP before extracting it and adding its
directory to your current session's `PATH`.

```powershell
$archive = 'gorpx_v1.0.0_windows_amd64.zip'
$entry = Get-Content -LiteralPath 'SHA256SUMS' |
    Where-Object { ($_ -split '  ', 2)[1] -ceq $archive }
$expected = ($entry -split '  ', 2)[0]
if ((Get-FileHash -LiteralPath $archive -Algorithm SHA256).Hash -ne $expected) {
    throw "SHA-256 verification failed for $archive."
}

$bin = Join-Path $HOME 'gorpx-bin'
Expand-Archive -LiteralPath $archive -DestinationPath $bin -Force -ErrorAction Stop
$env:Path = "$bin;$env:Path"
gorpx -h
```

For new terminals, add the `gorpx-bin` directory under your home directory to
your user `Path` in Windows Environment Variables.

### Build from source

Install Go 1.27.4 or later (see `go.mod`), then clone and build the repository.

```bash
git clone https://github.com/alirezagholamii/gorpx.git
cd gorpx
go build ./cmd/gorpx
```

### Configuration

Create a file named `gorpx.yaml`:

```yaml
server:
  address: "127.0.0.1:8080"

routes:
  - path: /api/
    upstreams:
      - http://localhost:3000

  - path: /static/
    root: ./public
```

### Run

Create the `public` directory next to `gorpx.yaml` if it does not exist.
From the directory containing the config, start the installed binary.

```bash
gorpx -config gorpx.yaml
```

For a source build in the current directory, use `./gorpx -config gorpx.yaml`
on Linux and macOS or `.\gorpx.exe -config gorpx.yaml` in PowerShell.

Gorpx will listen on `127.0.0.1:8080`.

Requests to `/api/` are forwarded to the configured upstream. Requests to `/static/` are served from the local `public` directory.

Routes preserve their incoming URL prefix when proxying. For example, `/api/users` is forwarded as `/api/users`.

### Reload on Unix

Save the complete YAML file at the same path. Send SIGHUP to the Gorpx process
with `kill -HUP <pid>`, replacing `<pid>` with its process ID. Look for
`configuration reload activated` or `configuration reload rejected` in the JSON
logs. Existing streams and upgraded connections continue on their original
upstreams. See [configuration reload](docs/configuration.md#configuration-reload)
for settings that require a restart.

### Run with Docker

From the repository root, build the image:

```sh
docker build -t gorpx:local .
```

Save this example as `gorpx.docker.yaml` to serve the repository's `public` directory:

```yaml
server:
  address: ":8080"

routes:
  - path: /static/
    root: /app/public
```

Mount the configuration and static files read-only, and publish the port on
the host's loopback interface:

```sh
docker run --rm -d --name gorpx --stop-timeout 15 \
  -p 127.0.0.1:8080:8080 \
  --mount "type=bind,source=$PWD/gorpx.docker.yaml,target=/app/gorpx.yaml,readonly" \
  --mount "type=bind,source=$PWD/public,target=/app/public,readonly" \
  gorpx:local
curl -fsS --retry 5 --retry-connrefused http://127.0.0.1:8080/health
curl -fsS http://127.0.0.1:8080/static/hello.txt
docker stop gorpx
```

The 15-second stop timeout gives Gorpx time to finish its graceful shutdown.
See the [Docker configuration guide](docs/configuration.md#docker) for paths,
permissions, and upstream addresses inside the container.

## Documentation

- [Configuration](docs/configuration.md)
- [Architecture](docs/architecture.md)
- [Contributing](CONTRIBUTING.md)

## Development

Run the test suite:

```bash
go test ./...
```

Run tests with race detection:

```bash
go test -race ./...
```

## License

Gorpx is licensed under the [ISC License](LICENSE).
