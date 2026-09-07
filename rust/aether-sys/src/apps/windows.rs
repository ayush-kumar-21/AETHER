//! Windows: `.lnk` Start Menu shortcuts, launched via `ShellExecuteW`.

use std::path::PathBuf;

use super::{Index, LaunchError, Platform};

/// The display name of a Start Menu shortcut, or None when it is not one.
pub fn display_name(path: &str) -> Option<String> {
    let file = std::path::Path::new(path).file_name()?.to_str()?;
    file.strip_suffix(".lnk").map(str::to_string)
}

/// Start Menu folders are full of entries that are not the application.
///
/// Launching "Uninstall Firefox" when the user asked for Firefox is the worst
/// misfire available here, so these are excluded from the index outright.
pub fn is_noise(name: &str) -> bool {
    const MARKERS: [&str; 6] = [
        "uninstall",
        "safe mode",
        "readme",
        "release notes",
        "documentation",
        "website",
    ];
    let lowered = name.to_lowercase();
    MARKERS.iter().any(|marker| lowered.contains(marker))
}

/// Per-user and all-users Start Menu Programs directories.
fn start_menu_dirs() -> Vec<PathBuf> {
    let mut dirs = Vec::new();
    if let Ok(appdata) = std::env::var("APPDATA") {
        dirs.push(PathBuf::from(appdata).join(r"Microsoft\Windows\Start Menu\Programs"));
    }
    if let Ok(programdata) = std::env::var("PROGRAMDATA") {
        dirs.push(PathBuf::from(programdata).join(r"Microsoft\Windows\Start Menu\Programs"));
    }
    dirs
}

fn walk_lnk(dir: &std::path::Path, out: &mut Vec<PathBuf>) {
    let Ok(entries) = std::fs::read_dir(dir) else {
        return;
    };
    let mut entries: Vec<_> = entries.filter_map(|e| e.ok()).collect();
    entries.sort_by_key(|e| e.file_name());
    for entry in entries {
        let path = entry.path();
        if path.is_dir() {
            walk_lnk(&path, out);
        } else if path
            .extension()
            .and_then(|e| e.to_str())
            .map(|e| e.eq_ignore_ascii_case("lnk"))
            .unwrap_or(false)
        {
            out.push(path);
        }
    }
}

pub struct Windows;

impl Platform for Windows {
    fn installed(&self) -> Index {
        let mut index = Index::default();
        for dir in start_menu_dirs() {
            let mut lnks = Vec::new();
            walk_lnk(&dir, &mut lnks);
            for path in lnks {
                let Some(path_str) = path.to_str() else {
                    continue;
                };
                let Some(name) = display_name(path_str) else {
                    continue;
                };
                if is_noise(&name) {
                    continue;
                }
                index.insert(&name, path_str);
            }
        }
        index
    }

    fn launch(&self, launch_path: &str, _display_name: &str) -> Result<(), LaunchError> {
        use std::os::windows::ffi::OsStrExt;
        use windows::core::PCWSTR;
        use windows::Win32::UI::Shell::ShellExecuteW;
        use windows::Win32::UI::WindowsAndMessaging::SW_SHOWNORMAL;

        let wide: Vec<u16> = std::ffi::OsStr::new(launch_path)
            .encode_wide()
            .chain(std::iter::once(0))
            .collect();
        let result = unsafe {
            ShellExecuteW(
                None,
                PCWSTR::null(),
                PCWSTR(wide.as_ptr()),
                PCWSTR::null(),
                PCWSTR::null(),
                SW_SHOWNORMAL,
            )
        };
        // ShellExecuteW returns a value > 32 on success (a pseudo-HINSTANCE).
        if result.0 as usize > 32 {
            Ok(())
        } else {
            Err(LaunchError::Failed(format!(
                "ShellExecuteW failed to launch {launch_path}"
            )))
        }
    }

    fn open_url(&self, url: &str, browser_launch_path: Option<&str>) -> Result<(), LaunchError> {
        match browser_launch_path {
            Some(browser) => self
                .launch(browser, browser)
                .and_then(|_| self.launch(url, url)),
            None => self.launch(url, url),
        }
    }

    fn frontmost(&self) -> Result<Option<String>, LaunchError> {
        use windows::Win32::Foundation::HWND;
        use windows::Win32::System::ProcessStatus::K32GetModuleBaseNameW;
        use windows::Win32::System::Threading::{
            OpenProcess, PROCESS_QUERY_INFORMATION, PROCESS_VM_READ,
        };
        use windows::Win32::UI::WindowsAndMessaging::{
            GetForegroundWindow, GetWindowThreadProcessId,
        };

        let hwnd: HWND = unsafe { GetForegroundWindow() };
        if hwnd.0.is_null() {
            return Ok(None);
        }
        let mut pid: u32 = 0;
        unsafe { GetWindowThreadProcessId(hwnd, Some(&mut pid)) };
        if pid == 0 {
            return Ok(None);
        }
        let handle =
            unsafe { OpenProcess(PROCESS_QUERY_INFORMATION | PROCESS_VM_READ, false, pid) }
                .map_err(|e| LaunchError::Failed(e.to_string()))?;
        let mut buf = [0u16; 260];
        let len = unsafe { K32GetModuleBaseNameW(handle, None, &mut buf) };
        if len == 0 {
            return Ok(None);
        }
        let name = String::from_utf16_lossy(&buf[..len as usize]);
        Ok(Some(name.trim_end_matches(".exe").to_string()))
    }
}

#[cfg(test)]
mod tests {
    use super::*;

    #[test]
    fn strips_the_shortcut_suffix() {
        assert_eq!(
            display_name("C:\\ProgramData\\...\\Firefox.lnk"),
            Some("Firefox".to_string())
        );
    }

    #[test]
    fn a_non_shortcut_is_not_an_app() {
        assert_eq!(display_name("C:\\ProgramData\\...\\readme.txt"), None);
    }

    #[test]
    fn uninstall_entries_are_skipped() {
        // Start Menu folders are full of these, and launching one is the worst
        // possible misfire.
        assert!(is_noise("Uninstall Firefox"));
        assert!(is_noise("Firefox (Safe Mode)"));
        assert!(!is_noise("Firefox"));
    }
}
