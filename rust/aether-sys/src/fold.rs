//! Name folding, mirrored from Go's sys.Fold.
//!
//! This file has a twin: backend/sys/apps.go. WaitFrontmost runs server-side,
//! so the sidecar folds what it reads from the operating system and compares it
//! to a name Go folded. A disagreement does not crash — it makes a launch that
//! worked report as a failure, only for non-ASCII names.
//!
//! Two differences from the obvious Rust spelling are deliberate, and both are
//! why testdata/fold.json exists:
//!
//!   * Go's unicode.ToLower is a *simple* 1:1 mapping. Rust's to_lowercase is
//!     the *full* mapping, so 'İ' (U+0130) becomes two chars where Go gives
//!     one. Taking the first char of the full mapping reproduces Go.
//!   * Go's unicode.IsDigit is category Nd alone. Rust's is_numeric is Nd, Nl
//!     and No, so '①' and 'Ⅰ' would survive folding in Rust and vanish in Go.

use unicode_general_category::{get_general_category, GeneralCategory};

/// Reduce a name to lowercase letters and decimal digits.
pub fn fold(name: &str) -> String {
    let mut out = String::with_capacity(name.len());
    for c in name.chars() {
        let category = get_general_category(c);
        let keep = matches!(
            category,
            GeneralCategory::UppercaseLetter
                | GeneralCategory::LowercaseLetter
                | GeneralCategory::TitlecaseLetter
                | GeneralCategory::ModifierLetter
                | GeneralCategory::OtherLetter
                | GeneralCategory::DecimalNumber
        );
        if !keep {
            continue;
        }
        // First char of the full lowercase mapping is Go's simple mapping.
        match c.to_lowercase().next() {
            Some(lower) => out.push(lower),
            None => out.push(c),
        }
    }
    out
}

/// Substring containment in both directions. This is now the only copy of
/// that rule — Go's FrontmostMatches was deleted once the sidecar took over
/// the frontmost wait, rather than left to drift against this one.
///
/// The user says "chrome" for "Google Chrome", and a process occasionally
/// reports a suffix nobody would type. Both arguments must already be folded.
pub fn matches(a: &str, b: &str) -> bool {
    if a.is_empty() || b.is_empty() {
        return false;
    }
    a.contains(b) || b.contains(a)
}

#[cfg(test)]
mod tests {
    use super::*;

    #[derive(serde::Deserialize)]
    struct Fixture {
        cases: Vec<Case>,
    }

    #[derive(serde::Deserialize)]
    struct Case {
        input: String,
        folded: String,
    }

    #[test]
    fn agrees_with_go() {
        let raw = include_str!("../testdata/fold.json");
        let fixture: Fixture = serde_json::from_str(raw).expect("parse fold.json");
        assert!(!fixture.cases.is_empty(), "fixture has no cases");

        for case in &fixture.cases {
            assert_eq!(
                fold(&case.input),
                case.folded,
                "fold({:?}) disagrees with Go",
                case.input
            );
        }
    }

    #[test]
    fn matches_is_symmetric_and_rejects_empty() {
        assert!(matches("googlechrome", "chrome"));
        assert!(matches("chrome", "googlechrome"));
        assert!(!matches("", "chrome"));
        assert!(!matches("chrome", ""));
        assert!(!matches("safari", "chrome"));
    }
}
