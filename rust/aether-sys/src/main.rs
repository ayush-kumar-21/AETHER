use std::path::PathBuf;
use std::process::ExitCode;

use aether_sys::runtime;

/// Parse `--socket <path>`. Deliberately hand-rolled: one flag does not earn a
/// dependency, and the error message is the contract Go's tests assert on.
fn socket_arg() -> Result<PathBuf, String> {
    let mut args = std::env::args_os().skip(1);
    while let Some(arg) = args.next() {
        if arg == "--socket" {
            return args
                .next()
                .map(PathBuf::from)
                .ok_or_else(|| "--socket needs a path".to_string());
        }
    }
    Err("--socket <path> is required".to_string())
}

#[tokio::main]
async fn main() -> ExitCode {
    let socket = match socket_arg() {
        Ok(path) => path,
        Err(message) => {
            eprintln!("aether-sys: {message}");
            return ExitCode::from(2);
        }
    };

    // Registered here, before `serve` is called, so a failure to install the
    // handler is reported before `ready` is printed rather than panicking
    // from inside the shutdown future the first time it's polled — the exact
    // "died on launch" state the ready handshake exists to let Go detect.
    #[cfg(unix)]
    let mut term = match tokio::signal::unix::signal(tokio::signal::unix::SignalKind::terminate()) {
        Ok(term) => term,
        Err(err) => {
            eprintln!("aether-sys: install SIGTERM handler: {err}");
            return ExitCode::FAILURE;
        }
    };

    // SIGTERM is the orchestrator asking politely; Ctrl-C is a developer.
    let shutdown = async move {
        #[cfg(unix)]
        {
            tokio::select! {
                _ = term.recv() => {}
                _ = tokio::signal::ctrl_c() => {}
            }
        }
        #[cfg(not(unix))]
        {
            let _ = tokio::signal::ctrl_c().await;
        }
    };

    if let Err(err) = runtime::serve(&socket, shutdown).await {
        eprintln!("aether-sys: {err}");
        return ExitCode::FAILURE;
    }
    ExitCode::SUCCESS
}
