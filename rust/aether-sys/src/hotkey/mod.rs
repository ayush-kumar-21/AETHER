//! Push-to-talk chord parsing and platform dispatch.
//!
//! The spec string is the same "cmd+shift+v" format backend/sys.ParseChord
//! already uses in Go — a chord configured once is legible on both sides with
//! no translation, the same way a folded name is.

use std::time::Duration;

#[cfg(target_os = "macos")]
mod darwin;
#[cfg(target_os = "linux")]
mod linux;
#[cfg(target_os = "windows")]
mod windows;

#[derive(Debug)]
pub enum HotkeyError {
    Unsupported(String),
    PermissionDenied(String),
    Failed(String),
}

pub const MOD_CMD: u32 = 1 << 0; // cmd/super/win/meta
pub const MOD_CTRL: u32 = 1 << 1;
pub const MOD_ALT: u32 = 1 << 2; // alt/option
pub const MOD_SHIFT: u32 = 1 << 3;

#[derive(Debug, Clone, PartialEq)]
pub struct Chord {
    pub modifiers: u32,
    pub key: String,
}

/// Parse "cmd+shift+v" into modifier flags and a bare key name.
pub fn parse_chord(spec: &str) -> Result<Chord, HotkeyError> {
    let raw = spec.trim().to_lowercase();
    // A literal "+" is a legal key: "cmd++" splits to ["cmd", "", ""], and
    // that trailing *pair* of empties is what a plus looks like after the
    // split. A single trailing empty is just a stray separator ("cmd+"), and
    // folding the two cases together would drop the modifier and press a
    // lone "+" instead. Mirrors backend/sys.ParseChord's exact handling.
    let mut parts: Vec<&str> = raw.split('+').collect();
    if parts.len() > 2 && parts[parts.len() - 1].is_empty() && parts[parts.len() - 2].is_empty() {
        parts.truncate(parts.len() - 2);
        parts.push("+");
    }

    let mut modifiers = 0u32;
    let mut key = String::new();
    for part in parts {
        let part = part.trim();
        if part.is_empty() {
            continue;
        }
        match part {
            "cmd" | "command" | "super" | "win" | "windows" | "meta" => modifiers |= MOD_CMD,
            "ctrl" | "control" => modifiers |= MOD_CTRL,
            "alt" | "option" | "opt" => modifiers |= MOD_ALT,
            "shift" => modifiers |= MOD_SHIFT,
            _ if key.is_empty() => key = part.to_string(),
            _ => {
                return Err(HotkeyError::Failed(format!(
                    "hotkey {spec:?} names two non-modifier keys ({key:?} and {part:?})"
                )))
            }
        }
    }
    if key.is_empty() {
        return Err(HotkeyError::Failed(format!(
            "hotkey {spec:?} has no key to press"
        )));
    }
    Ok(Chord { modifiers, key })
}

pub fn wait_for_press(chord: &Chord) -> Result<(), HotkeyError> {
    #[cfg(target_os = "macos")]
    return darwin::wait_for_press(chord);
    #[cfg(target_os = "windows")]
    return windows::wait_for_press(chord);
    #[cfg(target_os = "linux")]
    return linux::wait_for_press(chord);
}

pub fn wait_for_release(chord: &Chord, max_duration: Duration) -> Result<Duration, HotkeyError> {
    #[cfg(target_os = "macos")]
    return darwin::wait_for_release(chord, max_duration);
    #[cfg(target_os = "windows")]
    return windows::wait_for_release(chord, max_duration);
    #[cfg(target_os = "linux")]
    return linux::wait_for_release(chord, max_duration);
}

#[cfg(test)]
mod tests {
    use super::*;

    #[test]
    fn parses_modifiers_and_key() {
        let c = parse_chord("cmd+shift+v").unwrap();
        assert_eq!(c.modifiers, MOD_CMD | MOD_SHIFT);
        assert_eq!(c.key, "v");
    }

    #[test]
    fn is_case_and_whitespace_insensitive() {
        let c = parse_chord(" Ctrl + Shift + V ").unwrap();
        assert_eq!(c.modifiers, MOD_CTRL | MOD_SHIFT);
        assert_eq!(c.key, "v");
    }

    #[test]
    fn accepts_every_modifier_alias() {
        for spec in [
            "command+v",
            "super+v",
            "win+v",
            "windows+v",
            "meta+v",
            "control+v",
            "option+v",
            "opt+v",
        ] {
            assert!(parse_chord(spec).is_ok(), "{spec} should parse");
        }
    }

    #[test]
    fn rejects_two_bare_keys() {
        assert!(matches!(parse_chord("v+b"), Err(HotkeyError::Failed(_))));
    }

    #[test]
    fn rejects_no_key() {
        assert!(matches!(
            parse_chord("cmd+shift"),
            Err(HotkeyError::Failed(_))
        ));
    }

    #[test]
    fn a_literal_plus_key_is_legal() {
        // Mirrors backend/sys.ParseChord's own documented edge case: "cmd++"
        // splits to ["cmd", "", ""], and the trailing *pair* of empties is
        // what a literal plus looks like after the split.
        let c = parse_chord("cmd++").unwrap();
        assert_eq!(c.key, "+");
    }
}
