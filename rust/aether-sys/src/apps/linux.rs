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
            // The spawned app inherits our stdout/stderr otherwise, and our
            // stdout is a pipe Go stops reading from after the sidecar's
            // "ready" line — anything the app writes past the pipe buffer
            // then blocks it forever. Null both, and don't wait on the
            // child: this is a launch-and-forget, and Command::spawn already
            // leaves it unreaped (a zombie) unless something calls wait().
            return Command::new(program)
                .args(parts)
                .stdin(std::process::Stdio::null())
                .stdout(std::process::Stdio::null())
                .stderr(std::process::Stdio::null())
                .spawn()
                .map(|mut child| {
                    std::thread::spawn(move || {
                        let _ = child.wait();
                    });
                })
                .map_err(|e| LaunchError::Failed(e.to_string()));
        }
        Err(LaunchError::NotFound(format!(
            "no application at {launch_path}"
        )))
    }

    fn open_url(&self, url: &str, browser_launch_path: Option<&str>) -> Result<(), LaunchError> {
        // xdg-open always hands off to the *default* browser, ignoring any
        // browser just launched — so a named browser is never routed through
        // it. Instead, pass the URL straight to that browser: `gio launch`
        // accepts trailing arguments as files/URIs to open in the app, which
        // is exactly what's wanted here.
        let Some(browser) = browser_launch_path else {
            return Command::new("xdg-open")
                .arg(url)
                .status()
                .map(|_| ())
                .map_err(|e| LaunchError::Failed(e.to_string()));
        };

        let desktop_id = if browser.ends_with(".desktop") {
            browser.to_string()
        } else {
            format!("{browser}.desktop")
        };
        let via_gio = Command::new("gio")
            .arg("launch")
            .arg(&desktop_id)
            .arg(url)
            .status();
        if matches!(via_gio, Ok(status) if status.success()) {
            return Ok(());
        }

        // gio unavailable: fall back to the browser's own Exec line with the
        // URL as an argument, same as most browsers accept from the shell.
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
                .arg(url)
                .stdin(std::process::Stdio::null())
                .stdout(std::process::Stdio::null())
                .stderr(std::process::Stdio::null())
                .spawn()
                .map(|mut child| {
                    std::thread::spawn(move || {
                        let _ = child.wait();
                    });
                })
                .map_err(|e| LaunchError::Failed(e.to_string()));
        }
        Err(LaunchError::NotFound(format!(
            "no application at {browser}"
        )))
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

    // WM_CLASS, not _NET_WM_NAME: the latter is the window *title* (a
    // browser's active tab, say), which is not the application. WM_CLASS's
    // second (class) string is the application identity, the same thing
    // macOS's localizedName and Windows' owning-process name mean.
    if let Some(class) = wm_class(&conn, window)? {
        return Ok(Some(class));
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

/// The class string of WM_CLASS, or None when the window has none.
///
/// WM_CLASS is `instance\0class\0` as a STRING property. The class (second
/// part) is what identifies the application; the instance is often just the
/// lowercased binary name.
fn wm_class(
    conn: &impl x11rb::connection::Connection,
    window: u32,
) -> Result<Option<String>, String> {
    use x11rb::protocol::xproto::{AtomEnum, ConnectionExt};

    let class_atom = conn
        .intern_atom(false, b"WM_CLASS")
        .map_err(|e| e.to_string())?
        .reply()
        .map_err(|e| e.to_string())?
        .atom;
    let reply = conn
        .get_property(false, window, class_atom, AtomEnum::STRING, 0, u32::MAX)
        .map_err(|e| e.to_string())?
        .reply()
        .map_err(|e| e.to_string())?;
    let raw = String::from_utf8_lossy(&reply.value).into_owned();
    Ok(parse_wm_class(&raw))
}

/// Pulls the class (second NUL-separated field) out of a raw WM_CLASS
/// property value, falling back to the instance name if the class is
/// somehow absent, split out so it's testable without an X11 connection.
fn parse_wm_class(raw: &str) -> Option<String> {
    let parts: Vec<&str> = raw.split('\0').filter(|s| !s.is_empty()).collect();
    parts.get(1).or(parts.first()).map(|s| s.to_string())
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

    #[test]
    fn wm_class_reads_the_application_not_the_window_title() {
        // Regression: _NET_WM_NAME is the window title (e.g. a browser tab's
        // page title), which is not the application identity. WM_CLASS's
        // class field (the second of the two NUL-separated strings) is.
        assert_eq!(
            parse_wm_class("firefox\0Firefox\0"),
            Some("Firefox".to_string())
        );
    }

    #[test]
    fn wm_class_falls_back_to_the_instance_if_class_is_missing() {
        assert_eq!(
            parse_wm_class("onlyinstance\0"),
            Some("onlyinstance".to_string())
        );
    }

    #[test]
    fn wm_class_is_none_when_empty() {
        assert_eq!(parse_wm_class(""), None);
    }
}
