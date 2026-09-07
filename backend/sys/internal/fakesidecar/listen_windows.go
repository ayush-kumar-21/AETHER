//go:build windows

package main

import (
	"net"

	"github.com/Microsoft/go-winio"
)

// listen serves the named pipe at name, matching the real sidecar's Windows
// transport — tokio::net::UnixListener is unix-only, so the sidecar falls
// back to a named pipe there, and the fake has to speak the same thing.
func listen(name string) (net.Listener, error) {
	return winio.ListenPipe(name, nil)
}
