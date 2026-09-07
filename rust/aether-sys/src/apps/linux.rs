//! Linux: XDG `.desktop` entries, launched via `gio launch` or the parsed Exec.
//!
//! Frontmost is read from `_NET_ACTIVE_WINDOW` over X11. Under Wayland,
//! compositors do not expose the active window to ordinary clients, so
//! frontmost reports Unsupported rather than "nothing is in front" — the
//! caller cannot tell that apart from a real answer.

use std::process::Command;

use super::{Index, LaunchError, Platform};

pub struct DesktopEntry {
    pub name: String,
    pub exec: String,
}

/// Parse a .desktop file, or None when it is not a launchable application.
///
/// Only the `[Desktop Entry]` group is read. Localised keys are skipped
/// deliberately: the index is matched against what the user types, and the
/// deterministic key is the untranslated Name.
pub fn parse_desktop(contents: &str) -> Option<DesktopEntry> {
    let mut name = None;
    let mut exec = None;
    let mut kind = None;
    let mut in_entry = false;

    for line in contents.lines() {
        let line = line.trim();
        if line.starts_with('[') {
            in_entry = line == "[Desktop Entry]";
            continue;
        }
        if !in_entry || line.starts_with('#') {
            continue;
        }
        let Some((key, value)) = line.split_once('=') else {
            continue;
        };
        match key.trim() {
            "Type" => kind = Some(value.trim().to_string()),
            "Name" => name = Some(value.trim().to_string()),
            "Exec" => exec = Some(value.trim().to_string()),
            // A hidden entry is one the desktop itself will not show; launching
            // it is a misfire, not a feature.
            "Hidden" | "NoDisplay" if value.trim() == "true" => return None,
            _ => {}
        }
    }

    if kind.as_deref() != Some("Application") {
        return None;
    }
    let exec = strip_field_codes(&exec?);
    if exec.is_empty() {
        return None;
    }
    Some(DesktopEntry { name: name?, exec })
}

/// Drop the %u/%F/%i/%c placeholders and keep the program itself.
///
/// Passed through literally these become arguments the application does not
/// understand, which is a launch that appears to work and then does nothing.
fn strip_field_codes(exec: &str) -> String {
    exec.split_whitespace()
        .take_while(|token| !token.starts_with('%'))
        .collect::<Vec<_>>()
        .join(" ")
}

/// XDG data directories to scan for `applications/*.desktop`, in priority
/// order: the user's own data dir first, then XDG_DATA_DIRS, then the
/// conventional system fallback.
fn xdg_data_dirs() -> Vec<String> {
    let mut dirs = Vec::new();
    if let Ok(home) = std::env::var("HOME") {
        dirs.push(format!("{home}/.local/share"));
    }
    match std::env::var("XDG_DATA_DIRS") {
        Ok(v) if !v.is_empty() => dirs.extend(v.split(':').map(str::to_string)),
        _ => dirs.extend(["/usr/local/share".to_string(), "/usr/share".to_string()]),
    }
    dirs
}

fn is_wayland() -> bool {
    std::env::var("WAYLAND_DISPLAY").is_ok()
}

pub struct Linux;

impl Linux {
    pub fn new() -> Self {
        Linux
    }
}

impl Platform for Linux {
    fn installed(&self) -> Index {
        let mut index = Index::default();
        for dir in xdg_data_dirs() {
            let apps_dir = format!("{dir}/applications");
            let Ok(entries) = std::fs::read_dir(&apps_dir) else {
                continue;
            };
            let mut names: Vec<_> = entries.filter_map(|e| e.ok()).collect();
            names.sort_by_key(|e| e.file_name());
            for entry in names {
                let path = entry.path();
                if path.extension().and_then(|e| e.to_str()) != Some("desktop") {
                    continue;
                }
                let Ok(contents) = std::fs::read_to_string(&path) else {
                    continue;
                };
                if let Some(parsed) = parse_desktop(&contents) {
                    // launch_path carries the .desktop id, since Go treats it as an
                    // opaque handle and hands it back untouched.
                    let id = path
                        .file_stem()
                        .and_then(|s| s.to_str())
                        .unwrap_or(&parsed.name)
                        .to_string();
                    index.insert(&parsed.name, &id);
                }
            }
        }
        index
    }

    fn launch(&self, launch_path: &str, _display_name: &str) -> Result<(), LaunchError> {
        let desktop_id = if launch_path.ends_with(".desktop") {
            launch_path.to_string()
        } else {
            format!("{launch_path}.desktop")
        };
        // `gio launch` resolves a .desktop id the same way the shell does;
        // fall back to spawning Exec directly when gio is unavailable.
        let via_gio = Command::new("gio").arg("launch").arg(&desktop_id).status();
        if matches!(via_gio, Ok(status) if status.success()) {
            return Ok(());
        }

        for dir in xdg_data_dirs() {
            let path = std::path::Path::new(&dir)
                .join("applications")
                .join(&desktop_id);
            let Ok(contents) = std::fs::read_to_string(&path) else {
                continue;
            };
            let Some(parsed) = parse_desktop(&contents) else {
                continue;
            };
            let mut parts = parsed.exec.split_whitespace();
            let Some(program) = parts.next() else {
                continue;
            };
            return Command::new(program)
                .args(parts)
                .spawn()
                .map(|_| ())
                .map_err(|e| LaunchError::Failed(e.to_string()));
        }
        Err(LaunchError::NotFound(format!(
            "no application at {launch_path}"
        )))
    }

    fn open_url(&self, url: &str, browser_launch_path: Option<&str>) -> Result<(), LaunchError> {
        let result = if let Some(browser) = browser_launch_path {
            self.launch(browser, browser).and_then(|_| {
                Command::new("xdg-open")
                    .arg(url)
                    .status()
                    .map(|_| ())
                    .map_err(|e| LaunchError::Failed(e.to_string()))
            })
        } else {
            Command::new("xdg-open")
                .arg(url)
                .status()
                .map(|_| ())
                .map_err(|e| LaunchError::Failed(e.to_string()))
        };
        result
    }

    fn frontmost(&self) -> Result<Option<String>, LaunchError> {
        if is_wayland() {
            // Try an X11 connection anyway (XWayland, or a nested session);
            // only give up once that also fails.
            if x11rb::connect(None).is_err() {
                return Err(LaunchError::Unsupported(
                    "the active window is not readable under Wayland".to_string(),
                ));
            }
        }
        active_window_via_x11().map_err(|e| LaunchError::Failed(e.to_string()))
    }
}

fn active_window_via_x11() -> Result<Option<String>, String> {
    use x11rb::connection::Connection;
    use x11rb::protocol::xproto::{AtomEnum, ConnectionExt};

    let (conn, screen_num) = x11rb::connect(None).map_err(|e| e.to_string())?;
    let root = conn.setup().roots[screen_num].root;

    let active_atom = conn
        .intern_atom(false, b"_NET_ACTIVE_WINDOW")
        .map_err(|e| e.to_string())?
        .reply()
        .map_err(|e| e.to_string())?
        .atom;
    let reply = conn
        .get_property(false, root, active_atom, AtomEnum::WINDOW, 0, 1)
        .map_err(|e| e.to_string())?
        .reply()
        .map_err(|e| e.to_string())?;
    let Some(window) = reply.value32().and_then(|mut v| v.next()) else {
        return Ok(None);
    };
    if window == 0 {
        return Ok(None);
    }

    let name_atom = conn
        .intern_atom(false, b"_NET_WM_NAME")
        .map_err(|e| e.to_string())?
        .reply()
        .map_err(|e| e.to_string())?
        .atom;
    let utf8_atom = conn
        .intern_atom(false, b"UTF8_STRING")
        .map_err(|e| e.to_string())?
        .reply()
        .map_err(|e| e.to_string())?
        .atom;
    let name_reply = conn
        .get_property(false, window, name_atom, utf8_atom, 0, u32::MAX)
        .map_err(|e| e.to_string())?
        .reply()
        .map_err(|e| e.to_string())?;
    let name = String::from_utf8_lossy(&name_reply.value).into_owned();
    if name.is_empty() {
        Ok(None)
    } else {
        Ok(Some(name))
    }
}

#[cfg(test)]
mod tests {
    use super::*;

    #[test]
    fn reads_name_and_exec_from_a_desktop_entry() {
        let entry = "[Desktop Entry]\nType=Application\nName=Firefox\nExec=firefox %u\n";
        let parsed = parse_desktop(entry).expect("parse");
        assert_eq!(parsed.name, "Firefox");
        assert_eq!(parsed.exec, "firefox");
    }

    #[test]
    fn field_codes_are_stripped_from_exec() {
        // %u, %F and friends are placeholders the launcher substitutes. Passed
        // through literally they become arguments the application does not
        // understand.
        let entry = "[Desktop Entry]\nType=Application\nName=GIMP\nExec=gimp-2.10 %U %i %c\n";
        assert_eq!(parse_desktop(entry).expect("parse").exec, "gimp-2.10");
    }

    #[test]
    fn hidden_and_nodisplay_entries_are_skipped() {
        for entry in [
            "[Desktop Entry]\nType=Application\nName=X\nExec=x\nHidden=true\n",
            "[Desktop Entry]\nType=Application\nName=X\nExec=x\nNoDisplay=true\n",
        ] {
            assert!(parse_desktop(entry).is_none(), "{entry}");
        }
    }

    #[test]
    fn non_application_types_are_skipped() {
        let entry = "[Desktop Entry]\nType=Directory\nName=Games\n";
        assert!(parse_desktop(entry).is_none());
    }

    #[test]
    fn a_localised_name_does_not_override_the_plain_one() {
        // Name[de] must not win: the index is matched against what the user
        // types, and the deterministic key is the untranslated name.
        let entry =
            "[Desktop Entry]\nType=Application\nName=Files\nName[de]=Dateien\nExec=nautilus\n";
        assert_eq!(parse_desktop(entry).expect("parse").name, "Files");
    }

    #[test]
    fn an_entry_without_exec_is_not_launchable() {
        let entry = "[Desktop Entry]\nType=Application\nName=Broken\n";
        assert!(parse_desktop(entry).is_none());
    }
}
