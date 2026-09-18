// VENDORED PATCH — netdev 0.46.3's iOS SystemConfiguration path is disabled.
//
// `dns.rs` and `sc.rs` are built on SCPreferencesCreate, SCNetworkServiceCopyAll,
// kSCEntNetDNS and friends. The iOS SDK declares them — the headers are shared
// with macOS — and then marks them `API_UNAVAILABLE(ios, tvos, watchos)`. So
// they compile for iOS and fail at link with "symbol(s) not found for
// architecture arm64". `cargo check` never catches it, because check does not
// link.
//
// They are reached because `apple-system-configuration-extra` is a *default*
// feature. Nothing is lost: `interface.rs` already carries a
// `crate::os::unix::dns` fallback for the case where the feature is off, so
// this is a shape the crate already supports. Every cfg site in this directory
// takes the same added condition rather than a bespoke edit each, so a new site
// upstream is handled by re-applying one rule.
//
// macOS is untouched and keeps its own, working, SC path.
//
// Drop this vendored copy once upstream stops building an iOS module out of
// macOS-only APIs.

#[cfg(all(feature = "apple-system-configuration-extra", not(target_os = "ios")))]
pub mod dns;
pub mod interface;
pub mod network;
#[cfg(all(feature = "apple-system-configuration-extra", not(target_os = "ios")))]
pub mod sc;
