//! macOS: glob `.app` bundles, launch and query frontmost via NSWorkspace.

use objc2_app_kit::NSWorkspace;
use objc2_foundation::{NSString, NSURL};

use super::{Index, LaunchError, Platform};

/// Matches Go's old appDirs (git show 6c0ebb8:backend/sys/apps.go), in the
/// same order, so first-writer-wins produces the same winner Go produced
/// before this port. Finder lives only in /System/Library/CoreServices, so
/// dropping it is not a smaller list, it's a launch that no longer works.
/// `$HOME/Applications` is appended last: Go's original list never had it,
/// but there is no reason to drop a per-user directory either.
fn app_dirs() -> Vec<String> {
    let mut dirs = vec![
        "/Applications".to_string(),
        "/Applications/Utilities".to_string(),
        "/System/Applications".to_string(),
        "/System/Applications/Utilities".to_string(),
        "/System/Library/CoreServices".to_string(),
    ];
    if let Ok(home) = std::env::var("HOME") {
        dirs.push(format!("{home}/Applications"));
    }
    dirs
}

/// The display name of an .app bundle path, or None when it is not one.
pub fn display_name(path: &str) -> Option<String> {
    let file = std::path::Path::new(path).file_name()?.to_str()?;
    // strip_suffix rather than splitting on '.', so "Node.js.app" keeps its dot.
    file.strip_suffix(".app").map(str::to_string)
}

pub struct Darwin;

impl Platform for Darwin {
    fn installed(&self) -> Index {
        let mut index = Index::default();
        for dir in app_dirs() {
            let Ok(entries) = std::fs::read_dir(&dir) else {
                continue;
            };
            let mut names: Vec<_> = entries.filter_map(|e| e.ok()).collect();
            names.sort_by_key(|e| e.file_name());
            for entry in names {
                let path = entry.path();
                let Some(path_str) = path.to_str() else {
                    continue;
                };
                if let Some(name) = display_name(path_str) {
                    index.insert(&name, path_str);
                }
            }
        }
        index
    }

    fn launch(&self, launch_path: &str, _display_name: &str) -> Result<(), LaunchError> {
        // A file:// URL to the bundle, opened the same way Finder would.
        // NSWorkspace's synchronous openURL: is deprecated but still the
        // simplest API that does not require an async completion handler or
        // main-thread ceremony, and Go's current implementation shells out to
        // `open` which goes through the exact same code path.
        let url = unsafe { NSURL::fileURLWithPath(&NSString::from_str(launch_path)) };
        let workspace = unsafe { NSWorkspace::sharedWorkspace() };
        if unsafe { workspace.openURL(&url) } {
            Ok(())
        } else {
            Err(LaunchError::Failed(format!(
                "failed to launch {launch_path}"
            )))
        }
    }

    fn open_url(&self, url: &str, browser_launch_path: Option<&str>) -> Result<(), LaunchError> {
        let Some(ns_url) = (unsafe { NSURL::URLWithString(&NSString::from_str(url)) }) else {
            return Err(LaunchError::Failed(format!("invalid URL: {url}")));
        };
        let workspace = unsafe { NSWorkspace::sharedWorkspace() };
        let opened = match browser_launch_path {
            // A specific browser was requested: launch it directly on the URL
            // via the browser's own bundle, same as `open -a <browser> <url>`.
            Some(browser) => {
                let browser_url = unsafe { NSURL::fileURLWithPath(&NSString::from_str(browser)) };
                #[allow(deprecated)]
                let result = unsafe {
                    workspace.openURLs_withApplicationAtURL_options_configuration_error(
                        &objc2_foundation::NSArray::from_slice(&[ns_url.as_ref()]),
                        &browser_url,
                        objc2_app_kit::NSWorkspaceLaunchOptions::empty(),
                        &objc2_foundation::NSDictionary::new(),
                    )
                };
                result.is_ok()
            }
            None => unsafe { workspace.openURL(&ns_url) },
        };
        if opened {
            Ok(())
        } else {
            Err(LaunchError::Failed(format!("failed to open {url}")))
        }
    }

    fn frontmost(&self) -> Result<Option<String>, LaunchError> {
        let workspace = unsafe { NSWorkspace::sharedWorkspace() };
        let front = unsafe { workspace.frontmostApplication() };
        Ok(front
            .and_then(|app| unsafe { app.localizedName() })
            .map(|s| s.to_string()))
    }
}

#[cfg(test)]
mod tests {
    use super::*;

    #[test]
    fn strips_the_bundle_suffix() {
        assert_eq!(
            display_name("/Applications/Google Chrome.app"),
            Some("Google Chrome".to_string())
        );
    }

    #[test]
    fn a_path_that_is_not_a_bundle_is_not_an_app() {
        assert_eq!(display_name("/Applications/README.txt"), None);
    }

    #[test]
    fn a_name_containing_a_dot_survives() {
        assert_eq!(
            display_name("/Applications/Node.js.app"),
            Some("Node.js".to_string())
        );
    }

    #[test]
    fn app_dirs_includes_core_services_where_finder_lives() {
        // Regression: an earlier version of this list dropped
        // /System/Library/CoreServices, and Finder lives nowhere else, so
        // "open finder" returned NOT_FOUND.
        let dirs = app_dirs();
        assert!(
            dirs.contains(&"/System/Library/CoreServices".to_string()),
            "app_dirs must include CoreServices, or Finder cannot be found: {dirs:?}"
        );
        assert!(
            dirs.contains(&"/Applications/Utilities".to_string()),
            "app_dirs must include /Applications/Utilities: {dirs:?}"
        );
    }

    #[test]
    fn app_dirs_matches_gos_original_order_before_the_users_own() {
        let dirs = app_dirs();
        let five = &dirs[..5];
        assert_eq!(
            five,
            &[
                "/Applications",
                "/Applications/Utilities",
                "/System/Applications",
                "/System/Applications/Utilities",
                "/System/Library/CoreServices",
            ]
        );
    }
}
