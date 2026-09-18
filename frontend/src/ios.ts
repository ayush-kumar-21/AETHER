/// The automation an iPhone permits.
///
/// Aether's real automation lives in the Go engine and drives the machine it
/// runs on. A phone has no such machine: iOS has no API for reading another
/// app's screen and none for injecting touches into one, in any language. What
/// it does sanction is Shortcuts and URL schemes, and those are what this is.
///
/// Both are fire-and-forget — iOS backgrounds Aether to run them — so the only
/// honest confirmation is that the system accepted the request. Anything that
/// has to watch an outcome belongs on the desktop, over the paired link.
///
/// See `src-tauri/src/ios.rs` and `gen/apple/Sources/aether/Automation.swift`.

import { invoke } from "@tauri-apps/api/core";

const embedded = "__TAURI_INTERNALS__" in window;

/// Whether this device can run any of it. False on every desktop, so a Mac
/// never offers a control it could not honour.
export const available = (): Promise<boolean> =>
  embedded ? invoke<boolean>("ios_available") : Promise.resolve(false);

/// Run one of the user's own Shortcuts by name.
///
/// The name is whatever appears in the Shortcuts app. Nothing here can list
/// them — there is no API for that — so it has to come from the person, who is
/// the only one who knows.
export const runShortcut = (name: string, input?: string): Promise<void> =>
  invoke<void>("ios_run_shortcut", { name, input: input || null });

/// Open a URL, or another app.
export const openUrl = (url: string): Promise<void> =>
  invoke<void>("ios_open_url", { url });
