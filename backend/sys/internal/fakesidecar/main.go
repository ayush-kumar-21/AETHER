// Command fakesidecar speaks the real gRPC contract so Go's supervision can be
// tested without a Rust build, a real desktop, or killing real processes.
//
// Crash-and-restart is the behaviour most likely to go untested if testing it
// needs a live automation environment — which is exactly why this exists. Its
// modes are the failures the supervisor has to survive.
package main

import (
	"context"
	"fmt"
	"os"
	"time"

	"google.golang.org/grpc"
	"google.golang.org/grpc/codes"
	"google.golang.org/grpc/status"

	"github.com/azuredrive/aether/backend/sys/pb"
)

type server struct {
	pb.UnimplementedAppsServer
	pb.UnimplementedHealthServer
}

func (s *server) Check(context.Context, *pb.Empty) (*pb.HealthStatus, error) {
	return &pb.HealthStatus{Version: "fake", Platform: "fake"}, nil
}

func (s *server) ListInstalled(context.Context, *pb.Empty) (*pb.InstalledApps, error) {
	return &pb.InstalledApps{Apps: []*pb.InstalledApp{
		{DisplayName: "Safari", LaunchPath: "/Applications/Safari.app"},
		{DisplayName: "Google Chrome", LaunchPath: "/Applications/Google Chrome.app"},
	}}, nil
}

func (s *server) Launch(_ context.Context, req *pb.LaunchRequest) (*pb.LaunchResult, error) {
	switch req.GetDisplayName() {
	case "Denied":
		return nil, status.Error(codes.PermissionDenied, "Accessibility permission is required")
	case "Missing":
		return nil, status.Error(codes.NotFound, "no application by that name")
	}
	return &pb.LaunchResult{Ok: true, Detail: req.GetDisplayName() + " is now in front"}, nil
}

func (s *server) Frontmost(context.Context, *pb.Empty) (*pb.FrontmostApp, error) {
	return &pb.FrontmostApp{DisplayName: "Safari", FoldedName: "safari"}, nil
}

func main() {
	mode := os.Getenv("FAKE_MODE")
	socket := ""
	for i, arg := range os.Args {
		if arg == "--socket" && i+1 < len(os.Args) {
			socket = os.Args[i+1]
		}
	}
	if socket == "" {
		fmt.Fprintln(os.Stderr, "fakesidecar: --socket <path> is required")
		os.Exit(2)
	}

	switch mode {
	case "exit-before-ready":
		// Died during launch: the supervisor must not wait out its full timeout.
		os.Exit(1)
	case "hang-before-ready":
		// Started but never became usable: the timeout is the only escape.
		select {}
	}

	// listen is platform-split (listen_unix.go / listen_windows.go): the real
	// sidecar serves a Unix domain socket on unix and a named pipe on Windows,
	// so the fake has to match whichever transport the Go client on this
	// platform actually dials.
	listener, err := listen(socket)
	if err != nil {
		fmt.Fprintf(os.Stderr, "fakesidecar: %v\n", err)
		os.Exit(1)
	}

	srv := grpc.NewServer()
	pb.RegisterAppsServer(srv, &server{})
	pb.RegisterHealthServer(srv, &server{})

	fmt.Println("ready")

	if mode == "crash-after-ready" {
		go func() {
			time.Sleep(100 * time.Millisecond)
			os.Exit(1)
		}()
	}
	// crash-once-after-ready needs state across a restart, which a fresh
	// process cannot keep in memory — the marker file left behind by the
	// first run is what tells the second one it has already crashed, so it
	// can stay up instead and let a "healthy again" test observe that.
	if mode == "crash-once-after-ready" {
		marker := os.Getenv("FAKE_CRASH_MARKER")
		if _, err := os.Stat(marker); os.IsNotExist(err) {
			_ = os.WriteFile(marker, []byte("crashed"), 0o600)
			go func() {
				time.Sleep(100 * time.Millisecond)
				os.Exit(1)
			}()
		}
	}

	_ = srv.Serve(listener)
}
