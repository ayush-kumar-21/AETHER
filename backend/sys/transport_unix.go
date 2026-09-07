//go:build !windows

package sys

import (
	"path/filepath"

	"google.golang.org/grpc"
	"google.golang.org/grpc/credentials/insecure"
)

// sidecarAddr is the transport address the sidecar and client agree on:
// tokio::net::UnixListener is #[cfg(unix)], so on unix that address is a Unix
// domain socket file inside the runtime directory.
func sidecarAddr(runtimeDir string) string {
	return filepath.Join(runtimeDir, "aether.sock")
}

// dialSidecar connects to the sidecar's Unix domain socket.
func dialSidecar(addr string) (*grpc.ClientConn, error) {
	return grpc.NewClient("unix://"+addr, grpc.WithTransportCredentials(insecure.NewCredentials()))
}
