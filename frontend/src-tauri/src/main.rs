// Prevents a console window from opening alongside the app on Windows release
// builds. Aether's log is the engine's stderr, which `tauri dev` forwards.
#![cfg_attr(not(debug_assertions), windows_subsystem = "windows")]

fn main() {
    aether_lib::run()
}
