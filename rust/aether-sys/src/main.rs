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
    // tonic and h2 already emit tracing events internally; this is what lets
    // RUST_LOG (e.g. `RUST_LOG=tonic=trace,h2=trace`) actually produce
    // output instead of being a silent no-op. stderr only — stdout carries
    // the `ready` handshake and nothing else may write to it, the same rule
    // Go's own side of this protocol holds itself to.
    tracing_subscriber::fmt()
        .with_writer(std::io::stderr)
        .with_env_filter(tracing_subscriber::EnvFilter::from_default_env())
        .init();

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

    // Go holds the write end of our stdin. SIGKILL cannot be caught, so it's
    // the one way the parent's death is ever observed: when the Go process
    // dies for any reason, its end of the pipe closes, and a read on this end
    // returns EOF. Go never has to write anything for this to work.
    let parent_gone = async {
        use tokio::io::AsyncReadExt;
        let mut stdin = tokio::io::stdin();
        let mut buf = [0u8; 1];
        // Ok(0) is EOF; an error also means this end can no longer be trusted
        // to tell us the parent is alive. Either way, stop.
        while let Ok(n) = stdin.read(&mut buf).await {
            if n == 0 {
                break;
            }
        }
    };

    // SIGTERM is the orchestrator asking politely; Ctrl-C is a developer;
    // stdin EOF is the orchestrator gone without a chance to ask at all.
    let shutdown = async move {
        #[cfg(unix)]
        {
            tokio::select! {
                _ = term.recv() => {}
                _ = tokio::signal::ctrl_c() => {}
                _ = parent_gone => {}
            }
        }
        #[cfg(not(unix))]
        {
            tokio::select! {
                _ = tokio::signal::ctrl_c() => {}
                _ = parent_gone => {}
            }
        }
    };

    if let Err(err) = runtime::serve(&socket, shutdown).await {
        eprintln!("aether-sys: {err}");
        return ExitCode::FAILURE;
    }
    ExitCode::SUCCESS
}
