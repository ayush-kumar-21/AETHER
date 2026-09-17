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
    /// The listening endpoint, when hosting. Desktop's side.
    endpoint: Mutex<Option<Endpoint>>,
    /// Held while `remote_enable` is binding, so a double tap on the switch
    /// does not leave a second endpoint bound and unreachable.
    binding: AtomicBool,
    /// The dialling endpoint and the live link, when driving someone else's
    /// engine. The phone's side.
    client: Mutex<Option<Endpoint>>,
    link: Mutex<Option<remote::Link>>,
}

impl Remote {
    fn new(store: remote::Store) -> Self {
        Self {
            secret: store.secret_key(),
            auth: Arc::new(remote::Auth::restored(store)),
            endpoint: Mutex::new(None),
            binding: AtomicBool::new(false),
            client: Mutex::new(None),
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
    if let Some(link) = app.state::<Remote>().link.lock().unwrap().as_ref() {
        return link.send(&line);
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
    let (enabled, endpoint_id) = {
        let endpoint = state.endpoint.lock().unwrap();
        (
            endpoint.is_some(),
            endpoint.as_ref().map(|e| e.id().to_string()),
        )
    };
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
#[tauri::command]
async fn remote_enable(app: AppHandle) -> Result<String, String> {
    if let Some(id) = remote_status(app.clone()).endpoint_id {
        return Ok(id); // Already listening. Enabling twice is not two endpoints.
    }
    // Binding is async, so the check above cannot be held across it under a
    // plain lock. This flag is the guard instead: two taps on the switch race
    // to set it and only one proceeds.
    if app.state::<Remote>().binding.swap(true, Ordering::SeqCst) {
        return Err("remote access is already starting".into());
    }
    let result = bind_and_serve(&app).await;
    app.state::<Remote>().binding.store(false, Ordering::SeqCst);
    result
}

async fn bind_and_serve(app: &AppHandle) -> Result<String, String> {
    let endpoint = Endpoint::builder(presets::N0)
        .secret_key(app.state::<Remote>().secret.clone())
        .alpns(vec![remote::ALPN.to_vec()])
        .bind()
        .await
        .map_err(|e| format!("could not start remote access: {e}"))?;
    let id = endpoint.id().to_string();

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

    let state = app.state::<Remote>();
    let auth = state.auth.clone();
    let events = app.state::<backend::Backend>().events();
    *state.endpoint.lock().unwrap() = Some(endpoint.clone());

    tauri::async_runtime::spawn(remote::serve(endpoint, auth, events, submit));
    eprintln!("[aether] remote access on — this desktop is {id}");
    Ok(id)
}

/// Stop listening. Live sessions go with the endpoint.
#[tauri::command]
async fn remote_disable(app: AppHandle) -> Result<(), String> {
    let endpoint = app.state::<Remote>().endpoint.lock().unwrap().take();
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
    let endpoint_id = status
        .endpoint_id
        .ok_or("turn remote access on before pairing a device")?;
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

    // One dialling endpoint for the life of the app: its key is *this device's*
    // identity, and a new one per attempt would mean re-pairing every time.
    let existing = app.state::<Remote>().client.lock().unwrap().clone();
    let client = match existing {
        Some(endpoint) => endpoint,
        None => {
            let endpoint = Endpoint::builder(presets::N0)
                .secret_key(app.state::<Remote>().secret.clone())
                .bind()
                .await
                .map_err(|e| format!("could not start networking: {e}"))?;
            *app.state::<Remote>().client.lock().unwrap() = Some(endpoint.clone());
            endpoint
        }
    };

    let handle = app.clone();
    let link = remote::connect(&client, host, pair, move |line| {
        // Straight onto the same channel the local engine's lines arrive on.
        // `backend.ts` cannot tell the difference and must not need to.
        match serde_json::from_str::<serde_json::Value>(&line) {
            Ok(value) if value.is_object() => {
                let _ = tauri::Emitter::emit(&handle, backend::EVENT, value);
            }
            _ => eprintln!("[aether] unparseable line from the desktop: {line}"),
        }
    })
    .await?;

    let host = link.host().to_string();
    *app.state::<Remote>().link.lock().unwrap() = Some(link);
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
