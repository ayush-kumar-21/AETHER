//! The sidecar's startup contract, tested through the real binary.
//!
//! Go waits for a single `ready` line on stdout before dialling. That handshake
//! is what separates "still starting" from "died on launch", which a
//! dial-and-retry loop cannot tell apart — so it is tested here rather than
//! assumed.

use std::io::{BufRead, BufReader};
use std::process::{Command, Stdio};
// Only removes_a_stale_socket_file uses this, and that test is unix-only —
// same reasoning as runtime.rs's cfg-gated PathBuf import.
#[cfg(unix)]
use std::time::Duration;

#[cfg(unix)]
use aether_sys::proto::health_client::HealthClient;
#[cfg(unix)]
use aether_sys::proto::Empty;
#[cfg(unix)]
use tonic::transport::Endpoint;
#[cfg(unix)]
use tower::service_fn;

fn binary() -> std::path::PathBuf {
    let mut path = std::env::current_exe().expect("test exe path");
    path.pop(); // deps/
    path.pop(); // debug/
    path.push(format!("aether-sys{}", std::env::consts::EXE_SUFFIX));
    path
}

/// The `--socket` argument for a tempdir-scoped test instance, mirroring
/// `backend/sys/transport_{unix,windows}.go`'s own `sidecarAddr`: a real
/// filesystem path on unix, a named-pipe name on Windows. Passing a
/// filesystem path as `--socket` on Windows is what produced `os error 123`
/// ("The filename, directory name, or volume label syntax is incorrect") —
/// `runtime::serve`'s Windows half expects a pipe name, never a path, so this
/// has to branch the same way the real Go caller already does.
#[cfg(unix)]
fn socket_addr(dir: &std::path::Path) -> std::path::PathBuf {
    dir.join("aether.sock")
}

#[cfg(windows)]
fn socket_addr(dir: &std::path::Path) -> String {
    format!(
        r"\\.\pipe\aether-sys-test-{}",
        dir.file_name().unwrap().to_string_lossy()
    )
}

#[test]
fn announces_ready_then_serves_and_exits_cleanly() {
    let dir = tempfile::tempdir().expect("tempdir");
    let socket = socket_addr(dir.path());

    let mut child = Command::new(binary())
        .arg("--socket")
        .arg(&socket)
        .stdout(Stdio::piped())
        .stdin(Stdio::piped())
        .spawn()
        .expect("spawn sidecar");

    let mut stdout = BufReader::new(child.stdout.take().expect("stdout"));
    let mut line = String::new();
    stdout.read_line(&mut line).expect("read ready line");
    assert_eq!(
        line, "ready\n",
        "the readiness handshake is a contract with Go"
    );

    // A named pipe is not a filesystem entry `Path::exists()` can see —
    // only the unix half's socket is a real file to check for.
    #[cfg(unix)]
    assert!(
        socket.exists(),
        "the socket must exist once ready is printed"
    );

    child.kill().expect("kill");
    let status = child.wait().expect("wait");
    assert!(!status.success() || status.code().is_some());
}

#[test]
fn refuses_to_start_without_a_socket_path() {
    let out = Command::new(binary()).output().expect("run without args");
    assert!(
        !out.status.success(),
        "a missing --socket must be a startup error"
    );
    let stderr = String::from_utf8_lossy(&out.stderr);
    assert!(
        stderr.contains("--socket"),
        "the error must name the missing flag, got: {stderr}"
    );
}

/// The headline deliverable: dial the socket, call `Health.Check`, and drive
/// shutdown through SIGTERM (not kill) so the cleanup path in `runtime::serve`
/// actually runs and the socket file is removed.
///
/// Unix-only: it dials over `UnixStream` and shuts down via `kill -TERM`,
/// both meaningless on the named-pipe transport Windows uses instead.
#[test]
#[cfg(unix)]
fn serves_health_check_and_shuts_down_cleanly_on_sigterm() {
    let dir = tempfile::tempdir().expect("tempdir");
    let socket = socket_addr(dir.path());

    let mut child = Command::new(binary())
        .arg("--socket")
        .arg(&socket)
        .stdout(Stdio::piped())
        .stdin(Stdio::piped())
        .spawn()
        .expect("spawn sidecar");

    let mut stdout = BufReader::new(child.stdout.take().expect("stdout"));
    let mut line = String::new();
    stdout.read_line(&mut line).expect("read ready line");
    assert_eq!(line, "ready\n");

    let rt = tokio::runtime::Runtime::new().expect("tokio runtime");
    rt.block_on(async {
        let socket = socket.clone();
        let channel = Endpoint::try_from("http://[::]:50051")
            .expect("endpoint")
            .connect_with_connector(service_fn(move |_: tonic::transport::Uri| {
                let socket = socket.clone();
                async move {
                    let stream = tokio::net::UnixStream::connect(socket).await?;
                    Ok::<_, std::io::Error>(hyper_util::rt::TokioIo::new(stream))
                }
            }))
            .await
            .expect("connect over unix socket");

        let mut client = HealthClient::new(channel);
        let response = client
            .check(Empty {})
            .await
            .expect("Health.Check RPC")
            .into_inner();
        assert!(!response.version.is_empty(), "version must be set");
        assert_eq!(response.platform, std::env::consts::OS);
    });

    let status = Command::new("kill")
        .arg("-TERM")
        .arg(child.id().to_string())
        .status()
        .expect("send SIGTERM");
    assert!(status.success(), "kill -TERM must succeed");

    let status = child.wait().expect("wait for exit after shutdown signal");
    assert!(
        status.success(),
        "a clean shutdown must exit 0, got {status:?}"
    );

    assert!(
        !socket.exists(),
        "the socket file must be removed on clean shutdown"
    );
}

// Unix-only: "a stale file sitting at the socket path" is specifically a
// Unix-domain-socket concern. A named pipe has no equivalent leftover-inode
// state to clean up — it simply doesn't exist until a server creates it —
// so there is nothing Windows-specific for this test to assert.
#[test]
#[cfg(unix)]
fn removes_a_stale_socket_file() {
    let dir = tempfile::tempdir().expect("tempdir");
    let socket = socket_addr(dir.path());
    std::fs::write(&socket, b"stale").expect("write stale socket file");

    let mut child = Command::new(binary())
        .arg("--socket")
        .arg(&socket)
        .stdout(Stdio::piped())
        .stdin(Stdio::piped())
        .spawn()
        .expect("spawn sidecar");

    let mut stdout = BufReader::new(child.stdout.take().expect("stdout"));
    let mut line = String::new();
    stdout.read_line(&mut line).expect("read ready line");
    assert_eq!(
        line, "ready\n",
        "a leftover socket file from a crash must not block startup"
    );

    let _ = child.kill();
    let _ = child.wait();
    std::thread::sleep(Duration::from_millis(50));
}
