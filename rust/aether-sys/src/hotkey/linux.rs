//! Linux: XGrabKey on the root window. Unsupported under native Wayland with
//! no XWayland, for the same reason apps/linux.rs's frontmost() is — the
//! compositor does not hand ordinary clients this kind of access, and saying
//! so plainly is better than pretending the chord will never fire.
//!
//! XGrabKey's grab is *passive* — it only activates on a future key-down
//! transition, it does not observe a key that is already held — unlike
//! CGEventTap or WH_KEYBOARD_LL, both stateless global observers of every
//! keyboard event regardless of when they started watching. Three fixes
//! follow from that, plus one from X's default autorepeat behavior:
//!
//! 1. wait_for_release must not open a *fresh* grab: by the time it would
//!    run, the key is already physically held (wait_for_press just confirmed
//!    it), and a passive grab established mid-hold never activates, so it
//!    would never see the eventual KeyRelease. Fix: wait_for_press leaves
//!    its connection and grab active in SESSION instead of ungrabbing, and
//!    wait_for_release inherits it — one grab spanning the whole
//!    press+release pair, established while the key was still up, exactly
//!    when a passive grab is able to activate.
//! 2. That persistence cuts the other way if wait_for_release is never
//!    called for a session (a cancelled RPC, a caller bug): SESSION would
//!    hold a live grab forever, and every later wait_for_press's own
//!    grab_key would hit BadAccess against that stale grab — permanently,
//!    for the rest of the process's life. Fix: wait_for_press drops and
//!    ungrabs whatever is already sitting in SESSION *before* calling
//!    setup() — a fresh press always starts from a clean slate.
//! 3. The grab has to ignore lock modifiers (CapsLock/Lock, NumLock/Mod2,
//!    ScrollLock/Mod5) — X11 passive grabs require an *exact* modifier
//!    match, so with any of them on, an exact-mask grab for e.g. ctrl+shift
//!    would simply never fire, silently. The tempting fix is
//!    ModMask::ANY — but a passive grab redirects the matching key to the
//!    grabbing client *instead of* the focused window, and ANY would
//!    redirect the chord's bare key in *every* modifier state, for the
//!    entire time wait_for_press is blocked (voice's idle state, i.e.
//!    almost always) — for ctrl+shift+v, plain "v" becomes untypable
//!    system-wide. Fix: grab the explicit combinations of the base mask
//!    with each subset of {Lock, Mod2, Mod5} (8 grabs), keeping
//!    relevant_state_matches as a defense-in-depth event-time filter.
//! 4. X's default (non-detectable) autorepeat sends a KeyRelease
//!    immediately followed by a KeyPress with the same keycode and
//!    timestamp on every repeat tick (~500ms by default) — with one grab
//!    now spanning the whole hold, wait_for_release would match that first
//!    repeat's KeyRelease and end the recording almost immediately. Fix:
//!    enable XKB's detectable autorepeat once per connection
//!    (enable_detectable_autorepeat) — the standard, documented fix every
//!    other Linux global-hotkey implementation uses; it makes a physically
//!    held key send exactly one KeyPress and one KeyRelease no matter how
//!    long it autorepeats.
//!
//! wait_for_press requires modifiers on the press edge (a chord is "pressed"
//! only when all of it is down at once); wait_for_release matches on keycode
//! alone, deliberately not modifiers — the grab is already known to be for
//! the right key, and requiring the same modifiers still be held at release
//! time would misfire on the ordinary case of lifting cmd/shift a few ms
//! before the letter key. Same fix as darwin.rs/windows.rs's release-edge
//! matching.
//!
//! ponytail: wait_for_release falls back to a fresh grab (the
//! `session_matches` miss case) when it is called without a preceding
//! wait_for_press for the same chord. That fallback keeps the original
//! mid-hold blind spot — it only matters for a caller that skips the
//! press/release pairing the public API assumes, which nothing in this
//! codebase does.

use std::sync::{mpsc, Mutex};
use std::thread;
use std::time::{Duration, Instant};

use x11rb::connection::Connection;
use x11rb::protocol::xkb::{self, ConnectionExt as _};
use x11rb::protocol::xproto::{ConnectionExt, GrabMode, KeyButMask, ModMask};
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

/// Compares only the modifier bits mod_mask() ever sets (Shift/Control/Mod1/
/// Mod4) between a received event's live `state` and the chord's wanted
/// mask — masking off Lock, NumLock (Mod2), Mod3, Mod5 and the mouse-button
/// bits KeyButMask also carries. With grab_key now registering the explicit
/// lock-combinations instead of ModMask::ANY, the X server already filters
/// to an exact match before delivery — this stays as a cheap defense-in-
/// depth check, not the only thing standing between a mismatched event and
/// a false signal.
fn relevant_state_matches(event_state: KeyButMask, want: ModMask) -> bool {
    let relevant: u16 =
        (KeyButMask::SHIFT | KeyButMask::CONTROL | KeyButMask::MOD1 | KeyButMask::MOD4).into();
    let event_bits: u16 = event_state.into();
    let want_bits: u16 = want.into();
    (event_bits & relevant) == (want_bits & relevant)
}

/// CapsLock (Lock), NumLock (Mod2) and ScrollLock (Mod5, on servers that map
/// it there) are, from X11's point of view, just more modifier bits — a
/// passive grab for exactly `base` never fires while any of them is on. This
/// enumerates `base` combined with every subset of the three (2^3 = 8
/// masks), which is what covers every lock-key combination without grabbing
/// ModMask::ANY (see the module comment on why ANY is wrong: it also grabs
/// the bare key with no modifiers, stealing it from every other application
/// for as long as the grab is held).
const IGNORED_LOCKS: [ModMask; 3] = [ModMask::LOCK, ModMask::M2, ModMask::M5];

fn grab_combinations(base: ModMask) -> impl Iterator<Item = ModMask> {
    (0u8..(1 << IGNORED_LOCKS.len())).map(move |bits| {
        let mut m = base;
        for (i, lock) in IGNORED_LOCKS.iter().enumerate() {
            if bits & (1 << i) != 0 {
                m |= *lock;
            }
        }
        m
    })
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

/// Enables XKB's detectable autorepeat on `conn` — see the module comment
/// (fix 4). This is a per-client setting, not persistent server state, so it
/// has to run once for every new connection setup() makes. Implemented
/// against the documented XKB protocol (UseExtension version negotiation,
/// then PerClientFlags with DETECTABLE_AUTO_REPEAT); not confirmed against a
/// live X session — see the fix report.
fn enable_detectable_autorepeat(conn: &impl Connection) -> Result<(), HotkeyError> {
    conn.xkb_use_extension(1, 0)
        .map_err(|e| HotkeyError::Failed(format!("could not negotiate the XKB extension: {e}")))?
        .reply()
        .map_err(|e| HotkeyError::Failed(format!("could not negotiate the XKB extension: {e}")))?;

    const USE_CORE_KBD: u16 = 0x0100; // xkb::ID::USE_CORE_KBD
    conn.xkb_per_client_flags(
        USE_CORE_KBD,
        xkb::PerClientFlag::DETECTABLE_AUTO_REPEAT,
        xkb::PerClientFlag::DETECTABLE_AUTO_REPEAT,
        0u8.into(),
        0u8.into(),
        0u8.into(),
    )
    .map_err(|e| HotkeyError::Failed(format!("could not enable detectable autorepeat: {e}")))?
    .reply()
    .map_err(|e| HotkeyError::Failed(format!("could not enable detectable autorepeat: {e}")))?;
    Ok(())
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

/// Grabs `keycode` on `root` across every lock-modifier combination of
/// `base` — see the module comment (fix 3) on why explicit combinations,
/// not ModMask::ANY. Unwinds whatever it already grabbed if a later
/// combination fails, rather than leaving a partial set in place.
fn grab_key(
    conn: &impl Connection,
    root: u32,
    keycode: u8,
    base: ModMask,
) -> Result<(), HotkeyError> {
    let mut grabbed = Vec::new();
    for mods in grab_combinations(base) {
        let result = conn
            .grab_key(true, root, mods, keycode, GrabMode::ASYNC, GrabMode::ASYNC)
            .map_err(|e| HotkeyError::Failed(format!("could not grab the hotkey: {e}")))
            .and_then(|cookie| {
                cookie.check().map_err(|e| {
                    HotkeyError::Failed(format!(
                        "could not grab the hotkey (already grabbed by another application?): {e}"
                    ))
                })
            });
        match result {
            Ok(()) => grabbed.push(mods),
            Err(e) => {
                for mods in grabbed {
                    let _ = conn.ungrab_key(keycode, root, mods);
                }
                let _ = conn.flush();
                return Err(e);
            }
        }
    }
    Ok(())
}

fn ungrab_key(conn: &impl Connection, root: u32, keycode: u8, base: ModMask) {
    for mods in grab_combinations(base) {
        let _ = conn.ungrab_key(keycode, root, mods);
    }
    let _ = conn.flush();
}

/// Resolve `chord` against the current keyboard mapping and grab it. Shared
/// setup for both waits below.
fn setup(chord: &Chord) -> Result<(RustConnection, u32, u8, ModMask), HotkeyError> {
    let (conn, screen_num) = connect()?;
    enable_detectable_autorepeat(&conn)?;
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

/// The connection + grab wait_for_press leaves active for wait_for_release
/// to inherit — see the module comment for why a fresh grab in
/// wait_for_release cannot work.
struct Session {
    conn: RustConnection,
    root: u32,
    keycode: u8,
    mods: ModMask,
}

static SESSION: Mutex<Option<Session>> = Mutex::new(None);

/// True when `session` is still grabbing the same key+modifiers `chord`
/// wants, resolved against the session's own connection (its keyboard
/// mapping, not a fresh one).
fn session_matches(session: &Session, chord: &Chord) -> bool {
    if session.mods != mod_mask(chord) {
        return false;
    }
    keysym_for(&chord.key)
        .and_then(|ks| keycode_for_keysym(&session.conn, ks).ok())
        .is_some_and(|kc| kc == session.keycode)
}

pub fn wait_for_press(chord: &Chord) -> Result<(), HotkeyError> {
    // A previous cycle may have been abandoned (a cancelled RPC, a caller
    // bug) without a matching wait_for_release, leaving its grab live in
    // SESSION. A fresh press always starts from a clean slate: ungrab
    // whatever's there before grabbing again, or setup()'s own grab_key
    // would hit BadAccess against our own stale grab and this hotkey would
    // be bricked for the rest of the process's life.
    if let Some(stale) = SESSION.lock().unwrap_or_else(|p| p.into_inner()).take() {
        ungrab_key(&stale.conn, stale.root, stale.keycode, stale.mods);
    }

    let (conn, root, keycode, mods) = setup(chord)?;
    let result = loop {
        match conn.wait_for_event() {
            Ok(Event::KeyPress(e))
                if e.detail == keycode && relevant_state_matches(e.state, mods) =>
            {
                break Ok(())
            }
            Ok(_) => continue,
            Err(e) => break Err(HotkeyError::Failed(format!("the X connection failed: {e}"))),
        }
    };
    match result {
        // Handed off to wait_for_release, deliberately still grabbed — see
        // the module comment on why ungrabbing here would break it.
        Ok(()) => {
            let mut guard = SESSION.lock().unwrap_or_else(|p| p.into_inner());
            *guard = Some(Session {
                conn,
                root,
                keycode,
                mods,
            });
            Ok(())
        }
        Err(e) => {
            ungrab_key(&conn, root, keycode, mods);
            Err(e)
        }
    }
}

pub fn wait_for_release(chord: &Chord, max_duration: Duration) -> Result<Duration, HotkeyError> {
    let start = Instant::now();

    let reusable = SESSION
        .lock()
        .unwrap_or_else(|p| p.into_inner())
        .take()
        .filter(|s| session_matches(s, chord));
    let (conn, root, keycode, mods) = match reusable {
        Some(s) => (s.conn, s.root, s.keycode, s.mods),
        None => setup(chord)?,
    };

    // x11rb's own event-loop-integration docs recommend exactly this: a
    // dedicated thread running wait_for_event() in a loop, so a timeout on
    // the caller's side never races an event that is already buffered
    // internally but whose socket has gone quiet. RustConnection is
    // documented Send + Sync, which is what makes moving it here sound.
    let (tx, rx) = mpsc::channel();
    thread::spawn(move || loop {
        match conn.wait_for_event() {
            // Keycode only, deliberately no modifier check here — see the
            // module comment.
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
        // thread above until the physical key actually comes back up.
        Err(_) => Ok(start.elapsed()),
    }
}

// This file only compiles under cfg(target_os = "linux"), so these tests run
// on Linux, not on this (macOS) development host — `cargo check`/`clippy
// --target x86_64-unknown-linux-gnu` confirm the file compiles, but not that
// these pass; there is no way to run them here. session_matches, the
// grab-persistence/stale-session-cleanup fixes and detectable autorepeat all
// need a live X11 connection and are not covered by these — they document
// and exercise the pure pieces: relevant_state_matches, grab_combinations,
// and the mask/keysym helpers.
#[cfg(test)]
mod tests {
    use super::*;

    fn chord(modifiers: u32, key: &str) -> Chord {
        Chord {
            modifiers,
            key: key.to_string(),
        }
    }

    fn state_with(mods: ModMask, extra: KeyButMask) -> KeyButMask {
        let mods_as_keybut = KeyButMask::from(u16::from(mods));
        mods_as_keybut | extra
    }

    #[test]
    fn relevant_state_matches_the_exact_wanted_modifiers() {
        let want = mod_mask(&chord(MOD_CMD | MOD_SHIFT, "v"));
        let state = state_with(want, KeyButMask::from(0u16));
        assert!(relevant_state_matches(state, want));
    }

    #[test]
    fn relevant_state_ignores_capslock_and_numlock() {
        // Finding #4: a passive grab requires an exact modifier match, so
        // without this masking, CapsLock (Lock) or NumLock (Mod2) being on
        // would make an otherwise-correct chord fail to match.
        let want = mod_mask(&chord(MOD_CTRL, "v"));
        let with_locks = state_with(want, KeyButMask::LOCK | KeyButMask::MOD2);
        assert!(relevant_state_matches(with_locks, want));
    }

    #[test]
    fn relevant_state_ignores_mouse_buttons() {
        let want = mod_mask(&chord(0, "v"));
        let with_button = state_with(want, KeyButMask::BUTTON1);
        assert!(relevant_state_matches(with_button, want));
    }

    #[test]
    fn relevant_state_rejects_a_missing_modifier() {
        let want = mod_mask(&chord(MOD_CMD | MOD_SHIFT, "v"));
        let only_shift = KeyButMask::SHIFT;
        assert!(!relevant_state_matches(only_shift, want));
    }

    #[test]
    fn relevant_state_rejects_an_extra_modifier() {
        // Exact-equality match on the relevant bits, not "at least these".
        let want = mod_mask(&chord(MOD_SHIFT, "v"));
        let shift_and_ctrl = KeyButMask::SHIFT | KeyButMask::CONTROL;
        assert!(!relevant_state_matches(shift_and_ctrl, want));
    }

    #[test]
    fn keysym_for_ascii_is_the_identity() {
        assert_eq!(keysym_for("v"), Some(b'v' as u32));
        assert_eq!(keysym_for("0"), Some(b'0' as u32));
        assert_eq!(keysym_for("space"), Some(0x0020));
    }

    #[test]
    fn keysym_for_rejects_multi_char_non_space() {
        assert_eq!(keysym_for("f13"), None);
    }

    #[test]
    fn grab_combinations_covers_every_lock_subset_exactly_once() {
        // Finding 3's fix: base plus every subset of {Lock, Mod2, Mod5} —
        // 8 distinct masks, all still containing base, none equal to
        // ModMask::ANY (which would also match the bare key alone).
        let base = mod_mask(&chord(MOD_CTRL | MOD_SHIFT, "v"));
        let combos: Vec<ModMask> = grab_combinations(base).collect();
        assert_eq!(combos.len(), 8);
        assert_eq!(
            combos
                .iter()
                .collect::<std::collections::HashSet<_>>()
                .len(),
            8
        );
        for m in &combos {
            assert_eq!(*m & base, base, "every combination must still require base");
        }
        assert!(
            combos.contains(&base),
            "the no-lock combination (base itself) must be included"
        );
    }
}
