//! The automation iOS permits, reached from Swift.
//!
//! Aether's automation lives in the Go engine and drives the machine it runs
//! on. On a phone there is nothing to drive: iOS has no API for reading another
//! app's screen and none for injecting touches into one, and no entitlement
//! grants either. That is a property of the platform, not of the language — the
//! Swift in `gen/apple/Sources/aether/Automation.swift` is here because Swift
//! has the bindings for what iOS *does* sanction, not because it lifts a limit.
//!
//! Two doors, and they are real ones:
//!
//! * **Shortcuts.** A user's own shortcuts drive other apps, HomeKit, messages
//!   and files, because the user built and authorised them. Running one by name
//!   is the nearest thing to automation the platform offers.
//! * **URL schemes.** Opening another app, optionally at a place inside it.
//!
//! Both are fire-and-forget: iOS backgrounds this app to run them, so the only
//! honest answer is whether the system accepted the request. Anything that has
//! to observe an outcome belongs on the Mac, over the paired link — which is
//! what the rest of `remote.rs` exists for.

use tauri::AppHandle;

#[cfg(target_os = "ios")]
mod ffi {
    use std::ffi::{c_char, CString};

    // Implemented in Swift; see Automation.swift for the other half.
    extern "C" {
        fn aether_ios_open_url(url: *const c_char) -> bool;
        fn aether_ios_run_shortcut(name: *const c_char, input: *const c_char) -> bool;
    }

    pub fn open_url(url: &str) -> Result<(), String> {
        // An interior NUL cannot cross into C, and a URL containing one is not
        // a URL anyone typed on purpose.
        let c = CString::new(url).map_err(|_| "that is not a usable URL".to_string())?;
        // SAFETY: the pointer is valid for the duration of the call and Swift
        // copies the string before returning.
        if unsafe { aether_ios_open_url(c.as_ptr()) } {
            Ok(())
        } else {
            Err("iOS would not open that — nothing on this phone handles it".into())
        }
    }

    pub fn run_shortcut(name: &str, input: Option<&str>) -> Result<(), String> {
        let c_name = CString::new(name).map_err(|_| "that is not a usable name".to_string())?;
        let c_input = match input {
            Some(text) if !text.is_empty() => {
                Some(CString::new(text).map_err(|_| "that is not usable input".to_string())?)
            }
            _ => None,
        };
        let input_ptr = c_input.as_ref().map_or(std::ptr::null(), |c| c.as_ptr());
        // SAFETY: both pointers are valid for the duration of the call, and the
        // null input pointer is the documented "no input" case on the Swift
        // side.
        if unsafe { aether_ios_run_shortcut(c_name.as_ptr(), input_ptr) } {
            Ok(())
        } else {
            Err("that shortcut did not run — check the name in the Shortcuts app".into())
        }
    }
}

/// Whether this device can run any of it.
///
/// The interface asks before offering the controls, so a Mac never shows a
/// "Run a Shortcut" box it could not honour.
#[tauri::command]
pub fn ios_available() -> bool {
    cfg!(target_os = "ios")
}

/// Open a URL, or another app.
#[tauri::command]
pub fn ios_open_url(_app: AppHandle, url: String) -> Result<(), String> {
    #[cfg(target_os = "ios")]
    {
        return ffi::open_url(url.trim());
    }
    #[cfg(not(target_os = "ios"))]
    {
        let _ = url;
        Err("this only works on an iPhone or iPad".into())
    }
}

/// Run one of the user's own Shortcuts by name.
#[tauri::command]
pub fn ios_run_shortcut(
    _app: AppHandle,
    name: String,
    input: Option<String>,
) -> Result<(), String> {
    #[cfg(target_os = "ios")]
    {
        return ffi::run_shortcut(name.trim(), input.as_deref());
    }
    #[cfg(not(target_os = "ios"))]
    {
        let _ = (name, input);
        Err("this only works on an iPhone or iPad".into())
    }
}
