//go:build !windows

package main

import (
	"net"
	"os"
)

// listen serves the Unix domain socket at path, matching the real sidecar's
// unix transport.
func listen(path string) (net.Listener, error) {
	_ = os.Remove(path)
	return net.Listen("unix", path)
}
