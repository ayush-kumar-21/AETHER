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
//
// grpc.WithAuthority is not optional here. The unix:// scheme this package's
// other half uses is built into grpc-go and normalizes :authority for a local
// socket on its own; passthrough:// has no such handling; and without an
// override it derives :authority straight from the dial target — here the
// literal pipe name, backslashes included, which is not a valid RFC 3986
// authority. h2 validates that header on the server side and resets the
// stream: the connection preface (SETTINGS, WINDOW_UPDATE — connection-level
// frames with no :authority) always succeeds, and every real RPC — the first
// per-stream HEADERS frame that carries one — fails immediately, which is
// exactly the shape this bug had before this fix: RST_STREAM(PROTOCOL_ERROR)
// on literally the first call, on a connection that had just finished a
// clean handshake. "localhost" is the same placeholder used elsewhere for
// dialers where the transport, not DNS, decides where a call actually goes.
func dialSidecar(addr string) (*grpc.ClientConn, error) {
	dialer := func(ctx context.Context, _ string) (net.Conn, error) {
		return winio.DialPipeContext(ctx, addr)
	}
	return grpc.NewClient("passthrough:///"+addr,
		grpc.WithContextDialer(dialer),
		grpc.WithAuthority("localhost"),
		grpc.WithTransportCredentials(insecure.NewCredentials()))
}
