//! Talks to the Go backend over stdio.
//!
//! The counterpart of `backend/cmd/aether`. Aether's engine is Go — the
//! planner, the vision loop, the accessibility dispatcher, the memory store —
//! and this app is its face. They exchange one JSON object per line: commands
//! down the child's stdin, events up its stdout.
//!
//! stdio rather than a socket because there is exactly one backend, on this
//! machine, whose lifetime is this app's lifetime. Killing us closes the pipe,
//! which ends it: no port to pick, no handshake to prove the peer is ours, no
//! orphaned process. The child's stderr is its log and is forwarded to ours.
//!
//! This layer only moves bytes. It does not know what a `submit` is or what a
//! `response` means — the vocabulary lives in `backend/protocol/protocol.go`
//! and is read on the other side, in `src/backend.ts`. Adding a command to the
//! protocol needs no change here.

use std::io::{BufRead, BufReader, Write};
use std::path::{Path, PathBuf};
use std::process::{Child, ChildStdin, Command, Stdio};
use std::sync::Mutex;

use tauri::{AppHandle, Emitter, State};
use tokio::sync::broadcast;

/// The Tauri event every backend line is re-emitted as. `src/backend.ts`
/// listens on exactly this name.
pub const EVENT: &str = "aether://event";

/// The spawned engine, or nothing yet.
///
/// `stdin` is held apart from `child` because the two are used from different
/// places: every command writes to the pipe, and only shutdown touches the
/// process. One mutex over both would make a slow write block a kill.
pub struct Backend {
    stdin: Mutex<Option<ChildStdin>>,
    child: Mutex<Option<Child>>,
    /// Fan-out of every protocol line the engine emits.
    ///
    /// The web view gets its copy through `AppHandle::emit`; this is the second
    /// audience — a paired phone on the other end of `remote.rs`. A broadcast
    /// rather than a list of sinks because subscribers come and go with the
    /// network and none of them may block the others.
    events: broadcast::Sender<String>,
}

impl Default for Backend {
    fn default() -> Self {
        // 256 lines of slack. A vision loop narrates steadily and a phone on a
        // train reconnects; a subscriber that falls this far behind is dropped
        // rather than allowed to stall the channel for the local UI.
        let (events, _) = broadcast::channel(256);
        Self {
            stdin: Mutex::default(),
            child: Mutex::default(),
            events,
        }
    }
}

impl Backend {
    /// The event fan-out, for handing to a long-lived accept loop that has to
    /// subscribe once per connection.
    pub fn events(&self) -> broadcast::Sender<String> {
        self.events.clone()
    }
}

/// Report a failure to the UI as an `error` event rather than as a rejected
/// command.
///
/// The window is already on screen by the time any of this runs, and the bar
/// already knows how to latch and display an `error` — a message in it beats a
/// promise rejection nobody is looking at.
fn emit_error(app: &AppHandle, text: String) {
    let _ = app.emit(EVENT, serde_json::json!({ "event": "error", "text": text }));
}

/// Report a failure to everyone watching — this window *and* any paired device.
///
/// A phone whose command the engine could not take has to hear about it;
/// silence there looks like an agent thinking, forever.
pub fn report_error(app: &AppHandle, state: &Backend, text: String) {
    let line = serde_json::json!({ "event": "error", "text": text }).to_string();
    emit_error(app, text);
    let _ = state.events.send(line);
}

/// What happened when the UI asked for an engine.
///
/// Reported rather than thrown. "There is no local engine" is a failure on a
/// desktop and the ordinary state of affairs on a phone, and the difference is
/// something the interface can explain far better than an error banner can.
#[derive(serde::Serialize)]
pub struct Started {
    /// Whether an engine is now running as a child of this process.
    pub local: bool,
    /// Why not, when it is not.
    pub detail: Option<String>,
    /// Whether having no local engine is the ordinary state here.
    ///
    /// True on mobile, where the platform forbids or restricts spawning and the
    /// answer is to pair with a desktop. False on a desktop, where it means
    /// something is wrong. The interface needs the difference: one is a note,
    /// the other is a red orb.
    pub expected: bool,
}

/// Locate and launch the backend.
///
/// Resolution order, first hit wins — see [`resolve`].
#[tauri::command]
pub fn start(app: AppHandle, state: State<'_, Backend>) -> Started {
    if state.stdin.lock().unwrap().is_some() {
        // Already running. A remount must not spawn a second engine.
        return Started {
            local: true,
            detail: None,
            expected: false,
        };
    }

    let (program, args, cwd) = match resolve() {
        Ok(cmd) => cmd,
        Err(why) => {
            return Started {
                local: false,
                detail: Some(why),
                expected: cfg!(mobile),
            }
        }
    };

    let mut command = Command::new(&program);
    command
        .args(&args)
        .stdin(Stdio::piped())
        .stdout(Stdio::piped())
        .stderr(Stdio::piped());
    if let Some(dir) = cwd {
        command.current_dir(dir);
    }
    // The backend inherits our environment, which is how AETHER_OLLAMA_HOST and
    // the AETHER_*_MODEL slots reach it when they are set in the shell rather
    // than in .env. Go writes its protocol lines unbuffered, so nothing else
    // needs setting here.

    let mut child = match command.spawn() {
        Ok(child) => child,
        Err(e) => {
            return Started {
                local: false,
                detail: Some(format!(
                    "Could not start the Aether engine ({program}): {e}"
                )),
                expected: cfg!(mobile),
            }
        }
    };

    let stdout = child.stdout.take().expect("stdout was piped");
    let stderr = child.stderr.take().expect("stderr was piped");
    *state.stdin.lock().unwrap() = Some(child.stdin.take().expect("stdin was piped"));
    *state.child.lock().unwrap() = Some(child);

    // One reader thread per pipe rather than async: these are two blocking line
    // loops that live as long as the process does, which is what a thread is.
    let out_app = app.clone();
    let out_events = state.events();
    std::thread::spawn(move || {
        for line in BufReader::new(stdout).lines() {
            let Ok(line) = line else { break };
            if line.trim().is_empty() {
                continue;
            }
            match serde_json::from_str::<serde_json::Value>(&line) {
                Ok(value) if value.is_object() => {
                    let _ = out_app.emit(EVENT, value);
                    // Ignored when nobody is listening remotely, which is the
                    // normal case — `send` errors only on zero subscribers.
                    let _ = out_events.send(line);
                }
                // A non-JSON line on stdout means something in the backend
                // printed where it should not have. Surface it rather than
                // silently dropping it.
                _ => eprintln!("[aether] unparseable stdout line: {line}"),
            }
        }
        // stdout closing *is* the death notice — the pipe only reaches EOF when
        // the far end is gone. Detected here rather than by a third thread
        // blocked in `wait()`, because that thread would have to own the child
        // and then shutdown would have nothing left to kill.
        emit_error(
            &out_app,
            "The Aether backend stopped unexpectedly.".to_string(),
        );
    });

    // The backend logs to stderr by design — stdout is the protocol — so this
    // is Aether's log, not an error channel. Forwarded so `tauri dev` shows the
    // planner and vision traces alongside the UI's own output.
    std::thread::spawn(move || {
        for line in BufReader::new(stderr).lines() {
            let Ok(line) = line else { break };
            eprintln!("[aether] {line}");
        }
    });

    Started {
        local: true,
        detail: None,
        expected: false,
    }
}

/// Write one already-encoded protocol line to the engine's stdin.
///
/// The remote link's path in, and the local command's path in once it has
/// encoded its JSON. Takes a `&str` rather than a `Value` because a line
/// arriving from a paired phone is already text and re-parsing it here would
/// only be an opportunity to change it.
pub fn submit_line(state: &Backend, line: &str) -> Result<(), String> {
    let mut guard = state.stdin.lock().unwrap();
    let Some(stdin) = guard.as_mut() else {
        return Err("the backend is not running".into());
    };
    stdin
        .write_all(line.as_bytes())
        .map_err(|e| e.to_string())?;
    stdin.write_all(b"\n").map_err(|e| e.to_string())?;
    stdin.flush().map_err(|e| e.to_string())
}

/// Close stdin, which is the backend's shutdown signal.
///
/// Its reader loop sees EOF, cancels any running task and exits. Killing it
/// outright would skip that, so the kill is only the fallback for a wedged
/// automation loop that does not answer the EOF within a moment.
pub fn shutdown(state: &Backend) {
    drop(state.stdin.lock().unwrap().take());
    let Some(mut child) = state.child.lock().unwrap().take() else {
        return;
    };
    // Give the EOF a moment to be acted on, then stop being polite. A vision
    // loop mid-screenshot can take a beat to notice; one that has wedged never
    // will, and leaving it running is an orphan holding the Accessibility
    // permission open.
    for _ in 0..30 {
        match child.try_wait() {
            Ok(Some(_)) => return,
            Ok(None) => std::thread::sleep(std::time::Duration::from_millis(100)),
            Err(_) => break,
        }
    }
    let _ = child.kill();
    let _ = child.wait();
}

/// Where to find the engine, first hit wins.
///
/// 1. `AETHER_BACKEND_CMD` — a full command line, for pointing a build at a
///    binary of your choosing without rebuilding.
/// 2. A compiled `aether` sitting beside this executable, which is what a
///    packaged bundle carries.
/// 3. On Android, `libaether.so` in the APK's native library directory. That
///    directory is the one place an Android app may execute a file from, so a
///    Go binary shipped under `jniLibs/` and named like a library is how the
///    engine reaches the device at all.
/// 4. The `backend/` directory of the repo checkout this app was built inside,
///    found by walking up from the working directory. This is the `tauri dev`
///    case, and it uses `go run` so a backend edit takes effect without a
///    separate build step.
/// 5. Whatever `aether` is on PATH.
fn resolve() -> Result<(String, Vec<String>, Option<PathBuf>), String> {
    if let Ok(override_cmd) = std::env::var("AETHER_BACKEND_CMD") {
        let parts: Vec<String> = override_cmd.split_whitespace().map(String::from).collect();
        if let Some((program, args)) = parts.split_first() {
            return Ok((program.clone(), args.to_vec(), None));
        }
    }

    if let Some(bundled) = bundled_binary() {
        return Ok((bundled.to_string_lossy().into_owned(), Vec::new(), None));
    }

    // iOS forbids a process from spawning another one at all — there is no
    // fork, no exec, and no way to grant one. Said plainly here rather than
    // left to a confusing "No such file or directory" from posix_spawn.
    #[cfg(target_os = "ios")]
    return Err("iOS does not let an app start another process, so the Go \
                engine cannot run on this device. The iOS build is the \
                interface only — see frontend/README.md."
        .into());

    #[cfg(not(target_os = "ios"))]
    {
        if let Some(dir) = repo_backend_dir() {
            return Ok((
                "go".into(),
                vec!["run".into(), "./cmd/aether".into()],
                Some(dir),
            ));
        }
        // Last resort: hope an `aether` is on PATH. This fails loudly through
        // the spawn error above, which is the point.
        Ok(("aether".into(), Vec::new(), None))
    }
}

/// A compiled backend shipped alongside this executable.
///
/// The bundle layout differs per platform — a macOS `.app` splits
/// `Contents/MacOS/` from `Contents/Resources/`, and on Android the executable
/// bit only survives under the native library directory — so every candidate is
/// checked rather than one layout assumed.
fn bundled_binary() -> Option<PathBuf> {
    let exe = std::env::current_exe().ok()?;
    let dir = exe.parent()?;
    let name = if cfg!(windows) {
        "aether.exe"
    } else {
        "aether"
    };

    let mut candidates = vec![dir.join(name), dir.join("../Resources").join(name)];
    if cfg!(target_os = "android") {
        // Named like a library because Android only extracts and marks
        // executable the files under `jniLibs/` that match `lib*.so`.
        candidates.push(dir.join("libaether.so"));
    }
    candidates
        .into_iter()
        .find(|p| p.is_file() && !is_self(p, &exe))
}

/// Is this candidate the running executable?
///
/// It can be. This binary is called `aether` too — and in a `cargo` target
/// directory it sits at exactly the path a bundled engine would. Worse, macOS
/// filesystems are case-insensitive by default, so `Aether.app/Contents/MacOS/
/// aether` resolves to the app binary itself. Spawning that is not a failure
/// that reports itself: a second copy of the whole UI starts, says nothing on
/// the protocol channel, and the first copy reports the engine as dead.
///
/// Compared after canonicalising so a symlink or a `..` cannot smuggle the same
/// file past a string comparison.
fn is_self(candidate: &Path, exe: &Path) -> bool {
    match (candidate.canonicalize(), exe.canonicalize()) {
        (Ok(a), Ok(b)) => a == b,
        // Unreadable either way: treat it as self and skip it. A missed engine
        // falls through to the next resolution step; a spawned copy of the UI
        // does not fall through to anything.
        _ => true,
    }
}

/// Walk up from the working directory looking for the repo's `backend/`.
///
/// Absent on iOS, where [`resolve`] has already given up before reaching it.
///
/// Under `tauri dev` the working directory is `frontend/src-tauri/`, so this
/// climbs two levels and finds its sibling. The cap is the same six levels the
/// Flutter build used, which is enough for any checkout and short enough that a
/// binary run from `/` does not stat its way up the whole filesystem.
#[cfg(not(target_os = "ios"))]
fn repo_backend_dir() -> Option<PathBuf> {
    let mut dir = std::env::current_dir().ok()?;
    for _ in 0..6 {
        for candidate in [dir.join("backend"), dir.clone()] {
            if is_backend_dir(&candidate) {
                return Some(candidate);
            }
        }
        if !dir.pop() {
            break;
        }
    }
    None
}

#[cfg(not(target_os = "ios"))]
fn is_backend_dir(dir: &Path) -> bool {
    dir.join("go.mod").is_file() && dir.join("cmd/aether").is_dir()
}

#[cfg(test)]
mod tests {
    use super::*;

    /// The repo walk is the resolution step with a real chance of being wrong:
    /// the other four are a env var, a file test and a constant. This is the
    /// check that `backend/` is recognised by what is in it rather than by its
    /// name, so a stray directory called `backend` is not mistaken for it.
    #[cfg(not(target_os = "ios"))]
    #[test]
    fn a_backend_dir_is_recognised_by_its_contents() {
        let tmp = std::env::temp_dir().join(format!("aether-resolve-{}", std::process::id()));
        let backend = tmp.join("backend");
        std::fs::create_dir_all(backend.join("cmd/aether")).unwrap();

        assert!(!is_backend_dir(&backend), "no go.mod yet");
        std::fs::write(backend.join("go.mod"), "module aether\n").unwrap();
        assert!(is_backend_dir(&backend));

        // A directory that merely has the name is not the engine.
        let decoy = tmp.join("decoy/backend");
        std::fs::create_dir_all(&decoy).unwrap();
        assert!(!is_backend_dir(&decoy));

        std::fs::remove_dir_all(&tmp).ok();
    }

    /// The other resolution step that has been wrong: this binary is called
    /// `aether`, and so is the engine. Left unguarded it spawns a second copy
    /// of the whole UI, which reports nothing on the protocol channel and looks
    /// exactly like an engine that died on startup.
    #[test]
    fn the_running_executable_is_never_mistaken_for_the_engine() {
        let exe = std::env::current_exe().unwrap();
        assert!(is_self(&exe, &exe));

        // The same file reached by a different path is still the same file.
        let roundabout = exe.parent().unwrap().join("..").join(
            exe.parent()
                .unwrap()
                .file_name()
                .unwrap_or(std::ffi::OsStr::new(".")),
        );
        assert!(is_self(&roundabout.join(exe.file_name().unwrap()), &exe));

        // A real, different file is not.
        let other = std::env::temp_dir().join(format!("aether-notself-{}", std::process::id()));
        std::fs::write(&other, b"#!/bin/sh\n").unwrap();
        assert!(!is_self(&other, &exe));
        std::fs::remove_file(&other).ok();
    }
}
