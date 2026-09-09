//! Live X11 exercise for the Linux hotkey fixes (session-reuse, the
//! explicit lock-modifier grab combinations, and detectable autorepeat).
//! Needs a real X server with the XTest extension (e.g. Xvfb) to fake key
//! events — `cargo test` alone never runs these, only
//! `cargo test -- --ignored` with DISPLAY pointed at one.
//!
//! Run manually, e.g. under Xvfb:
//!   Xvfb :99 -screen 0 1024x768x24 &
//!   DISPLAY=:99 cargo test -p aether-sys --test linux_hotkey_live -- --ignored --test-threads=1

#![cfg(target_os = "linux")]

use std::thread;
use std::time::{Duration, Instant};

use aether_sys::hotkey::{parse_chord, wait_for_press, wait_for_release};
use x11rb::connection::Connection;
use x11rb::protocol::xproto::{ConnectionExt as _, KEY_PRESS_EVENT, KEY_RELEASE_EVENT};
use x11rb::protocol::xtest::ConnectionExt as _;

const XK_CONTROL_L: u32 = 0xffe3;

fn keycode_for_keysym(conn: &impl Connection, keysym: u32) -> u8 {
    let setup = conn.setup();
    let min = setup.min_keycode;
    let count = setup.max_keycode.saturating_sub(min).saturating_add(1);
    let mapping = conn
        .get_keyboard_mapping(min, count)
        .expect("send GetKeyboardMapping")
        .reply()
        .expect("GetKeyboardMapping reply");
    let per = mapping.keysyms_per_keycode as usize;
    for (i, row) in mapping.keysyms.chunks(per).enumerate() {
        if row.contains(&keysym) {
            return min + i as u8;
        }
    }
    panic!("no keycode on this server maps to keysym {keysym:#x}");
}

fn fake_key(conn: &impl Connection, keycode: u8, press: bool) {
    let event_type = if press {
        KEY_PRESS_EVENT
    } else {
        KEY_RELEASE_EVENT
    };
    conn.xtest_fake_input(
        event_type,
        keycode,
        x11rb::CURRENT_TIME,
        x11rb::NONE,
        0,
        0,
        0,
    )
    .expect("send XTestFakeInput")
    .check()
    .expect("XTestFakeInput");
    conn.flush().expect("flush");
}

#[test]
#[ignore = "needs a live X server with XTest (e.g. Xvfb) — see module docs"]
fn press_hold_release_survives_one_autorepeat_interval() {
    let (conn, _screen) = x11rb::connect(None).expect("connect to X — set DISPLAY");
    let ctrl_keycode = keycode_for_keysym(&conn, XK_CONTROL_L);
    let v_keycode = keycode_for_keysym(&conn, b'v' as u32);

    let press_chord = parse_chord("ctrl+v").unwrap();
    let press_thread = thread::spawn(move || wait_for_press(&press_chord));

    // Give wait_for_press a moment to establish its grab, then hold well
    // past one autorepeat interval (X's default is ~500ms after an initial
    // ~660ms delay) — long enough to prove detectable autorepeat is
    // actually on, not just that the grab activated once.
    thread::sleep(Duration::from_millis(300));
    fake_key(&conn, ctrl_keycode, true);
    fake_key(&conn, v_keycode, true);

    let press_result = press_thread.join().expect("wait_for_press panicked");
    assert!(press_result.is_ok(), "wait_for_press: {press_result:?}");

    let hold_start = Instant::now();
    let release_chord = parse_chord("ctrl+v").unwrap();
    let release_thread =
        thread::spawn(move || wait_for_release(&release_chord, Duration::from_secs(5)));

    thread::sleep(Duration::from_millis(1500)); // > 2 autorepeat intervals
    fake_key(&conn, v_keycode, false);
    fake_key(&conn, ctrl_keycode, false);

    let elapsed = release_thread
        .join()
        .expect("wait_for_release panicked")
        .expect("wait_for_release returned an error");
    let actual_hold = hold_start.elapsed();

    // Bug (autorepeat truncation): elapsed would be ~500ms regardless of how
    // long the key was actually held. Bug (grab never activates / session
    // lost): elapsed would be the full 5s max_duration. Neither should be
    // within 300ms of the real ~1.5s hold.
    let diff = (elapsed.as_millis() as i64 - actual_hold.as_millis() as i64).abs();
    assert!(
        diff < 300,
        "elapsed {elapsed:?} should track the real hold ({actual_hold:?}, diff {diff}ms), \
         not truncate to one autorepeat interval (~500ms) or run to max_duration (5s)"
    );
}

#[test]
#[ignore = "needs a live X server with XTest (e.g. Xvfb) — see module docs"]
fn an_abandoned_press_does_not_brick_the_next_one() {
    let (conn, _screen) = x11rb::connect(None).expect("connect to X — set DISPLAY");
    let ctrl_keycode = keycode_for_keysym(&conn, XK_CONTROL_L);
    let v_keycode = keycode_for_keysym(&conn, b'v' as u32);

    // First cycle: press, then abandon — deliberately never call
    // wait_for_release, leaving the grab live in SESSION.
    let chord = parse_chord("ctrl+v").unwrap();
    let press_thread = thread::spawn(move || wait_for_press(&chord));
    thread::sleep(Duration::from_millis(300));
    fake_key(&conn, ctrl_keycode, true);
    fake_key(&conn, v_keycode, true);
    press_thread
        .join()
        .expect("first wait_for_press panicked")
        .expect("first wait_for_press should succeed");
    fake_key(&conn, v_keycode, false);
    fake_key(&conn, ctrl_keycode, false);

    // Second cycle: without the stale-session cleanup fix, this
    // wait_for_press's own grab_key would hit BadAccess against the still-
    // live grab from the abandoned session above, and fail every time
    // thereafter.
    let chord2 = parse_chord("ctrl+v").unwrap();
    let press_thread2 = thread::spawn(move || wait_for_press(&chord2));
    thread::sleep(Duration::from_millis(300));
    fake_key(&conn, ctrl_keycode, true);
    fake_key(&conn, v_keycode, true);
    let result2 = press_thread2
        .join()
        .expect("second wait_for_press panicked");
    fake_key(&conn, v_keycode, false);
    fake_key(&conn, ctrl_keycode, false);

    assert!(
        result2.is_ok(),
        "wait_for_press after an abandoned session should still succeed: {result2:?}"
    );
}

#[test]
#[ignore = "needs a live X server with XTest (e.g. Xvfb) — see module docs"]
fn a_bare_key_press_does_not_activate_a_modified_chords_grab() {
    // The ModMask::ANY regression this test guards against: with ANY, a
    // grab for "ctrl+v" would also intercept a bare "v" press (no
    // modifiers) system-wide for as long as wait_for_press is blocked —
    // voice's idle state, i.e. almost always. With the explicit
    // lock-combination grabs (all of which still require Control), a bare
    // "v" must not satisfy wait_for_press("ctrl+v") at all.
    let (conn, _screen) = x11rb::connect(None).expect("connect to X — set DISPLAY");
    let v_keycode = keycode_for_keysym(&conn, b'v' as u32);
    let ctrl_keycode = keycode_for_keysym(&conn, XK_CONTROL_L);

    let chord = parse_chord("ctrl+v").unwrap();
    let press_thread = thread::spawn(move || wait_for_press(&chord));
    thread::sleep(Duration::from_millis(300));

    // Bare "v", no Control held.
    fake_key(&conn, v_keycode, true);
    fake_key(&conn, v_keycode, false);
    thread::sleep(Duration::from_millis(300));
    assert!(
        !press_thread.is_finished(),
        "a bare 'v' with no modifiers must not satisfy a ctrl+v grab \
         (this is exactly what ModMask::ANY would have done wrong)"
    );

    // Now the real chord, to let the spawned thread exit cleanly instead of
    // leaking a grab past this test.
    fake_key(&conn, ctrl_keycode, true);
    fake_key(&conn, v_keycode, true);
    let result = press_thread.join().expect("wait_for_press panicked");
    fake_key(&conn, v_keycode, false);
    fake_key(&conn, ctrl_keycode, false);
    assert!(result.is_ok(), "wait_for_press: {result:?}");
}
