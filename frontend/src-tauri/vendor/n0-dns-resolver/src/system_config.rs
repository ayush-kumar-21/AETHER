//! Reading the host system's DNS configuration.
//!
//! The source is platform-specific: `/etc/resolv.conf` on Unix, the
//! SystemConfiguration framework on Apple platforms, the network adapters on
//! Windows, and a Java Native Interface (JNI) call on Android. The per-platform
//! readers live in the submodules; this module dispatches to them via
//! [`read_system`]. The [`Config`] they produce lives in [`crate::config`].

use tracing::warn;

use super::{DnsProtocol, Nameserver, config::Config};

// VENDORED PATCH — `target_vendor = "apple"` became `target_os = "macos"`.
//
// The Apple reader is built on SCDynamicStore keys — kSCDynamicStoreDomainState,
// kSCEntNetDNS, kSCPropNetDNSServerAddresses — which the iOS SDK declares and
// then marks `API_UNAVAILABLE(ios, tvos, watchos)`. The headers are shared with
// macOS, so the crate *compiles* for iOS and fails at link with "symbol(s) not
// found for architecture arm64". `cargo check` never catches it because check
// does not link.
//
// `target_vendor = "apple"` covers iOS, so iOS took the macOS path. It is a
// unix, so narrowing the gate routes it to the `unix` reader instead, which is
// what the arm below now admits.
//
// Drop this vendored copy once upstream narrows the gate.

#[cfg(any(target_os = "android", doc))]
mod android;
#[cfg(target_os = "macos")]
mod apple;
mod hosts;
#[cfg(all(unix, not(any(target_os = "android", target_os = "macos"))))]
mod unix;
#[cfg(windows)]
mod windows;

#[cfg(any(target_os = "android", doc))]
pub use android::install_android_jni_context;
#[cfg(target_os = "android")]
use android::read_system_dns;
#[cfg(target_os = "macos")]
use apple::read_system_dns;
pub(crate) use hosts::Hosts;
#[cfg(all(unix, not(any(target_os = "android", target_os = "macos"))))]
use unix::read_system_dns;
#[cfg(windows)]
use windows::read_system_dns;

/// Reads the host system's DNS configuration using the platform-specific reader.
///
/// A reader failure (a missing or unreadable `/etc/resolv.conf`, an
/// uninitialized JNI context on Android) is logged and yields an otherwise-empty
/// configuration, so the resolver falls back to public resolvers. The hosts file
/// is still read in that case, since a missing resolv.conf does not imply a
/// missing hosts file.
pub(crate) fn read_system() -> Config {
    match read_system_dns() {
        Ok(config) => config,
        Err(err) => {
            warn!(%err, "failed to read system DNS configuration, using fallback");
            Config {
                hosts: Hosts::from_system(),
                ..Default::default()
            }
        }
    }
}
