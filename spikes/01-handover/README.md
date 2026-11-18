# Spike 1 — Graceful Handover & Process Replacement (`spikes/01-handover`)

## Overview & Objective

Yggdrasil Engine targets zero-downtime binary replacement in Linux production containers while developers run locally on Windows. This spike validates:

1. An HTTP/1.1 + `h2c` (ConnectRPC-compatible) Go server exposing `GET /healthz` and `GET /slow` (3-second simulated request).
2. Linux zero-downtime process replacement via `github.com/cloudflare/tableflip v1.2.3` socket inheritance on `SIGUSR2` / `SIGHUP`, plus a built-in Go PID 1 supervisor for containers.
3. A Windows-compatible graceful shutdown implementation separated at compile time using Go build tags (`//go:build unix` vs `//go:build windows`), without single-implementation runtime interfaces.

## Architecture

- **`internal/server/handler.go`**:
  - `GET /healthz`: Returns HTTP `200` JSON (`status`, `pid`, `version`, `os`) with `X-Server-Version`, `X-Server-PID`, and sanitized/propagated `X-Trace-ID`.
  - `GET /slow`: Simulates a 3-second request (`3 * time.Second` default), selecting on `r.Context().Done()` and `time.NewTimer` (`defer timer.Stop()`) so client disconnects abort immediately without leaking timers.
  - Registered on Go stdlib `http.NewServeMux()` (`"GET /healthz"`, `"GET /slow"`) so invalid methods return `405` and unknown routes return `404`.
  - `NewHTTPServer` enables both HTTP/1.1 and unencrypted HTTP/2 (`h2c`) via `http.Protocols` (`SetHTTP1(true)`, `SetUnencryptedHTTP2(true)`) and sets security timeouts: `ReadHeaderTimeout: 5s`, `ReadTimeout: 10s`, `WriteTimeout: 15s`, `IdleTimeout: 60s`, `MaxHeaderBytes: 1 << 20`.
  - Structured JSON logging via `log/slog` to stdout.
- **`cmd/server/run_unix.go` (`//go:build unix`)**:
  - **Worker mode**: Initializes `tableflip.New(tableflip.Options{PIDFile: pidFile, UpgradeTimeout: 15 * time.Second})`, binds via `upg.Listen`, serves HTTP, triggers `upg.Upgrade()` on `SIGUSR2`/`SIGHUP` (logging a warning if `"parent hasn't exited"` during an active drain), signals `upg.Ready()`, and drains in-flight requests via `srv.Shutdown(drainCtx)` (`15s` timeout) when `<-upg.Exit()` closes or on `SIGINT`/`SIGTERM`.
  - **Built-in PID 1 supervisor (`os.Getpid() == 1 && YGG_SUPERVISOR_CHILD != "1"`)**: Spawns the worker child with `YGG_SUPERVISOR_CHILD=1`, traps `SIGCHLD` to reap exited old parents via `syscall.Wait4(-1, &ws, syscall.WNOHANG, nil)` without busy-waiting or zombies, reads `PIDFile` (written atomically by `tableflip` before parent exit) so old parent exits do not terminate the container, and forwards `SIGUSR2`/`SIGHUP`/`SIGTERM`/`SIGINT` to the active `PIDFile` PID across consecutive upgrades.
- **`cmd/server/run_windows.go` (`//go:build windows`)**:
  - Zero `tableflip` or `syscall.SIGUSR2` imports. Binds via `net.ListenConfig`, listens for `os.Interrupt`/`syscall.SIGTERM` via `signal.NotifyContext`, and drains active requests via `srv.Shutdown(drainCtx)` (`15s` timeout).
- **`Dockerfile`**:
  - Multi-stage build (`golang:alpine` -> `alpine:3.21`) compiling static `CGO_ENABLED=0` binaries for `v1.0.0` (`/app/server`) and `v2.0.0` (`/app/server-v2`), running as non-root `USER ygg` (`10001`) with writable `/var/run/ygg` for `tableflip` atomic PID file writes.

## Windows (Dev) vs. Linux (Prod Container) Behavior

| Aspect | Windows (Local Dev) | Linux (Prod / Docker Container) |
|---|---|---|
| Build tag file | `cmd/server/run_windows.go` (`//go:build windows`) | `cmd/server/run_unix.go` (`//go:build unix`) |
| Reload mechanism | Not supported (`Ctrl+C` / `SIGTERM` stops server; process restart required) | `SIGUSR2` / `SIGHUP` triggers `tableflip` `Upgrade()` + `dup` FD inheritance |
| Listening socket during reload | Closed on process stop; brief gap until new process binds | Shared kernel socket FD kept open across parent -> child handover (`0` `connection refused`) |
| In-flight request draining | `srv.Shutdown(15s)` completes in-flight `/slow` before process exits | Old parent closes listener, drains in-flight `/slow` via `srv.Shutdown(15s)` while new child serves new connections |
| Container PID 1 behavior | N/A | Built-in Go PID 1 supervisor keeps container alive across N upgrades and reaps old parents via `Wait4` |

## Key Design Constraints & Findings for v0.1

1. **`WriteTimeout` must exceed longest synchronous handler**: `WriteTimeout` is `15s` so the `3s` `/slow` request is never aborted mid-response. Long-lived streaming RPCs in v0.1 should evaluate `http.ResponseController.SetWriteDeadline`.
2. **Container PID 1 reparenting with `tableflip`**: Running a `tableflip` binary directly as PID 1 (or under `tini`/`dumb-init`) kills the container on the first `SIGUSR2` because the initial process exits after draining. BusyBox `sh` `wait` also busy-loops on reparented grandchildren. The built-in Go PID 1 supervisor solves this cleanly without extra runtime dependencies.
3. **Overlapping `SIGUSR2` during drain**: While the old parent drains `/slow` (`3s`), `tableflip` returns `"parent hasn't exited"` on a new `Upgrade()`. The handler logs this as a warning and keeps serving rather than failing fatally.
4. **Atomic binary swap on Linux**: Replacing the binary on disk must use an atomic rename (`mv server.next server`), never an in-place overwrite (`cp`), to avoid `ETXTBSY`.
5. **Expand/contract DB migrations**: Because old and new binary versions run concurrently during drain, database migrations must remain backward-compatible (expand/contract).

## How to Run & Verify

### 1. Local Go Vet & Unit Tests (Windows)
```powershell
$env:PATH = "C:\Program Files\Go\bin;C:\Users\rahmat\go\bin;" + $env:PATH
cd "d:\Project app\Yggdrasil\spikes\01-handover"
go vet ./...
go test -v ./...
```

### 2. Linux Cross-Compile Check (from Windows)
```powershell
$env:PATH = "C:\Program Files\Go\bin;C:\Users\rahmat\go\bin;" + $env:PATH
$env:GOOS = "linux"; $env:GOARCH = "amd64"
go vet ./...
go build ./...
Remove-Item Env:GOOS, Env:GOARCH
```

### 3. Linux `-race` Test Run (via Docker `golang:alpine`)
*(Windows host lacks `gcc` for `CGO_ENABLED=1 -race`; running inside `golang:alpine` verifies `run_unix.go` and `internal/server` under the Go race detector.)*
```powershell
docker run --rm -v "${PWD}:/src" -w /src golang:alpine sh -c "apk add --no-cache gcc musl-dev >/dev/null && go test -race -v ./..."
```

### 4. End-to-End Docker Handover Verification
Binds container port `8080` to host `127.0.0.1:18081` (`ygg-spike01-e2e`), sends a concurrent 3s `/slow` request and 50ms `/healthz` polling loop across an atomic `v1.0.0 -> v2.0.0` binary swap + 1st `SIGUSR2` (`docker kill -s USR2`), verifies a 2nd `SIGUSR2` (`kill -USR2 $(cat /var/run/ygg/server.pid)`), checks for zero zombie processes, verifies clean `docker stop -t 10` exit `0`, and removes test containers:
```powershell
cd "d:\Project app\Yggdrasil\spikes\01-handover"
.\verify_docker.ps1
```

## Observed Test Results

- **Windows `go vet ./...` & `go test -v ./...` (`go1.27.4 windows/amd64`)**:
  - `yggdrasil/spikes/01-handover/cmd/server`: `PASS` (`TestRunServerStartsAndShutsDownOnContextCancel`)
  - `yggdrasil/spikes/01-handover/internal/server`: `PASS` (7/7 tests: `/healthz`, trace ID generation/sanitization, `/slow` completion & early client-cancel, 405/404 routing, server timeouts/`h2c` protocols, concurrent in-flight `/slow` drain + `h2c` request)
- **Linux `go test -race -v ./...` (`go1.27.4 linux/amd64` in `golang:alpine`)**:
  - `cmd/server`: `PASS` (1/1), `internal/server`: `PASS` (7/7), zero data races detected.
- **Linux cross-compile (`GOOS=linux GOARCH=amd64 go vet ./...; go build ./...`)**: Exit `0`.
- **Docker E2E (`.\verify_docker.ps1`)**:
  - Initial `/healthz`: HTTP `200`, `pid=14`, `version=v1.0.0`, `os=linux`.
  - 1st `SIGUSR2` (`docker kill -s USR2`) after atomic swap `/app/server-v2 -> /app/server` while `/slow` in-flight:
    - In-flight `/slow`: HTTP `200`, `pid=14`, `version=v1.0.0`, `elapsed=3.08s`.
    - Continuous `/healthz` polling (`~50ms` intervals, fresh TCP connections): `79` requests, `0` failures (`0` `connection refused`, `0` non-200), transitioned to `pid=30` (`v2.0.0`).
    - Process table after drain: `old_pid=14` gone, `new_pid=30` running, `0` zombies.
  - 2nd `SIGUSR2` (`kill -USR2 $(cat /var/run/ygg/server.pid)`): transitioned cleanly `pid=30 -> pid=53`, `0` zombies.
  - `docker stop -t 10 ygg-spike01-e2e`: exited with `ExitCode=0`; all `ygg-spike01-*` containers cleaned up.
