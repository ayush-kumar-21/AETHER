//! Linux: XGrabKey on the root window. Unsupported under native Wayland with
//! no XWayland, for the same reason apps/linux.rs's frontmost() is — the
//! compositor does not hand ordinary clients this kind of access, and saying
//! so plainly is better than pretending the chord will never fire.
//!
//! XGrabKey's grab is *stateful* — it activates on the next matching press,
//! it does not observe a key that is already held — unlike CGEventTap or
//! WH_KEYBOARD_LL, both stateless global observers of every keyboard event
//! regardless of when they started watching. That difference matters here:
//! wait_for_press always ungrabs before returning, and that is required, not
//! just tidy — a second XGrabKey for the same key+modifiers while the first
//! grab is still held fails with BadAccess, which would break every ordinary
//! press-then-release cycle if wait_for_press left its grab open behind it.
//!
//! wait_for_release cannot make the same before-return promise on its
//! timeout path: if max_duration elapses before the physical key comes back
//! up, the grab is still legitimately held by the background thread that is
//! still waiting for that release, and it only clears once the key is
//! actually released.
//! ponytail: a still-held key across a timed-out wait_for_release can make
//! the *next* wait_for_press's grab fail (BadAccess) until the user releases
//! the physical key. Upgrade path if this bites in practice: XRecord for a
//! stateless global observer, matching the macOS/Windows shape exactly,
//! instead of XGrabKey.

use std::sync::mpsc;
use std::thread;
use std::time::{Duration, Instant};

use x11rb::connection::Connection;
use x11rb::protocol::xproto::{ConnectionExt, GrabMode, ModMask};
use x11rb::protocol::Event;
use x11rb::rust_connection::RustConnection;

use super::{Chord, HotkeyError, MOD_ALT, MOD_CMD, MOD_CTRL, MOD_SHIFT};

fn mod_mask(chord: &Chord) -> ModMask {
    let mut mask = ModMask::from(0u16);
    if chord.modifiers & MOD_CMD != 0 {
        mask |= ModMask::M4; // super/windows key
    }
    if chord.modifiers & MOD_CTRL != 0 {
        mask |= ModMask::CONTROL;
    }
    if chord.modifiers & MOD_ALT != 0 {
        mask |= ModMask::M1;
    }
    if chord.modifiers & MOD_SHIFT != 0 {
        mask |= ModMask::SHIFT;
    }
    mask
}

fn connect() -> Result<(RustConnection, usize), HotkeyError> {
    if std::env::var("WAYLAND_DISPLAY").is_ok() {
        x11rb::connect(None).map_err(|_| {
            HotkeyError::Unsupported(
                "the push-to-talk hotkey is not readable under native Wayland".into(),
            )
        })
    } else {
        x11rb::connect(None)
            .map_err(|e| HotkeyError::Failed(format!("cannot connect to the X server: {e}")))
    }
}

/// X11 keysyms for the Latin-1 printable range are their own codepoint
/// (`XK_a == 'a' as u32`, `XK_0 == '0' as u32`, and so on) — the same small,
/// deliberately short table darwin.rs's keycode_matches uses, just without
/// needing one: for the characters a push-to-talk chord actually uses, the
/// mapping is the identity function.
fn keysym_for(key: &str) -> Option<u32> {
    if key == "space" {
        return Some(0x0020);
    }
    let mut chars = key.chars();
    let only = chars.next()?;
    if chars.next().is_some() {
        return None;
    }
    match only {
        'a'..='z' | '0'..='9' => Some(only as u32),
        _ => None,
    }
}

/// The keycode this X server's current keyboard mapping assigns to `keysym`.
/// XGrabKey grabs a keycode, not a keysym, so the mapping has to be resolved
/// first — the same reason a Cocoa app needs CGKeyCode, not a character.
fn keycode_for_keysym(conn: &impl Connection, keysym: u32) -> Result<u8, HotkeyError> {
    let setup = conn.setup();
    let min_keycode = setup.min_keycode;
    let count = setup
        .max_keycode
        .saturating_sub(min_keycode)
        .saturating_add(1);
    let mapping = conn
        .get_keyboard_mapping(min_keycode, count)
        .map_err(|e| HotkeyError::Failed(format!("could not read the keyboard mapping: {e}")))?
        .reply()
        .map_err(|e| HotkeyError::Failed(format!("could not read the keyboard mapping: {e}")))?;
    let per_keycode = mapping.keysyms_per_keycode as usize;
    if per_keycode == 0 {
        return Err(HotkeyError::Failed(
            "the X server reported an empty keyboard mapping".into(),
        ));
    }
    for (i, row) in mapping.keysyms.chunks(per_keycode).enumerate() {
        if row.contains(&keysym) {
            return Ok(min_keycode + i as u8);
        }
    }
    Err(HotkeyError::Failed(
        "no key on this keyboard layout produces the configured hotkey's key".into(),
    ))
}

fn grab_key(
    conn: &impl Connection,
    root: u32,
    keycode: u8,
    mods: ModMask,
) -> Result<(), HotkeyError> {
    conn.grab_key(true, root, mods, keycode, GrabMode::ASYNC, GrabMode::ASYNC)
        .map_err(|e| HotkeyError::Failed(format!("could not grab the hotkey: {e}")))?
        .check()
        .map_err(|e| {
            HotkeyError::Failed(format!(
                "could not grab the hotkey (already grabbed by another application?): {e}"
            ))
        })
}

fn ungrab_key(conn: &impl Connection, root: u32, keycode: u8, mods: ModMask) {
    let _ = conn.ungrab_key(keycode, root, mods);
    let _ = conn.flush();
}

/// Resolve `chord` against the current keyboard mapping and grab it. Shared
/// setup for both waits below.
fn setup(chord: &Chord) -> Result<(RustConnection, u32, u8, ModMask), HotkeyError> {
    let (conn, screen_num) = connect()?;
    let root = conn.setup().roots[screen_num].root;
    let keysym = keysym_for(&chord.key).ok_or_else(|| {
        HotkeyError::Failed(format!(
            "hotkey key {:?} has no X11 keysym mapping",
            chord.key
        ))
    })?;
    let keycode = keycode_for_keysym(&conn, keysym)?;
    let mods = mod_mask(chord);
    grab_key(&conn, root, keycode, mods)?;
    Ok((conn, root, keycode, mods))
}

pub fn wait_for_press(chord: &Chord) -> Result<(), HotkeyError> {
    let (conn, root, keycode, mods) = setup(chord)?;
    let result = loop {
        match conn.wait_for_event() {
            Ok(Event::KeyPress(e)) if e.detail == keycode => break Ok(()),
            Ok(_) => continue,
            Err(e) => break Err(HotkeyError::Failed(format!("the X connection failed: {e}"))),
        }
    };
    // Always ungrab before returning — see the module comment on why this
    // one, unlike wait_for_release's timeout path, cannot be left open.
    ungrab_key(&conn, root, keycode, mods);
    result
}

pub fn wait_for_release(chord: &Chord, max_duration: Duration) -> Result<Duration, HotkeyError> {
    let start = Instant::now();
    let (conn, root, keycode, mods) = setup(chord)?;

    // x11rb's own event-loop-integration docs recommend exactly this: a
    // dedicated thread running wait_for_event() in a loop, so a timeout on
    // the caller's side never races an event that is already buffered
    // internally but whose socket has gone quiet. RustConnection is
    // documented Send + Sync, which is what makes moving it here sound.
    let (tx, rx) = mpsc::channel();
    thread::spawn(move || loop {
        match conn.wait_for_event() {
            Ok(Event::KeyRelease(e)) if e.detail == keycode => {
                ungrab_key(&conn, root, keycode, mods);
                let _ = tx.send(Ok(()));
                return;
            }
            Ok(_) => continue,
            Err(e) => {
                let _ = tx.send(Err(HotkeyError::Failed(format!(
                    "the X connection failed: {e}"
                ))));
                return;
            }
        }
    });

    match rx.recv_timeout(max_duration.saturating_sub(start.elapsed())) {
        Ok(Ok(())) => Ok(start.elapsed()),
        Ok(Err(e)) => Err(e),
        // Timed out still held: the grab is left in place, watched by the
        // thread above until the physical key actually comes back up — see
        // the module comment's ponytail note.
        Err(_) => Ok(start.elapsed()),
    }
}
