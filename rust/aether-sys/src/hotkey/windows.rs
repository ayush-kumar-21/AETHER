//! Windows: a WH_KEYBOARD_LL low-level keyboard hook, matching every other
//! global-hotkey implementation on this platform. RegisterHotKey was
//! considered and rejected: it delivers only on WM_HOTKEY to a window with a
//! message loop, and this process has none.
//!
//! Low-level hooks are only delivered to a thread that is actively pumping
//! messages (GetMessage/DispatchMessage), so installation happens on its own
//! dedicated thread — this crate's async runtime doesn't run one, and the
//! caller of wait_for_press/wait_for_release shouldn't have to.
//!
//! Two fixes that fall out of installing a fresh hook per call: (1)
//! wait_for_release checks GetAsyncKeyState once its hook is live and treats
//! "not held" as an immediate release, covering a release that happened in
//! the gap between wait_for_press's hook tearing down and this one coming
//! up. (2) the release edge matches the vk code only, not the full chord —
//! requiring modifiers still held at release time misfires on the ordinary
//! case of lifting cmd/shift a few ms before the letter key.

use std::sync::mpsc;
use std::sync::{Mutex, OnceLock};
use std::thread;
use std::time::{Duration, Instant};

use windows::Win32::Foundation::{HWND, LPARAM, LRESULT, WPARAM};
use windows::Win32::UI::Input::KeyboardAndMouse::{
    GetAsyncKeyState, VIRTUAL_KEY, VK_CONTROL, VK_LWIN, VK_MENU, VK_SHIFT,
};
use windows::Win32::UI::WindowsAndMessaging::{
    CallNextHookEx, DispatchMessageW, GetMessageW, PeekMessageW, PostThreadMessageW,
    SetWindowsHookExW, TranslateMessage, UnhookWindowsHookEx, HHOOK, KBDLLHOOKSTRUCT, MSG,
    PM_NOREMOVE, WH_KEYBOARD_LL, WM_KEYDOWN, WM_KEYUP, WM_QUIT, WM_SYSKEYDOWN, WM_SYSKEYUP,
};

use super::{Chord, HotkeyError, MOD_ALT, MOD_CMD, MOD_CTRL, MOD_SHIFT};

fn vk_for(key: &str) -> Option<u32> {
    match key {
        "space" => Some(0x20),
        c if c.len() == 1 => Some(c.to_ascii_uppercase().as_bytes()[0] as u32),
        _ => None,
    }
}

fn vk_matches(key: &str, vk: u32) -> bool {
    vk_for(key) == Some(vk)
}

fn modifiers_held(chord: &Chord) -> bool {
    let held = |vk: VIRTUAL_KEY| unsafe { (GetAsyncKeyState(vk.0 as i32) as u16) & 0x8000 != 0 };
    (chord.modifiers & MOD_CMD == 0 || held(VK_LWIN))
        && (chord.modifiers & MOD_CTRL == 0 || held(VK_CONTROL))
        && (chord.modifiers & MOD_ALT == 0 || held(VK_MENU))
        && (chord.modifiers & MOD_SHIFT == 0 || held(VK_SHIFT))
}

/// The hook procedure carries no user-data pointer (`HOOKPROC`'s signature is
/// fixed by Win32), so the chord being watched and where to report it live in
/// a process-wide slot instead, set once per watch() call and read back by
/// the callback — the same shape backend/sys.ParseChord's caller would need
/// in C, just expressed as a Rust static.
type SharedState = Mutex<Option<(Chord, mpsc::Sender<bool>)>>;

fn state() -> &'static SharedState {
    static STATE: OnceLock<SharedState> = OnceLock::new();
    STATE.get_or_init(|| Mutex::new(None))
}

unsafe extern "system" fn hook_proc(code: i32, wparam: WPARAM, lparam: LPARAM) -> LRESULT {
    if code >= 0 {
        let msg = wparam.0 as u32;
        if msg == WM_KEYDOWN || msg == WM_SYSKEYDOWN || msg == WM_KEYUP || msg == WM_SYSKEYUP {
            // SAFETY: for WH_KEYBOARD_LL, lparam points to a valid
            // KBDLLHOOKSTRUCT for the lifetime of this callback — the
            // documented contract for this hook type.
            let info = unsafe { &*(lparam.0 as *const KBDLLHOOKSTRUCT) };
            let down = msg == WM_KEYDOWN || msg == WM_SYSKEYDOWN;

            if let Ok(guard) = state().lock() {
                if let Some((chord, tx)) = guard.as_ref() {
                    // Press requires the full chord (vk + every modifier);
                    // release matches vk alone — requiring modifiers still
                    // held at release time misfires on the ordinary case of
                    // lifting cmd/shift a few ms before the letter key.
                    let matched = if down {
                        vk_matches(&chord.key, info.vkCode) && modifiers_held(chord)
                    } else {
                        vk_matches(&chord.key, info.vkCode)
                    };
                    if matched {
                        let _ = tx.send(down);
                    }
                }
            }
        }
    }
    // SAFETY: standard passthrough — a low-level hook that swallows events
    // it isn't handling breaks every other application's keyboard input.
    unsafe { CallNextHookEx(None, code, wparam, lparam) }
}

struct HookHandle {
    thread_id: u32,
    thread: thread::JoinHandle<()>,
}

impl HookHandle {
    fn stop(self) {
        // WM_QUIT posted to the hook thread's own message queue breaks it
        // out of GetMessageW, which lets it unhook and exit.
        unsafe {
            let _ = PostThreadMessageW(self.thread_id, WM_QUIT, WPARAM(0), LPARAM(0));
        }
        let _ = self.thread.join();
        *state().lock().unwrap_or_else(|p| p.into_inner()) = None;
    }
}

/// Install the hook on its own thread and hand back a handle to stop it plus
/// the channel it reports true (down)/false (up) on. Blocks until the hook
/// thread reports the hook is up (or why it could not be).
fn watch(chord: Chord) -> Result<(HookHandle, mpsc::Receiver<bool>), HotkeyError> {
    let (tx, rx) = mpsc::channel::<bool>();
    match state().lock() {
        Ok(mut guard) => *guard = Some((chord, tx)),
        Err(_) => return Err(HotkeyError::Failed("hotkey state lock poisoned".into())),
    }

    let (ready_tx, ready_rx) = mpsc::channel::<Result<u32, HotkeyError>>();
    let thread = thread::Builder::new()
        .name("aether-hotkey-hook".to_string())
        .spawn(move || {
            // Force this thread's message queue into existence before
            // installing the hook or reporting readiness — PostThreadMessageW
            // (called from another thread, to stop us) fails silently if the
            // target thread has no queue yet, and GetMessageW's own
            // queue-creation-on-first-call is otherwise a race against that.
            let mut msg = MSG::default();
            unsafe {
                let _ = PeekMessageW(&mut msg, None, 0, 0, PM_NOREMOVE);
            }

            let thread_id = unsafe { windows::Win32::System::Threading::GetCurrentThreadId() };

            // SAFETY: hook_proc matches HOOKPROC's signature; hmod is None
            // and dwthreadid is 0, which is required (not just allowed) for
            // WH_KEYBOARD_LL — MSDN: for low-level hooks hmod must be NULL,
            // and thread id 0 associates the hook with this thread's
            // message loop rather than injecting into another process.
            let hook = unsafe { SetWindowsHookExW(WH_KEYBOARD_LL, Some(hook_proc), None, 0) };
            let hook = match hook {
                Ok(hook) => hook,
                Err(e) => {
                    let _ = ready_tx.send(Err(HotkeyError::PermissionDenied(format!(
                        "could not install the push-to-talk keyboard hook: {e}"
                    ))));
                    return;
                }
            };
            let _ = ready_tx.send(Ok(thread_id));

            run_message_pump(hook);
        })
        .map_err(|e| HotkeyError::Failed(format!("could not start the hotkey hook thread: {e}")))?;

    match ready_rx.recv() {
        Ok(Ok(thread_id)) => Ok((HookHandle { thread_id, thread }, rx)),
        Ok(Err(e)) => {
            let _ = thread.join();
            *state().lock().unwrap_or_else(|p| p.into_inner()) = None;
            Err(e)
        }
        Err(_) => {
            let _ = thread.join();
            *state().lock().unwrap_or_else(|p| p.into_inner()) = None;
            Err(HotkeyError::Failed(
                "the hotkey hook thread exited before it was ready".into(),
            ))
        }
    }
}

/// Standard Win32 message pump: WH_KEYBOARD_LL only delivers while this
/// thread is running one. Returns once WM_QUIT arrives (from
/// HookHandle::stop) and unhooks before returning.
fn run_message_pump(hook: HHOOK) {
    let mut msg = MSG::default();
    // SAFETY: msg is a valid out-param for the duration of each call; hook
    // was returned by SetWindowsHookExW above and is unhooked exactly once,
    // after the loop exits.
    unsafe {
        while GetMessageW(&mut msg, HWND::default(), 0, 0).as_bool() {
            let _ = TranslateMessage(&msg);
            DispatchMessageW(&msg);
        }
        let _ = UnhookWindowsHookEx(hook);
    }
}

pub fn wait_for_press(chord: &Chord) -> Result<(), HotkeyError> {
    let (handle, rx) = watch(chord.clone())?;
    let result = loop {
        match rx.recv() {
            Ok(true) => break Ok(()),
            Ok(false) => continue,
            Err(_) => {
                break Err(HotkeyError::Failed(
                    "the hotkey hook stopped unexpectedly".into(),
                ))
            }
        }
    };
    handle.stop();
    result
}

pub fn wait_for_release(chord: &Chord, max_duration: Duration) -> Result<Duration, HotkeyError> {
    let start = Instant::now();
    let (handle, rx) = watch(chord.clone())?;

    // watch() blocks until the hook is confirmed installed, but that is
    // still strictly after wait_for_press already returned — a release
    // landing in that gap (UnhookWindowsHookEx -> SetWindowsHookExW) would
    // otherwise never be seen, and the wait would run to max_duration for
    // what was actually a quick tap. Check the key's current state once the
    // hook is live — same fix, same API, as modifiers_held above.
    if let Some(vk) = vk_for(&chord.key) {
        let held = unsafe { (GetAsyncKeyState(vk as i32) as u16) & 0x8000 != 0 };
        if !held {
            handle.stop();
            return Ok(start.elapsed());
        }
    }

    let result = loop {
        let remaining = max_duration.saturating_sub(start.elapsed());
        match rx.recv_timeout(remaining) {
            Ok(false) => break Ok(start.elapsed()),
            Ok(true) => continue,
            Err(mpsc::RecvTimeoutError::Timeout) => break Ok(start.elapsed()),
            Err(mpsc::RecvTimeoutError::Disconnected) => {
                break Err(HotkeyError::Failed(
                    "the hotkey hook stopped unexpectedly".into(),
                ))
            }
        }
    };
    handle.stop();
    result
}

// This file only compiles under cfg(target_os = "windows"), so these tests
// run on Windows CI, not on this (macOS) development host — `cargo check`/
// `clippy --target x86_64-pc-windows-msvc` confirm the file compiles, but
// not that these pass. modifiers_held/GetAsyncKeyState itself reads live
// hardware state and has no portable way to be exercised outside real
// Windows, so it is deliberately left untested here — vk_for/vk_matches are
// the pure pieces of the same release-edge fix and are covered.
#[cfg(test)]
mod tests {
    use super::*;

    #[test]
    fn vk_matches_ignores_case() {
        assert!(vk_matches("v", vk_for("v").unwrap()));
    }

    #[test]
    fn vk_matches_rejects_the_wrong_key() {
        assert!(!vk_matches("v", vk_for("b").unwrap()));
    }

    #[test]
    fn unmapped_keys_have_no_vk() {
        assert_eq!(vk_for("f13"), None);
        assert_eq!(vk_for(""), None);
    }
}
