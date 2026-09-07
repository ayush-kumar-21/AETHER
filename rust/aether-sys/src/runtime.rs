//! Socket binding, the readiness handshake, and graceful shutdown.

use std::future::Future;
use std::path::Path;

use tokio::net::UnixListener;
use tokio_stream::wrappers::UnixListenerStream;
use tonic::transport::Server;

use crate::health::HealthService;
use crate::proto::health_server::HealthServer;

/// Bind the socket, print `ready`, and serve until `shutdown` resolves.
///
/// A Unix domain socket on all three platforms — Windows has supported AF_UNIX
/// since build 17063. Unlike a loopback TCP port, nothing else on the machine
/// can connect to it.
pub async fn serve(
    socket: &Path,
    shutdown: impl Future<Output = ()> + Send + 'static,
) -> Result<(), Box<dyn std::error::Error>> {
    // A crash leaves the socket file behind and bind() would then fail with
    // "address already in use" on a socket nothing is listening to. Removing it
    // is what makes a restart after a crash work.
    if socket.exists() {
        std::fs::remove_file(socket)?;
    }
    if let Some(parent) = socket.parent() {
        std::fs::create_dir_all(parent)?;
        restrict(parent)?;
    }

    let listener = UnixListener::bind(socket)?;
    restrict(socket)?;

    // Printed only after the socket is bound and accepting. Go treats this line
    // as "dial now"; printing it earlier would race.
    println!("ready");
    use std::io::Write;
    std::io::stdout().flush()?;

    Server::builder()
        .add_service(HealthServer::new(HealthService))
        .serve_with_incoming_shutdown(UnixListenerStream::new(listener), shutdown)
        .await?;

    let _ = std::fs::remove_file(socket);
    Ok(())
}

#[cfg(unix)]
fn restrict(path: &Path) -> std::io::Result<()> {
    use std::os::unix::fs::PermissionsExt;
    let mode = if path.is_dir() { 0o700 } else { 0o600 };
    std::fs::set_permissions(path, std::fs::Permissions::from_mode(mode))
}

#[cfg(not(unix))]
fn restrict(_: &Path) -> std::io::Result<()> {
    // Windows has no mode bits. The socket sits under the per-user runtime
    // directory, whose ACL already excludes other users.
    Ok(())
}
