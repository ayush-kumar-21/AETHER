#!/usr/bin/env bash
#
# Run Aether: the Tauri frontend, the HTTP proxy for Bruno, or both together.
#
# Usage:
#   ./run.sh              run the desktop app (default)
#   ./run.sh build        build the backend binary into backend/aether, and the sidecar
#   ./run.sh proxy        run the HTTP proxy on localhost:8765
#   ./run.sh proxy 9000   run the proxy on port 9000
#   ./run.sh all          run both the proxy and the desktop app
#   ./run.sh android      run the app on a connected Android device or emulator
#   ./run.sh ios          run the app on a connected iPhone or simulator
#   ./run.sh train        regenerate data, retrain the classifier, refresh parity.json
#   ./run.sh proto        regenerate backend/sys/pb from proto/aether_sys.proto
#   ./run.sh sidecar      build the aether-sys binary into rust/target/debug
#
# To use with Bruno for API testing:
#   1. Start the proxy: ./run.sh proxy
#   2. Open Bruno and connect to localhost:8765
#   3. Run requests to test the backend via HTTP
#
# The Go backend is spawned by either route. The Tauri shell finds it by walking
# up from the working directory for a `backend/` holding a go.mod, then runs it
# with `go run` so a backend edit takes effect without a separate build. The
# proxy spawns a built binary the same way and relays its pipes over HTTP, so
# Bruno can drive the real backend and monitor responses and logs.
#
# Extra arguments to `./run.sh` with no mode go to `tauri dev`:
#   ./run.sh --release
set -euo pipefail

root="$(cd "$(dirname "$0")" && pwd)"
mode="${1:-app}"

# `npm ci` rather than `install` when the lockfile is authoritative: a dev tree
# that silently drifts from it is how two machines end up with different Vite
# majors and only one of them builds.
ui_deps() {
  [ -d "$root/frontend/node_modules" ] || (cd "$root/frontend" && npm ci)
}

build_sidecar() {
  cargo build --manifest-path "$root/rust/Cargo.toml"
}

build_backend() {
  cd "$root/backend"
  go build -o aether ./cmd/aether
  build_sidecar
}

case "$mode" in
  build)
    build_backend
    echo "built $root/backend/aether and $root/rust/target/debug/aether-sys" >&2
    ;;
  sidecar)
    build_sidecar
    echo "built $root/rust/target/debug/aether-sys" >&2
    ;;
  all)
    proxy_port="${2:-8765}"
    build_backend
    echo "Starting proxy on port $proxy_port..." >&2
    echo "  Bruno: http://localhost:$proxy_port" >&2
    AETHER_BACKEND_CMD="$root/backend/aether" go run ./cmd/proxy "$proxy_port" &
    proxy_pid=$!
    trap 'kill $proxy_pid 2>/dev/null || true' EXIT

    sleep 1  # Give the proxy time to bind
    ui_deps
    cd "$root/frontend"
    npm run tauri dev -- "${@:2}"
    ;;
  proxy)
    port="${2:-8765}"
    build_backend
    echo "Starting proxy on port $port..." >&2
    echo "  Bruno: http://localhost:$port" >&2
    exec env AETHER_BACKEND_CMD="$root/backend/aether" go run ./cmd/proxy "$port"
    ;;
  app)
    ui_deps
    cd "$root/frontend"
    exec npm run tauri dev -- "${@:2}"
    ;;
  android|ios)
    # Mobile carries the same interface and the same protocol client. What it
    # does not carry is the engine — see "Platform support" in the README for
    # what that means on each of the two.
    ui_deps
    cd "$root/frontend"
    exec npm run tauri "$mode" dev -- "${@:2}"
    ;;
  train)
    cd "$root/python"
    python3 -m pip install -q -e '.[dev]' \
      && python3 -m aether_train.generate \
      && python3 -m aether_train.train \
      && python3 -m aether_train.parity
    ;;
  proto)
    if ! command -v protoc >/dev/null 2>&1; then
      echo "protoc not found; install it with: brew install protobuf" >&2
      exit 1
    fi
    cd "$root"
    PATH="$PATH:$(go env GOPATH)/bin" protoc \
      --proto_path=proto \
      --go_out=backend/sys/pb --go_opt=paths=source_relative \
      --go-grpc_out=backend/sys/pb --go-grpc_opt=paths=source_relative \
      proto/aether_sys.proto
    echo "regenerated backend/sys/pb" >&2
    ;;
  -*)
    # No mode, just flags — they are for `tauri dev`. Without this the flag is
    # read as the mode and the script prints usage at someone who typed
    # something perfectly reasonable.
    ui_deps
    cd "$root/frontend"
    exec npm run tauri dev -- "$@"
    ;;
  *)
    echo "usage: $0 [app|android|ios|build|proxy [port]|all [port]|train|proto|sidecar] [tauri-args...]" >&2
    exit 1
    ;;
esac
