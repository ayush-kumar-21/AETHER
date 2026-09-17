//! Aether — Allied Empathy & Transcendent Human Elevation Resource.
//!
//! The Tauri shell. It does two things and deliberately not a third:
//!
//! * spawns the Go engine and relays its stdio protocol to the web view
//!   (`backend.rs`), and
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

/// The entry point on every platform.
///
/// `mobile_entry_point` is what iOS and Android call into — there is no `main`
/// there, the platform loads the library and calls this. On desktop `main.rs`
/// calls it directly.
#[cfg_attr(mobile, tauri::mobile_entry_point)]
pub fn run() {
    tauri::Builder::default()
        .manage(backend::Backend::default())
        .invoke_handler(tauri::generate_handler![backend::start, backend::send])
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
