//! Aether — Allied Empathy & Transcendent Human Elevation Resource.
//!
//! The Tauri shell. It does three things and deliberately not a fourth:
//!
//! * spawns the Go engine and relays its stdio protocol to the web view
//!   (`backend.rs`),
//! * lends that same protocol to a paired phone over an encrypted P2P link
//!   (`remote.rs`), and
//! * hands the platform a window to draw in.
//!
//! What it does *not* own is the window's geometry. The command bar's height is
//! whatever the reply currently in it laid out to, and only the document knows
//! that — so the springs, the two shapes and the morph between them live in
//! `src/window.ts` and drive the window through `@tauri-apps/api`. The Flutter
//! build had to implement that three times over, once per platform, in Swift,
//! C++ and C; there is one copy of it now and it is the same copy on every
//! target, mobile included.

mod backend;
mod ios;
mod remote;

use std::sync::atomic::{AtomicBool, Ordering};
use std::sync::{Arc, Mutex};

use iroh::endpoint::presets;
use iroh::{Endpoint, EndpointId};
use tauri::{AppHandle, Manager};

/// Remote access, and whether it is switched on.
///
/// Off until the user turns it on, every time. An agent that can send messages
/// as you and run shell commands does not get to be reachable by default, and
/// "it was on from the factory" is not a sentence anyone should have to read
/// after the fact.
struct Remote {
    /// This desktop's durable identity. Loaded from disk, generated once on
    /// first use — a key regenerated per launch would change the `EndpointId`
    /// and silently unpair every device that had ever scanned a code.
    secret: iroh::SecretKey,
    auth: Arc<remote::Auth>,
    /// This device's single presence on the network, used for *both* roles.
    ///
    /// One endpoint rather than one per role, and that is a correctness matter
    /// rather than tidiness: an endpoint's identity is its key, and binding two
    /// with the same key publishes one `EndpointId` at two addresses. A phone
    /// dialling it could then land on the one with no accept loop behind it, so
    /// a desktop that both hosted for a phone and drove another desktop became
    /// unreachable to the phone.
    endpoint: Mutex<Option<Endpoint>>,
    /// Whether the accept loop is running. Distinct from `endpoint` being
    /// bound, which dialling out also does.
    serving: AtomicBool,
    /// Held while the endpoint is being bound, so two callers race to set it
    /// and only one binds.
    binding: AtomicBool,
    link: Mutex<Option<remote::Link>>,
}

impl Remote {
    fn new(store: remote::Store) -> Self {
        Self {
            secret: store.secret_key(),
            auth: Arc::new(remote::Auth::restored(store)),
            endpoint: Mutex::new(None),
            serving: AtomicBool::new(false),
            binding: AtomicBool::new(false),
            link: Mutex::new(None),
        }
    }
}

/// Hand one command to whichever engine is driving this window.
///
/// The routing lives here rather than in `backend.rs` because the shell is what
/// knows there are two possible answers: the child process it spawned, or the
/// desktop it is paired to. `backend.ts` asks the same question either way and
/// is never told which one answered — which is the property that makes a third
/// engine, linked in-process on mobile, a change to this function alone.
#[tauri::command]
fn send(app: AppHandle, command: serde_json::Value) -> Result<(), String> {
    let line = serde_json::to_string(&command).map_err(|e| e.to_string())?;
    {
        let remote = app.state::<Remote>();
        let mut guard = remote.link.lock().unwrap();
        if let Some(link) = guard.as_ref() {
            match link.send(&line) {
                Ok(()) => return Ok(()),
                Err(e) => {
                    // The desktop went away. Clear the link rather than
                    // failing every command from here on — a dead link that
                    // stays in place is a device that can never talk to
                    // anything again, including its own engine.
                    eprintln!("[aether] the remote link has closed ({e}); unlinking");
                    *guard = None;
                }
            }
        }
    }
    backend::submit_line(&app.state::<backend::Backend>(), &line)
}

/// What the settings UI needs to draw the remote-access panel.
#[derive(serde::Serialize)]
struct RemoteStatus {
    enabled: bool,
    /// This desktop's public key, as the phone must dial it. Not a secret —
    /// knowing it lets you *try*, not connect.
    endpoint_id: Option<String>,
    paired: Vec<String>,
    /// The desktop this device is currently driving, if it is driving one.
    linked_to: Option<String>,
}

#[tauri::command]
fn remote_status(app: AppHandle) -> RemoteStatus {
    let state = app.state::<Remote>();
    // Each lock read into a local before the struct is built: holding two guards
    // across a struct literal is how this borrowed the state for longer than the
    // command owned it.
    let endpoint_id = state
        .endpoint
        .lock()
        .unwrap()
        .as_ref()
        .map(|e| e.id().to_string());
    // Bound and accepting are different things: dialling out binds too.
    let enabled = state.serving.load(Ordering::SeqCst);
    let linked_to = state
        .link
        .lock()
        .unwrap()
        .as_ref()
        .map(|l| l.host().to_string());
    let paired = state.auth.paired().iter().map(|k| k.to_string()).collect();
    RemoteStatus {
        enabled,
        endpoint_id,
        paired,
        linked_to,
    }
}

/// Bind the endpoint and start accepting paired devices.
///
/// `presets::N0` is hole punching with n0's relays as the fallback for the
/// paths where it fails. The relay carries packets it cannot read — QUIC is
/// end-to-end encrypted between the two endpoint keys — so the fallback costs
/// latency, not confidentiality.
/// Bind this device's endpoint, or hand back the one already bound.
///
/// Both roles come through here — hosting and dialling out — because they are
/// the same device on the same network under the same key.
async fn endpoint_for(app: &AppHandle) -> Result<Endpoint, String> {
    if let Some(endpoint) = app.state::<Remote>().endpoint.lock().unwrap().clone() {
        return Ok(endpoint);
    }
    // Binding is async, so the check above cannot be held across it under a
    // plain lock. This flag is the guard instead: two callers race to set it
    // and only one binds.
    if app.state::<Remote>().binding.swap(true, Ordering::SeqCst) {
        return Err("remote access is already starting".into());
    }
    let bound = Endpoint::builder(presets::N0)
        .secret_key(app.state::<Remote>().secret.clone())
        // Configured even when only dialling: it costs nothing, and it means
        // turning hosting on later needs no rebind and no new identity.
        .alpns(vec![remote::ALPN.to_vec()])
        .bind()
        .await
        .map_err(|e| format!("could not start networking: {e}"));
    app.state::<Remote>().binding.store(false, Ordering::SeqCst);

    let endpoint = bound?;
    *app.state::<Remote>().endpoint.lock().unwrap() = Some(endpoint.clone());
    Ok(endpoint)
}

/// Start accepting paired devices.
///
/// `presets::N0` is hole punching with n0's relays as the fallback for the
/// paths where it fails. The relay carries packets it cannot read — QUIC is
/// end-to-end encrypted between the two endpoint keys — so the fallback costs
/// latency, not confidentiality.
#[tauri::command]
async fn remote_enable(app: AppHandle) -> Result<String, String> {
    let endpoint = endpoint_for(&app).await?;
    let id = endpoint.id().to_string();
    if app.state::<Remote>().serving.swap(true, Ordering::SeqCst) {
        return Ok(id); // Already accepting. Enabling twice is not two loops.
    }

    // The accept loop reaches the engine through the app handle rather than a
    // captured reference, because it outlives any borrow this command could
    // hand it.
    let handle = app.clone();
    let submit = move |line: &str| {
        let engine = handle.state::<backend::Backend>();
        if let Err(e) = backend::submit_line(&engine, line) {
            // Told, not just logged. A phone whose command went nowhere would
            // otherwise watch an agent think forever.
            backend::report_error(
                &handle,
                &engine,
                format!("That did not reach the engine on your desktop: {e}"),
            );
        }
    };

    let auth = app.state::<Remote>().auth.clone();
    let events = app.state::<backend::Backend>().events();
    tauri::async_runtime::spawn(remote::serve(endpoint, auth, events, submit));
    eprintln!("[aether] remote access on — this desktop is {id}");
    Ok(id)
}

/// Stop listening. Live sessions go with the endpoint.
#[tauri::command]
async fn remote_disable(app: AppHandle) -> Result<(), String> {
    let state = app.state::<Remote>();
    state.serving.store(false, Ordering::SeqCst);
    // Off means off. The endpoint is this device's whole presence on the
    // network, so closing it ends inbound sessions *and* any link this device
    // was driving — which is the honest reading of the switch, and the only one
    // that does not leave a paired phone talking to a desktop that says it is
    // not listening.
    if let Some(link) = state.link.lock().unwrap().take() {
        link.close();
    }
    let endpoint = state.endpoint.lock().unwrap().take();
    if let Some(endpoint) = endpoint {
        endpoint.close().await;
        eprintln!("[aether] remote access off");
    }
    Ok(())
}

/// Mint a pairing code for the QR the other device scans.
///
/// Returns the whole payload rather than the bare token, so the phone learns
/// the key to dial and the code to present in one scan and the user never types
/// either.
#[tauri::command]
fn remote_pair(app: AppHandle) -> Result<String, String> {
    let status = remote_status(app.clone());
    if !status.enabled {
        return Err("turn remote access on before pairing a device".into());
    }
    let endpoint_id = status
        .endpoint_id
        .ok_or("remote access is not listening yet")?;
    let token = app.state::<Remote>().auth.mint();
    let payload = serde_json::json!({
        "v": 1,
        "endpoint_id": endpoint_id,
        "pair": token,
    })
    .to_string();

    // The payload goes back as well as the picture: a QR is the fast path, but
    // a code you can read out over the phone is the one that works when a
    // camera will not focus.
    let svg = qrcode::QrCode::new(payload.as_bytes())
        .map_err(|e| format!("could not build the pairing code: {e}"))?
        .render::<qrcode::render::svg::Color>()
        .quiet_zone(true)
        .min_dimensions(240, 240)
        .build();
    // The renderer prefixes an XML declaration, which is a document-level thing
    // and is not legal inside `innerHTML`. Browsers mostly swallow it as a bogus
    // comment; "mostly" across four web views is not a bet worth taking for the
    // sake of keeping one line.
    let svg = svg
        .strip_prefix(r#"<?xml version="1.0" standalone="yes"?>"#)
        .unwrap_or(&svg)
        .to_string();

    serde_json::to_string(&serde_json::json!({ "payload": payload, "svg": svg }))
        .map_err(|e| e.to_string())
}

/// Dial a desktop and drive its engine from here. The phone's side of pairing.
///
/// `pair` is the one-time token, present only the first time this device
/// connects to that desktop.
#[tauri::command]
async fn remote_connect(
    app: AppHandle,
    endpoint_id: String,
    pair: Option<String>,
) -> Result<String, String> {
    let host: EndpointId = endpoint_id
        .trim()
        .parse()
        .map_err(|_| "that is not a desktop key".to_string())?;

    // The same endpoint the host role uses. One identity per device: a second
    // key here would mean re-pairing every time, and a second *endpoint* under
    // the same key would make this desktop unreachable to its own phone.
    let client = endpoint_for(&app).await?;

    let handle = app.clone();
    let announce = app.clone();
    let link = remote::connect(
        &client,
        host,
        pair,
        move |line| {
            // Straight onto the same channel the local engine's lines arrive
            // on. `backend.ts` cannot tell the difference and must not need to.
            match serde_json::from_str::<serde_json::Value>(&line) {
                Ok(value) if value.is_object() => {
                    let _ = tauri::Emitter::emit(&handle, backend::EVENT, value);
                }
                _ => eprintln!("[aether] unparseable line from the desktop: {line}"),
            }
        },
        move |state| {
            // Reported as narration rather than as an error: a phone that went
            // through a tunnel has not lost its pairing, and a red orb would
            // say it had.
            let text = match state {
                remote::LinkState::Connected => "Back in touch with your desktop.".to_string(),
                remote::LinkState::Reconnecting { attempt } => {
                    format!("Lost touch with your desktop — reconnecting (attempt {attempt}) …")
                }
            };
            let _ = tauri::Emitter::emit(
                &announce,
                backend::EVENT,
                serde_json::json!({ "event": "status_update", "text": text }),
            );
        },
    )
    .await?;

    let host = link.host().to_string();
    // Replace, and close what was replaced. Leaving the old link in place kept
    // its two pump tasks running and its QUIC connection open, which the far
    // end reads as a second live session from one device.
    if let Some(previous) = app.state::<Remote>().link.lock().unwrap().replace(link) {
        previous.close();
    }
    eprintln!("[aether] linked to desktop {host}");
    Ok(host)
}

/// Drop the link, and go back to whatever local engine there is.
#[tauri::command]
fn remote_disconnect(app: AppHandle) {
    if let Some(link) = app.state::<Remote>().link.lock().unwrap().take() {
        link.close();
        eprintln!("[aether] unlinked");
    }
}

/// Drop any outstanding code, so one no longer on screen is no longer live.
#[tauri::command]
fn remote_cancel_pairing(app: AppHandle) {
    app.state::<Remote>().auth.cancel_pairing();
}

/// Withdraw a device's authority — the answer to a lost phone.
#[tauri::command]
fn remote_revoke(app: AppHandle, endpoint_id: String) -> Result<bool, String> {
    let key: EndpointId = endpoint_id
        .parse()
        .map_err(|_| "that is not a device key".to_string())?;
    Ok(app.state::<Remote>().auth.revoke(&key))
}

/// The entry point on every platform.
///
/// `mobile_entry_point` is what iOS and Android call into — there is no `main`
/// there, the platform loads the library and calls this. On desktop `main.rs`
/// calls it directly.
#[cfg_attr(mobile, tauri::mobile_entry_point)]
pub fn run() {
    // On a phone there is no terminal. `mobile_entry_point` is called from
    // UIKit's `did_finish_launching`, which is an `extern "C"` frame — a panic
    // cannot unwind through it, so the process aborts with SIGABRT and the
    // message goes to a stderr nobody is reading. This writes it somewhere a
    // crash can be read back from instead.
    #[cfg(mobile)]
    std::panic::set_hook(Box::new(|info| {
        // Appended, not written: a panic unwinding through a destructor that
        // also panics produces a second one, and overwriting loses the first —
        // which is the only one that says what actually went wrong.
        use std::io::Write;
        let path = std::env::temp_dir().join("aether-panic.log");
        if let Ok(mut f) = std::fs::OpenOptions::new()
            .create(true)
            .append(true)
            .open(&path)
        {
            let _ = writeln!(f, "{info}");
        }
        eprintln!("[aether] panicked: {info}");
    }));

    tauri::Builder::default()
        .manage(backend::Backend::default())
        .setup(|app| {
            // Built here rather than as a Default because it needs the
            // platform's config directory, which only exists once there is an
            // app to ask.
            let path = app
                .path()
                .app_config_dir()
                .map_err(|e| format!("no config directory: {e}"))?
                .join("remote.json");
            app.manage(Remote::new(remote::Store::new(path)));
            Ok(())
        })
        .invoke_handler(tauri::generate_handler![
            backend::start,
            send,
            remote_status,
            remote_enable,
            remote_disable,
            remote_pair,
            remote_cancel_pairing,
            remote_revoke,
            remote_connect,
            remote_disconnect,
            ios::ios_available,
            ios::ios_open_url,
            ios::ios_run_shortcut,
        ])
        .build(tauri::generate_context!())
        .expect("error while building Aether")
        .run(|app, event| {
            // Closing stdin is the engine's shutdown signal, and it has to
            // happen while the app handle is still alive to do it. Left to
            // process teardown, the child would outlive us holding the
            // Accessibility and Screen Recording permissions open.
            if let tauri::RunEvent::ExitRequested { .. } | tauri::RunEvent::Exit = event {
                backend::shutdown(&tauri::Manager::state::<backend::Backend>(app));
            }
        });
}
