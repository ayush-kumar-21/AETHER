//! macOS: a CGEventTap watching keyDown/keyUp for one configured chord.
//!
//! CGEventTap delivers on its own thread, same constraint the existing kill
//! switch documents in backend/sys/killswitch_darwin.go — the callback must do
//! as little as possible and never touch anything that expects the main
//! thread. Here it only sends on a channel.
//!
//! Ported from backend/sys/killswitch_darwin.m's CGEventTapCreate shape (tap
//! creation, a run-loop source on its own thread, enable, a callback that
//! reads the keycode and flags off the CGEvent directly). That file's
//! comment records why: the Python predecessor called
//! `+[NSEvent eventWithCGEvent:]` from the tap's own thread, which on a
//! caps-lock toggle reached `dispatch_assert_queue` off the main queue and
//! aborted the process with SIGTRAP. `on_event` below never constructs or
//! touches an NSEvent — only CGEvent accessors, on the tap thread.
//!
//! One deliberate divergence from killswitch_darwin.m: that file's tap lives
//! for the process's whole lifetime (started once, stopped at shutdown), so
//! its C shim keeps the tap/run-loop/thread in static globals with no
//! teardown between waits. `wait_for_press` and `wait_for_release` are each
//! called fresh per push-to-talk cycle, so a tap here is scoped to one call:
//! `spawn_tap` creates it, and `TapHandle::stop` tears it down (disables the
//! tap, stops its run loop, joins its thread) before the call returns —
//! otherwise every press/release would leak one system-wide event tap and
//! thread forever.
//!
//! Two more fixes that fall out of that per-call scoping: (1) the gap
//! between wait_for_press's tap tearing down and wait_for_release's tap
//! coming back up is real time in which the key could already come back up
//! — wait_for_release checks CGEventSource::key_state once its tap is live
//! and treats "not held" as an immediate release rather than waiting for an
//! event that already happened. (2) the release edge matches keycode only,
//! not the full chord — requiring modifiers still held at release time
//! misfires on the ordinary case of lifting cmd/shift a few ms before the
//! letter key. killswitch_darwin.m never hit either: it only watches
//! keyDown, once, for the life of the process.

use std::cell::RefCell;
use std::ffi::c_void;
use std::ptr::NonNull;
use std::sync::mpsc;
use std::thread;
use std::time::{Duration, Instant};

use objc2_core_foundation::{kCFRunLoopCommonModes, CFMachPort, CFRetained, CFRunLoop};
use objc2_core_graphics::{
    CGEvent, CGEventField, CGEventFlags, CGEventMask, CGEventSource, CGEventSourceStateID,
    CGEventTapLocation, CGEventTapOptions, CGEventTapPlacement, CGEventTapProxy, CGEventType,
};

use super::{Chord, HotkeyError, MOD_ALT, MOD_CMD, MOD_CTRL, MOD_SHIFT};

/// Full chord match: keycode and every modifier bit — this is what "the
/// chord is pressed" means, so it's used on the press edge only.
fn matches(chord: &Chord, keycode: i64, flags: CGEventFlags) -> bool {
    let want_cmd = chord.modifiers & MOD_CMD != 0;
    let want_ctrl = chord.modifiers & MOD_CTRL != 0;
    let want_alt = chord.modifiers & MOD_ALT != 0;
    let want_shift = chord.modifiers & MOD_SHIFT != 0;
    let has_cmd = flags.contains(CGEventFlags::MaskCommand);
    let has_ctrl = flags.contains(CGEventFlags::MaskControl);
    let has_alt = flags.contains(CGEventFlags::MaskAlternate);
    let has_shift = flags.contains(CGEventFlags::MaskShift);
    want_cmd == has_cmd
        && want_ctrl == has_ctrl
        && want_alt == has_alt
        && want_shift == has_shift
        && keycode_matches(&chord.key, keycode)
}

/// A small, deliberately short table: push-to-talk chords are letters, digits
/// and space, not the whole keyboard. Extend as real chords need it.
fn keycode_for(key: &str) -> Option<i64> {
    Some(match key {
        "space" => 49,
        "a" => 0,
        "b" => 11,
        "c" => 8,
        "d" => 2,
        "e" => 14,
        "f" => 3,
        "g" => 5,
        "h" => 4,
        "i" => 34,
        "j" => 38,
        "k" => 40,
        "l" => 37,
        "m" => 46,
        "n" => 45,
        "o" => 31,
        "p" => 35,
        "q" => 12,
        "r" => 15,
        "s" => 1,
        "t" => 17,
        "u" => 32,
        "v" => 9,
        "w" => 13,
        "x" => 7,
        "y" => 16,
        "z" => 6,
        _ => return None,
    })
}

fn keycode_matches(key: &str, keycode: i64) -> bool {
    keycode_for(key) == Some(keycode)
}

enum Signal {
    Pressed,
    Released,
}

/// State the tap's callback needs, boxed and handed to CGEventTapCreate as
/// its refcon. Only ever touched from the tap's own thread: built there,
/// read there by `on_event`, freed there once the run loop stops.
struct CallbackContext {
    chord: Chord,
    tx: mpsc::Sender<Signal>,
    // Filled in right after CGEventTapCreate succeeds, so a disabled-by-
    // timeout/user-input event can re-enable the same tap — the recovery
    // killswitch_darwin.m's on_event documents as required, not optional.
    tap: RefCell<Option<CFRetained<CFMachPort>>>,
}

unsafe extern "C-unwind" fn on_event(
    _proxy: CGEventTapProxy,
    event_type: CGEventType,
    event: NonNull<CGEvent>,
    user_info: *mut c_void,
) -> *mut CGEvent {
    if user_info.is_null() {
        return event.as_ptr();
    }
    // SAFETY: user_info is the CallbackContext this same thread boxed in
    // spawn_tap before creating the tap; the box outlives every callback
    // invocation, since it is only freed after CFRunLoop::run() returns.
    let ctx = unsafe { &*(user_info as *const CallbackContext) };

    if event_type == CGEventType::TapDisabledByTimeout
        || event_type == CGEventType::TapDisabledByUserInput
    {
        if let Some(tap) = ctx.tap.borrow().as_ref() {
            CGEvent::tap_enable(tap, true);
        }
        return event.as_ptr();
    }

    if event_type != CGEventType::KeyDown && event_type != CGEventType::KeyUp {
        return event.as_ptr();
    }

    // Read the keycode and flags off the CGEvent directly — never construct
    // or touch an NSEvent here. See the module comment.
    let cg_event = unsafe { event.as_ref() };
    let keycode = CGEvent::integer_value_field(Some(cg_event), CGEventField::KeyboardEventKeycode);

    // Press requires the full chord (keycode + every modifier); release
    // matches on keycode alone. Requiring the modifiers still be held at
    // release time would misfire on the ordinary case of lifting cmd/shift
    // a few ms before the letter key — routine hand movement, not a
    // different chord.
    let matched = if event_type == CGEventType::KeyDown {
        let flags = CGEvent::flags(Some(cg_event));
        matches(&ctx.chord, keycode, flags)
    } else {
        keycode_matches(&ctx.chord.key, keycode)
    };

    if matched {
        let signal = if event_type == CGEventType::KeyDown {
            Signal::Pressed
        } else {
            Signal::Released
        };
        let _ = ctx.tx.send(signal);
    }

    // Listen-only: the event always passes through untouched.
    event.as_ptr()
}

extern "C-unwind" {
    // Declared directly rather than routed through CFRunLoop::stop(&self):
    // that method needs a live &CFRunLoop, and objc2-core-foundation marks
    // CFRunLoop as !Send/!Sync (conservatively — most of its API does need
    // the owning thread). CFRunLoopStop itself is the documented exception,
    // explicitly safe to call from any thread; it is exactly how
    // killswitch_darwin.m's aether_stop_killswitch stops gRunLoop from a
    // thread other than gThread.
    fn CFRunLoopStop(rl: *mut c_void);
}

/// A raw CFRunLoopRef, sendable across the thread boundary on the strength of
/// CFRunLoopStop's documented thread-safety (see above) rather than the
/// wrapper crate's general-purpose !Send marker.
struct RawRunLoop(*mut c_void);
// SAFETY: only ever used to call the thread-safe CFRunLoopStop; the pointee
// is a process/thread-owned CF singleton kept alive by the tap thread still
// running, not by any refcount this struct holds.
unsafe impl Send for RawRunLoop {}

struct TapHandle {
    run_loop: RawRunLoop,
    thread: thread::JoinHandle<()>,
}

impl TapHandle {
    fn stop(self) {
        unsafe { CFRunLoopStop(self.run_loop.0) };
        let _ = self.thread.join();
    }
}

/// Create a tap for `chord` on its own thread and hand back a handle to stop
/// it plus the channel it reports Pressed/Released on. Blocks until the tap
/// thread reports the tap is up (or why it could not be).
fn spawn_tap(chord: Chord) -> Result<(TapHandle, mpsc::Receiver<Signal>), HotkeyError> {
    let (ready_tx, ready_rx) = mpsc::channel::<Result<RawRunLoop, HotkeyError>>();
    let (tx, rx) = mpsc::channel::<Signal>();

    let thread = thread::Builder::new()
        .name("aether-hotkey-tap".to_string())
        .spawn(move || {
            let ctx = Box::new(CallbackContext {
                chord,
                tx,
                tap: RefCell::new(None),
            });
            let ctx_ptr = Box::into_raw(ctx);

            let mask: CGEventMask =
                (1u64 << CGEventType::KeyDown.0) | (1u64 << CGEventType::KeyUp.0);

            // SAFETY: on_event matches CGEventTapCallBack's signature exactly
            // and ctx_ptr stays valid (boxed, not freed) until after
            // CFRunLoop::run() below returns.
            let tap = unsafe {
                CGEvent::tap_create(
                    CGEventTapLocation::SessionEventTap,
                    CGEventTapPlacement::HeadInsertEventTap,
                    CGEventTapOptions::ListenOnly,
                    mask,
                    Some(on_event),
                    ctx_ptr as *mut c_void,
                )
            };
            let Some(tap) = tap else {
                // SAFETY: nothing else has touched ctx_ptr; on_event was
                // never registered successfully, so it can never fire.
                unsafe { drop(Box::from_raw(ctx_ptr)) };
                // CGEventTapCreate returns NULL exactly when the OS refuses
                // the tap for lack of Input Monitoring / Accessibility
                // access — the same condition killswitch_darwin.m checks
                // for up front via AXIsProcessTrusted().
                let _ = ready_tx.send(Err(HotkeyError::PermissionDenied(
                    "no permission to watch the push-to-talk hotkey; grant Input Monitoring \
                     (or Accessibility) to Aether in System Settings"
                        .into(),
                )));
                return;
            };

            // SAFETY: ctx_ptr is only ever read from this thread (here, and
            // by on_event, which only runs while this thread pumps its run
            // loop below).
            unsafe { &*ctx_ptr }.tap.replace(Some(tap.clone()));

            let Some(source) = CFMachPort::new_run_loop_source(None, Some(&tap), 0) else {
                unsafe { drop(Box::from_raw(ctx_ptr)) };
                let _ = ready_tx.send(Err(HotkeyError::Failed(
                    "could not create a run loop source for the hotkey tap".into(),
                )));
                return;
            };
            let Some(run_loop) = CFRunLoop::current() else {
                unsafe { drop(Box::from_raw(ctx_ptr)) };
                let _ = ready_tx.send(Err(HotkeyError::Failed(
                    "no run loop available on the hotkey tap thread".into(),
                )));
                return;
            };

            run_loop.add_source(Some(&source), unsafe { kCFRunLoopCommonModes });
            CGEvent::tap_enable(&tap, true);

            let raw = RawRunLoop(CFRetained::as_ptr(&run_loop).as_ptr() as *mut c_void);
            if ready_tx.send(Ok(raw)).is_err() {
                // The caller gave up before we were ready (e.g. it hit an
                // error on another path) — nothing left to hand the tap to,
                // so tear down now instead of leaking a live system-wide tap.
                CGEvent::tap_enable(&tap, false);
                unsafe { drop(Box::from_raw(ctx_ptr)) };
                return;
            }

            // Its own run loop on its own thread: the waiting caller is
            // parked on rx.recv(), not pumping anything, mirroring
            // killswitch_darwin.m's tap_thread.
            CFRunLoop::run();

            // CFRunLoop::run() only returns after TapHandle::stop() calls
            // CFRunLoopStop, which happens only once the caller is done
            // reading rx — no further callback invocation can race this.
            CGEvent::tap_enable(&tap, false);
            unsafe { drop(Box::from_raw(ctx_ptr)) };
        })
        .map_err(|e| HotkeyError::Failed(format!("could not start the hotkey tap thread: {e}")))?;

    match ready_rx.recv() {
        Ok(Ok(raw)) => Ok((
            TapHandle {
                run_loop: raw,
                thread,
            },
            rx,
        )),
        Ok(Err(e)) => {
            let _ = thread.join();
            Err(e)
        }
        Err(_) => {
            let _ = thread.join();
            Err(HotkeyError::Failed(
                "the hotkey tap thread exited before it was ready".into(),
            ))
        }
    }
}

pub fn wait_for_press(chord: &Chord) -> Result<(), HotkeyError> {
    let (handle, rx) = spawn_tap(chord.clone())?;
    let result = loop {
        match rx.recv() {
            Ok(Signal::Pressed) => break Ok(()),
            Ok(Signal::Released) => continue,
            Err(_) => {
                break Err(HotkeyError::Failed(
                    "the hotkey tap stopped unexpectedly".into(),
                ))
            }
        }
    };
    handle.stop();
    result
}

pub fn wait_for_release(chord: &Chord, max_duration: Duration) -> Result<Duration, HotkeyError> {
    let start = Instant::now();
    let (handle, rx) = spawn_tap(chord.clone())?;

    // spawn_tap blocks until the tap is confirmed enabled, but that is still
    // strictly after wait_for_press already returned — a release landing in
    // that gap (thread join, thread spawn, CGEventTapCreate, run-loop-source
    // add) would otherwise never be seen, and the wait would run to
    // max_duration for what was actually a quick tap. Check the key's
    // current physical state once the tap is live; if it is already up,
    // report that immediately instead of waiting for an event that already
    // happened.
    if let Some(code) = keycode_for(&chord.key) {
        if !CGEventSource::key_state(CGEventSourceStateID::HIDSystemState, code as u16) {
            handle.stop();
            return Ok(start.elapsed());
        }
    }

    let result = loop {
        let remaining = max_duration.saturating_sub(start.elapsed());
        match rx.recv_timeout(remaining) {
            Ok(Signal::Released) => break Ok(start.elapsed()),
            Ok(Signal::Pressed) => continue,
            Err(mpsc::RecvTimeoutError::Timeout) => break Ok(start.elapsed()),
            Err(mpsc::RecvTimeoutError::Disconnected) => {
                break Err(HotkeyError::Failed(
                    "the hotkey tap stopped unexpectedly".into(),
                ))
            }
        }
    };
    handle.stop();
    result
}

#[cfg(test)]
mod tests {
    use super::*;

    fn chord(modifiers: u32, key: &str) -> Chord {
        Chord {
            modifiers,
            key: key.to_string(),
        }
    }

    #[test]
    fn press_requires_every_modifier_bit() {
        let c = chord(MOD_CMD | MOD_SHIFT, "v");
        let v_keycode = keycode_for("v").unwrap();
        assert!(matches(
            &c,
            v_keycode,
            CGEventFlags::MaskCommand | CGEventFlags::MaskShift
        ));
        // Regression: an exact-equality press match, not "at least these
        // bits set" — a stray extra modifier must not match either.
        assert!(!matches(
            &c,
            v_keycode,
            CGEventFlags::MaskCommand | CGEventFlags::MaskShift | CGEventFlags::MaskControl
        ));
    }

    #[test]
    fn press_fails_when_a_modifier_was_released_early() {
        // The exact scenario the release-edge fix exists for: by the time
        // this would be checked against the release event, Shift may
        // already be up. matches() (press-only) correctly still rejects it.
        let c = chord(MOD_CMD | MOD_SHIFT, "v");
        let v_keycode = keycode_for("v").unwrap();
        assert!(!matches(&c, v_keycode, CGEventFlags::MaskCommand));
    }

    #[test]
    fn release_edge_ignores_modifiers_by_construction() {
        // keycode_matches is what on_event uses for KeyUp — it never looks
        // at flags at all, so lifting cmd/shift a few ms before the letter
        // key (routine hand movement) cannot make the release edge miss.
        let c = chord(MOD_CMD | MOD_SHIFT, "v");
        assert!(keycode_matches(&c.key, keycode_for("v").unwrap()));
    }

    #[test]
    fn release_edge_still_rejects_the_wrong_key() {
        let c = chord(0, "v");
        assert!(!keycode_matches(&c.key, keycode_for("b").unwrap()));
    }

    #[test]
    fn unmapped_keys_have_no_keycode() {
        assert_eq!(keycode_for("f13"), None);
    }
}
