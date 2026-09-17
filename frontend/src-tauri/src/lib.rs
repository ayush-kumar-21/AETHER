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
    endpoint: Mutex<Option<Endpoint>>,
}

impl Remote {
    fn new(store: remote::Store) -> Self {
        Self {
            secret: store.secret_key(),
            auth: Arc::new(remote::Auth::restored(store)),
            endpoint: Mutex::new(None),
        }
    }
}

/// What the settings UI needs to draw the remote-access panel.
#[derive(serde::Serialize)]
struct RemoteStatus {
    enabled: bool,
    /// This desktop's public key, as the phone must dial it. Not a secret —
    /// knowing it lets you *try*, not connect.
    endpoint_id: Option<String>,
    paired: Vec<String>,
}

#[tauri::command]
fn remote_status(app: AppHandle) -> RemoteStatus {
    let state = app.state::<Remote>();
    let endpoint = state.endpoint.lock().unwrap();
    RemoteStatus {
        enabled: endpoint.is_some(),
        endpoint_id: endpoint.as_ref().map(|e| e.id().to_string()),
        paired: state.auth.paired().iter().map(|k| k.to_string()).collect(),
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
            eprintln!("[aether] remote command rejected: {e}");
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
    serde_json::to_string(&serde_json::json!({
        "v": 1,
        "endpoint_id": endpoint_id,
        "pair": token,
    }))
    .map_err(|e| e.to_string())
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
            backend::send,
            remote_status,
            remote_enable,
            remote_disable,
            remote_pair,
            remote_cancel_pairing,
            remote_revoke,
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
