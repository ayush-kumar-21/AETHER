//go:build windows

package sys

import (
	"context"
	"net"
	"path/filepath"

	"github.com/Microsoft/go-winio"
	"google.golang.org/grpc"
	"google.golang.org/grpc/credentials/insecure"
)

// sidecarAddr is the transport address the sidecar and client agree on. On
// Windows, tokio::net::UnixListener is unavailable, so the sidecar serves a
// named pipe instead of a socket file — runtimeDir is still used, only to
// derive a name unique per Sidecar instance, since pipes live in the kernel's
// \\.\pipe\ namespace rather than the filesystem.
func sidecarAddr(runtimeDir string) string {
	return `\\.\pipe\aether-sys-` + filepath.Base(runtimeDir)
}

// dialSidecar connects to the sidecar's named pipe via go-winio, through a
// custom gRPC dialer — grpc.NewClient has no built-in named-pipe scheme.
func dialSidecar(addr string) (*grpc.ClientConn, error) {
	dialer := func(ctx context.Context, _ string) (net.Conn, error) {
		return winio.DialPipeContext(ctx, addr)
	}
	return grpc.NewClient("passthrough:///"+addr,
		grpc.WithContextDialer(dialer),
		grpc.WithTransportCredentials(insecure.NewCredentials()))
}
