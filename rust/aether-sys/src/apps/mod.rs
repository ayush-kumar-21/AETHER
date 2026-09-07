//! The application index and launching, one implementation per platform.
//!
//! Go decides *which* application the user meant — Fold and ResolveIn stay
//! there, with the tests that pin "code" resolving to the editor rather than
//! Xcode. This module answers only *what is installed* and *launch this*.

use std::collections::HashMap;

use crate::fold::fold;

#[cfg(target_os = "macos")]
mod darwin;
#[cfg(target_os = "linux")]
mod linux;
#[cfg(target_os = "windows")]
mod windows;

/// What went wrong, in the shape the gRPC layer maps to a status code.
#[derive(Debug)]
pub enum LaunchError {
    NotFound(String),
    Denied(String),
    Unsupported(String),
    Failed(String),
}

pub struct App {
    pub display_name: String,
    pub launch_path: String,
}

/// Index maps a folded name to a launch path.
///
/// First writer wins, mirroring Go's scanInstalled: /Applications beats a later
/// directory for a name installed in both, so the system copy wins over a stray
/// one in a user directory.
#[derive(Default)]
pub struct Index {
    by_folded: HashMap<String, String>,
    display: HashMap<String, String>,
}

impl Index {
    pub fn insert(&mut self, display_name: &str, launch_path: &str) {
        let key = fold(display_name);
        if key.is_empty() || self.by_folded.contains_key(&key) {
            return;
        }
        self.by_folded.insert(key.clone(), launch_path.to_string());
        self.display.insert(key, display_name.to_string());
    }

    pub fn get(&self, folded: &str) -> Option<&str> {
        self.by_folded.get(folded).map(String::as_str)
    }

    pub fn apps(&self) -> Vec<App> {
        let mut out: Vec<App> = self
            .by_folded
            .iter()
            .map(|(key, path)| App {
                display_name: self.display.get(key).cloned().unwrap_or_default(),
                launch_path: path.clone(),
            })
            .collect();
        // Sorted so ListInstalled is deterministic across calls, which is what
        // makes Go's TestResolutionIsStableAcrossRuns meaningful end to end.
        out.sort_by(|a, b| a.display_name.cmp(&b.display_name));
        out
    }
}

pub trait Platform: Send + Sync {
    fn installed(&self) -> Index;
    fn launch(&self, launch_path: &str, display_name: &str) -> Result<(), LaunchError>;
    fn open_url(&self, url: &str, browser_launch_path: Option<&str>) -> Result<(), LaunchError>;
    /// The frontmost application's display name, or None when nothing is.
    fn frontmost(&self) -> Result<Option<String>, LaunchError>;
}

pub fn current() -> Box<dyn Platform> {
    #[cfg(target_os = "macos")]
    return Box::new(darwin::Darwin);
    #[cfg(target_os = "windows")]
    return Box::new(windows::Windows);
    #[cfg(target_os = "linux")]
    return Box::new(linux::Linux::new());
}

#[cfg(test)]
mod tests {
    use super::*;

    #[test]
    fn first_writer_wins_for_a_name_installed_twice() {
        // Mirrors Go's scanInstalled: /Applications beats a later directory for
        // a name present in both, so the system copy wins over a stray one.
        let mut index = Index::default();
        index.insert("Safari", "/Applications/Safari.app");
        index.insert("Safari", "/Users/x/Applications/Safari.app");
        assert_eq!(index.get("safari"), Some("/Applications/Safari.app"));
    }

    #[test]
    fn lookup_is_by_folded_name() {
        let mut index = Index::default();
        index.insert("Visual Studio Code", "/Applications/Visual Studio Code.app");
        assert_eq!(
            index.get("visualstudiocode"),
            Some("/Applications/Visual Studio Code.app")
        );
        assert_eq!(
            index.get("Visual Studio Code"),
            None,
            "keys are folded, not raw"
        );
    }

    #[test]
    fn an_empty_index_finds_nothing() {
        assert_eq!(Index::default().get("safari"), None);
    }
}
