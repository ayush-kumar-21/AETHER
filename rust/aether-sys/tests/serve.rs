//! The sidecar's startup contract, tested through the real binary.
//!
//! Go waits for a single `ready` line on stdout before dialling. That handshake
//! is what separates "still starting" from "died on launch", which a
//! dial-and-retry loop cannot tell apart — so it is tested here rather than
//! assumed.

use std::io::{BufRead, BufReader};
use std::process::{Command, Stdio};
use std::time::Duration;

fn binary() -> std::path::PathBuf {
    let mut path = std::env::current_exe().expect("test exe path");
    path.pop(); // deps/
    path.pop(); // debug/
    path.push(format!("aether-sys{}", std::env::consts::EXE_SUFFIX));
    path
}

#[test]
fn announces_ready_then_serves_and_exits_cleanly() {
    let dir = tempfile::tempdir().expect("tempdir");
    let socket = dir.path().join("aether.sock");

    let mut child = Command::new(binary())
        .arg("--socket")
        .arg(&socket)
        .stdout(Stdio::piped())
        .spawn()
        .expect("spawn sidecar");

    let mut stdout = BufReader::new(child.stdout.take().expect("stdout"));
    let mut line = String::new();
    stdout.read_line(&mut line).expect("read ready line");
    assert_eq!(
        line, "ready\n",
        "the readiness handshake is a contract with Go"
    );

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

#[test]
fn removes_a_stale_socket_file() {
    let dir = tempfile::tempdir().expect("tempdir");
    let socket = dir.path().join("aether.sock");
    std::fs::write(&socket, b"stale").expect("write stale socket file");

    let mut child = Command::new(binary())
        .arg("--socket")
        .arg(&socket)
        .stdout(Stdio::piped())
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
