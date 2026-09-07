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

    // SIGTERM is the orchestrator asking politely; Ctrl-C is a developer.
    let shutdown = async {
        #[cfg(unix)]
        {
            use tokio::signal::unix::{signal, SignalKind};
            let mut term = signal(SignalKind::terminate()).expect("install SIGTERM handler");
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
