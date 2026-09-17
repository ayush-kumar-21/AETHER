//! Socket binding, the readiness handshake, and graceful shutdown.
//!
//! Unix: a Unix domain socket file, restricted to the owner. Windows: a named
//! pipe (`--socket` is then a pipe name, e.g. `\\.\pipe\aether-sys`) — tokio
//! does not expose `AF_UNIX` on Windows even though the OS has supported it
//! since build 17063, so `tokio::net::UnixListener` is unix-only. A named
//! pipe gives the same "unreachable off the machine, ACL'd to the user"
//! property a Unix socket does, which a loopback TCP port would not.

use std::future::Future;
use std::path::Path;
// Only the Unix serve() resolves a models directory this way; on Windows the
// import would be unused and clippy's -D warnings turns that into a build
// failure, so it travels with the code that actually needs it.
#[cfg(unix)]
use std::path::PathBuf;

#[cfg(unix)]
pub async fn serve(
    socket: &Path,
    shutdown: impl Future<Output = ()> + Send + 'static,
) -> Result<(), Box<dyn std::error::Error>> {
    use tokio::net::UnixListener;
    use tokio_stream::wrappers::UnixListenerStream;
    use tonic::transport::Server;

    use crate::apps_service::AppsService;
    use crate::health::HealthService;
    use crate::input_service::InputService;
    use crate::proto::apps_server::AppsServer;
    use crate::proto::health_server::HealthServer;
    use crate::proto::input_server::InputServer;
    use crate::proto::voice_server::VoiceServer;
    use crate::voice_service::VoiceService;

    // A crash leaves the socket file behind and bind() would then fail with
    // "address already in use" on a socket nothing is listening to. Removing it
    // is what makes a restart after a crash work.
    if socket.exists() {
        std::fs::remove_file(socket)?;
    }
    // Only restrict a directory this process created. `--socket`'s parent may
    // already exist and belong to the caller (`$HOME`, `/tmp`, a shared
    // runtime dir) — chmod'ing it to 0700 would either mutate a path we don't
    // own or fail outright (EPERM on `/tmp`).
    if let Some(parent) = socket.parent() {
        if !parent.exists() {
            std::fs::create_dir_all(parent)?;
            restrict(parent)?;
        }
    }

    let listener = UnixListener::bind(socket)?;
    restrict(socket)?;

    // Printed only after the socket is bound and accepting. Go treats this line
    // as "dial now"; printing it earlier would race.
    println!("ready");
    use std::io::Write;
    std::io::stdout().flush()?;

    // Models live next to the socket, in the same per-user runtime directory
    // — already created and ACL'd above, so voice needs no directory of its
    // own to set up.
    let models_dir = socket
        .parent()
        .map(|p| p.join("models"))
        .unwrap_or_else(|| PathBuf::from("models"));

    Server::builder()
        .add_service(HealthServer::new(HealthService))
        .add_service(AppsServer::new(AppsService::new()))
        .add_service(InputServer::new(InputService))
        .add_service(VoiceServer::new(VoiceService::new(models_dir)))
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

#[cfg(windows)]
pub async fn serve(
    pipe_name: &Path,
    shutdown: impl Future<Output = ()> + Send + 'static,
) -> Result<(), Box<dyn std::error::Error>> {
    use tokio::net::windows::named_pipe::ServerOptions;
    use tokio::sync::mpsc;
    use tokio_stream::wrappers::ReceiverStream;
    use tonic::transport::Server;

    use crate::apps_service::AppsService;
    use crate::health::HealthService;
    use crate::input_service::InputService;
    use crate::proto::apps_server::AppsServer;
    use crate::proto::health_server::HealthServer;
    use crate::proto::input_server::InputServer;
    use crate::proto::voice_server::VoiceServer;
    use crate::voice_service::VoiceService;

    // A named pipe is not a filesystem path: there is no stale file to remove
    // and no mode bits to restrict. The per-user runtime directory a real
    // pipe name lives under is already ACL'd to the user.
    let name = pipe_name.to_string_lossy().into_owned();
    let mut listener = ServerOptions::new()
        .first_pipe_instance(true)
        .create(&name)?;

    println!("ready");
    use std::io::Write;
    std::io::stdout().flush()?;

    // Windows requires a fresh pipe instance to be created before each
    // `connect()`, unlike a socket listener that keeps accepting on the same
    // handle — so the accept loop runs on its own task and hands connections
    // off through a channel tonic can treat as an ordinary incoming stream.
    let (tx, rx) = mpsc::channel(4);
    tokio::spawn(async move {
        loop {
            if listener.connect().await.is_err() {
                break;
            }
            let next = match ServerOptions::new().create(&name) {
                Ok(next) => next,
                Err(_) => break,
            };
            let connected = std::mem::replace(&mut listener, next);
            if tx
                .send(Ok::<_, std::io::Error>(PipeConn(connected)))
                .await
                .is_err()
            {
                break;
            }
        }
    });

    // A pipe name has no filesystem parent to put a models directory next to,
    // so it goes under the OS temp dir instead — still per-user on Windows.
    let models_dir = std::env::temp_dir().join("aether-sys").join("models");

    Server::builder()
        .add_service(HealthServer::new(HealthService))
        .add_service(AppsServer::new(AppsService::new()))
        .add_service(InputServer::new(InputService))
        .add_service(VoiceServer::new(VoiceService::new(models_dir)))
        .serve_with_incoming_shutdown(ReceiverStream::new(rx), shutdown)
        .await?;

    Ok(())
}

/// Wraps `NamedPipeServer` so it can implement tonic's `Connected` trait,
/// which the orphan rules block implementing directly on a foreign type.
#[cfg(windows)]
struct PipeConn(tokio::net::windows::named_pipe::NamedPipeServer);

#[cfg(windows)]
impl tokio::io::AsyncRead for PipeConn {
    fn poll_read(
        self: std::pin::Pin<&mut Self>,
        cx: &mut std::task::Context<'_>,
        buf: &mut tokio::io::ReadBuf<'_>,
    ) -> std::task::Poll<std::io::Result<()>> {
        std::pin::Pin::new(&mut self.get_mut().0).poll_read(cx, buf)
    }
}

#[cfg(windows)]
impl tokio::io::AsyncWrite for PipeConn {
    fn poll_write(
        self: std::pin::Pin<&mut Self>,
        cx: &mut std::task::Context<'_>,
        buf: &[u8],
    ) -> std::task::Poll<std::io::Result<usize>> {
        std::pin::Pin::new(&mut self.get_mut().0).poll_write(cx, buf)
    }

    fn poll_flush(
        self: std::pin::Pin<&mut Self>,
        cx: &mut std::task::Context<'_>,
    ) -> std::task::Poll<std::io::Result<()>> {
        std::pin::Pin::new(&mut self.get_mut().0).poll_flush(cx)
    }

    fn poll_shutdown(
        self: std::pin::Pin<&mut Self>,
        cx: &mut std::task::Context<'_>,
    ) -> std::task::Poll<std::io::Result<()>> {
        std::pin::Pin::new(&mut self.get_mut().0).poll_shutdown(cx)
    }
}

#[cfg(windows)]
impl tonic::transport::server::Connected for PipeConn {
    type ConnectInfo = ();

    fn connect_info(&self) -> Self::ConnectInfo {}
}
