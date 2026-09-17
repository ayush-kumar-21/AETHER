//! Synthetic keyboard and mouse input.
//!
//! Ported from `backend/sys/input_darwin.m`, which Go reached through cgo.
//! Moving it here puts every OS actuation in the supervised sidecar, and
//! fails in the right direction: no sidecar means no synthetic input at all,
//! so an automation run cannot half-execute against a desktop somebody is
//! using. The kill switch deliberately stayed in Go — stopping a run must not
//! depend on the process doing the run being healthy.
//!
//! The surface here is exactly what `input_darwin.go` calls and nothing more.
//! There is deliberately no "glide to this point" composite: `dispatch.click`
//! checks the kill switch between every step of that animation, and a
//! movement this side could not interrupt is precisely what that code warns
//! about — the switch fires, the cursor keeps going, the button is pressed
//! anyway. Composites can move here once the kill switch does.
//!
//! Media keys also stay on the cgo path. They are NSSystemDefined events, not
//! keyboard events, and are unreachable through the CGEvent constructors
//! used below.
//!
//! Three details from the Objective-C are load-bearing and are kept verbatim
//! in spirit; changing any of them is a silent, hard-to-reproduce bug:
//!
//!   - events go to the HID tap, not to a target PID. A targeted post needs
//!     the frontmost process id, and does nothing at all when that guess is
//!     wrong;
//!   - text is typed as UTF-16 rather than as keycodes, because keycodes are
//!     layout-dependent — the key that types "a" on QWERTY types "q" on
//!     AZERTY, so a keycode typer writes gibberish on a French keyboard;
//!   - a click moves the cursor first. Pressing without moving lands the
//!     press wherever the pointer happened to be, which is the classic "it
//!     clicked the wrong thing" report.

/// Splits UTF-16 into event-sized chunks without ever cutting a surrogate
/// pair in half.
///
/// Gated to macOS because the CGEvent typer below is its only caller. Without
/// the gate it is dead code everywhere else, and CI builds the sidecar with
/// `-D warnings` on Linux and Windows too. Widen the cfg when a second
/// platform grows a Unicode typer.
///
/// Separated from the posting code so the rule can be tested: an emoji split
/// across two events arrives as two broken halves, and that is invisible
/// until someone types one into a real application.
#[cfg(target_os = "macos")]
fn utf16_chunks(text: &str, limit: usize) -> Vec<Vec<u16>> {
    let utf16: Vec<u16> = text.encode_utf16().collect();
    let mut out = Vec::new();
    let mut i = 0;
    while i < utf16.len() {
        let mut end = (i + limit).min(utf16.len());
        if end < utf16.len() && (0xD800..0xDC00).contains(&utf16[end - 1]) {
            end -= 1;
        }
        out.push(utf16[i..end].to_vec());
        i = end;
    }
    out
}

#[derive(Debug)]
pub enum InputError {
    /// The platform refused to build or post the event.
    Failed(String),
    /// Not implemented for this operating system yet.
    Unsupported,
}

impl std::fmt::Display for InputError {
    fn fmt(&self, f: &mut std::fmt::Formatter<'_>) -> std::fmt::Result {
        match self {
            InputError::Failed(why) => write!(f, "{why}"),
            InputError::Unsupported => {
                write!(f, "synthetic input is not supported on this platform")
            }
        }
    }
}

pub use platform::{
    click, cursor_position, has_accessibility, key_chord, move_cursor, scroll, type_text,
};

#[cfg(target_os = "macos")]
mod platform {
    use super::InputError;
    use objc2_core_graphics::{
        CGEvent, CGEventField, CGEventFlags, CGEventTapLocation, CGEventType, CGMouseButton,
    };

    /// The same path a real keyboard takes, so whatever is frontmost receives
    /// it — see the module comment on why this is not a targeted post.
    const TAP: CGEventTapLocation = CGEventTapLocation::HIDEventTap;

    /// UTF-16 units per event. The Objective-C used the same bound; what
    /// matters is not the number but that a chunk never splits a surrogate
    /// pair, or an emoji arrives as two broken halves.
    const CHUNK: usize = 128;

    fn post(event: &CGEvent) {
        CGEvent::post(TAP, Some(event));
    }

    pub fn type_text(text: &str) -> Result<(), InputError> {
        for chunk in super::utf16_chunks(text, CHUNK) {
            let chunk = chunk.as_slice();
            for pressed in [true, false] {
                let event = CGEvent::new_keyboard_event(None, 0, pressed).ok_or_else(|| {
                    InputError::Failed("could not create a keyboard event".into())
                })?;
                unsafe {
                    CGEvent::keyboard_set_unicode_string(
                        Some(&event),
                        chunk.len() as u64,
                        chunk.as_ptr(),
                    )
                };
                post(&event);
            }
        }
        Ok(())
    }

    pub fn key_chord(keycode: u16, flags: u64) -> Result<(), InputError> {
        for pressed in [true, false] {
            let event = CGEvent::new_keyboard_event(None, keycode, pressed)
                .ok_or_else(|| InputError::Failed("could not create a keyboard event".into()))?;
            CGEvent::set_flags(Some(&event), CGEventFlags(flags));
            post(&event);
        }
        Ok(())
    }

    pub fn click(x: f64, y: f64, button: i32, count: i32) -> Result<(), InputError> {
        let right = button == 1;
        let (btn, down_type, up_type) = if right {
            (
                CGMouseButton::Right,
                CGEventType::RightMouseDown,
                CGEventType::RightMouseUp,
            )
        } else {
            (
                CGMouseButton::Left,
                CGEventType::LeftMouseDown,
                CGEventType::LeftMouseUp,
            )
        };
        let at = objc2_core_foundation::CGPoint { x, y };

        // Move first — see the module comment.
        if let Some(moved) = CGEvent::new_mouse_event(None, CGEventType::MouseMoved, at, btn) {
            post(&moved);
        }

        for i in 1..=count.max(1) {
            let down = CGEvent::new_mouse_event(None, down_type, at, btn)
                .ok_or_else(|| InputError::Failed("could not create a mouse event".into()))?;
            let up = CGEvent::new_mouse_event(None, up_type, at, btn)
                .ok_or_else(|| InputError::Failed("could not create a mouse event".into()))?;
            // The click count is what makes two clicks a double-click rather
            // than two separate clicks.
            CGEvent::set_integer_value_field(
                Some(&down),
                CGEventField::MouseEventClickState,
                i64::from(i),
            );
            CGEvent::set_integer_value_field(
                Some(&up),
                CGEventField::MouseEventClickState,
                i64::from(i),
            );
            post(&down);
            post(&up);
        }
        Ok(())
    }

    pub fn scroll(dx: i32, dy: i32) -> Result<(), InputError> {
        let event = CGEvent::new_scroll_wheel_event2(
            None,
            objc2_core_graphics::CGScrollEventUnit::Pixel,
            2,
            dy,
            dx,
            0,
        )
        .ok_or_else(|| InputError::Failed("could not create a scroll event".into()))?;
        post(&event);
        Ok(())
    }

    pub fn move_cursor(x: f64, y: f64) -> Result<(), InputError> {
        let at = objc2_core_foundation::CGPoint { x, y };
        let event =
            CGEvent::new_mouse_event(None, CGEventType::MouseMoved, at, CGMouseButton::Left)
                .ok_or_else(|| InputError::Failed("could not create a mouse event".into()))?;
        post(&event);
        Ok(())
    }

    pub fn cursor_position() -> Result<(f64, f64), InputError> {
        let event = CGEvent::new(None)
            .ok_or_else(|| InputError::Failed("could not read the cursor position".into()))?;
        let at = CGEvent::location(Some(&event));
        Ok((at.x, at.y))
    }

    // Whether this process may post events at all.
    //
    // Without Accessibility permission every call above is silently
    // discarded: no error, no exception, the automation simply does nothing.
    //
    // NOTE: the permission is granted per *process*, and this is the sidecar,
    // not the app the user launched. Moving input here therefore moves which
    // binary has to appear in System Settings > Privacy & Security >
    // Accessibility. That is a deployment decision, not a code one, which is
    // why the cgo path is still what Go calls until it is made — see
    // backend/sys/input_darwin.go.
    pub fn has_accessibility(_prompt: bool) -> Result<bool, InputError> {
        // The prompting variant needs a CFDictionary carrying
        // kAXTrustedCheckOptionPrompt. Passing no options is defined to be
        // the non-prompting check, and prompting stays with the host process
        // for as long as the host process is the one that holds the grant.
        extern "C" {
            fn AXIsProcessTrusted() -> bool;
        }
        Ok(unsafe { AXIsProcessTrusted() })
    }
}

#[cfg(not(target_os = "macos"))]
mod platform {
    use super::InputError;

    pub fn type_text(_: &str) -> Result<(), InputError> {
        Err(InputError::Unsupported)
    }
    pub fn key_chord(_: u16, _: u64) -> Result<(), InputError> {
        Err(InputError::Unsupported)
    }
    pub fn click(_: f64, _: f64, _: i32, _: i32) -> Result<(), InputError> {
        Err(InputError::Unsupported)
    }
    pub fn scroll(_: i32, _: i32) -> Result<(), InputError> {
        Err(InputError::Unsupported)
    }
    pub fn move_cursor(_: f64, _: f64) -> Result<(), InputError> {
        Err(InputError::Unsupported)
    }
    pub fn cursor_position() -> Result<(f64, f64), InputError> {
        Err(InputError::Unsupported)
    }
    pub fn has_accessibility(_: bool) -> Result<bool, InputError> {
        Ok(false)
    }
}

#[cfg(all(test, target_os = "macos"))]
mod tests {
    use super::utf16_chunks;

    #[test]
    fn a_surrogate_pair_is_never_split_across_events() {
        // An emoji is two UTF-16 units. Cut between them and the application
        // receives two replacement characters instead of the emoji — silently,
        // and only when the text happens to straddle a chunk boundary.
        let text = format!("{}{}", "a".repeat(127), "😀");
        let chunks = utf16_chunks(&text, 128);

        assert_eq!(
            chunks.len(),
            2,
            "expected the pair to move to the next chunk"
        );
        assert_eq!(
            chunks[0].len(),
            127,
            "the high surrogate should have been pushed on"
        );
        assert_eq!(chunks[1].len(), 2, "the pair should arrive whole");
        assert_eq!(String::from_utf16(&chunks[1]).unwrap(), "😀");
    }

    #[test]
    fn chunks_rejoin_into_the_original_text() {
        for text in ["", "hello", "héllo wörld", "😀😀😀", &"x".repeat(1000)] {
            let joined: Vec<u16> = utf16_chunks(text, 8).concat();
            assert_eq!(String::from_utf16(&joined).unwrap(), text);
        }
    }
}
