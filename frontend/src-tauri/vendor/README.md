# Vendored dependency patches

**iroh 1.2 does not build for iOS.** Three crates in its tree assume that
"Apple" means macOS, and each one fails the same way. These are local forks with
the smallest possible change, applied through `[patch.crates-io]` in
`../Cargo.toml`.

## The shape of the bug, in all three cases

The iOS SDK ships the *same headers* as macOS for SystemConfiguration, so a
declaration like

```c
extern const CFStringRef kSCEntNetDNS  API_AVAILABLE(macos(10.1))
                                       API_UNAVAILABLE(ios, tvos, watchos);
```

is present and visible when building for iOS. Rust bindings compile against it
happily. The symbol then does not exist in the iOS library, and the failure
arrives at **link** time:

```
ld: symbol(s) not found for architecture arm64
```

This is why nothing caught it earlier. `cargo check --target aarch64-apple-ios`
passes, and so does `cargo clippy`; neither links. Only a real `xcodebuild`
does.

## What is patched

| crate | change | why |
|---|---|---|
| `n0-dns-resolver` | `target_vendor = "apple"` → `target_os = "macos"`, in `src/system_config.rs` and `Cargo.toml` | iOS took the macOS DNS reader, which is built on `SCDynamicStore` keys marked `API_UNAVAILABLE(ios)`. iOS is a unix, so narrowing the gate routes it to the crate's existing `unix` reader. |
| `netdev` | every `apple-system-configuration-extra` cfg site under `src/os/ios/` gains `not(target_os = "ios")` | `src/os/ios/dns.rs` and `sc.rs` are an *iOS* module written against `SCPreferencesCreate` and `SCNetworkServiceCopyAll`, which are macOS-only. The feature is on by default. `interface.rs` already carries a `crate::os::unix::dns` fallback for when it is off, so this is a shape the crate supports. |

`system-configuration` was vendored first and then dropped: gating its
`network_configuration` module fixed one batch of symbols but not the rest, and
patching `n0-dns-resolver` one level up removed the need for it entirely.

macOS is untouched by both patches and keeps its own, working, SystemConfiguration
paths.

## Maintenance

Every patched file carries a `VENDORED PATCH` comment at the top of the changed
region explaining the single edit.

For `netdev` the edit is expressed as **one rule applied uniformly** — every
`#[cfg(feature = "apple-system-configuration-extra")]` under `src/os/ios/`
becomes `#[cfg(all(..., not(target_os = "ios")))]`, and every `not(feature)`
arm becomes `any(not(feature), target_os = "ios")`. A new cfg site added
upstream is handled by re-applying that rule rather than by finding the right
place by hand.

**Drop a vendored crate the moment upstream narrows its gate.** Check on each
iroh bump:

```bash
cargo update -p n0-dns-resolver -p netdev   # then remove the patch and try
cd frontend && npm run tauri ios build      # the only thing that links
```

If it links without the patch, delete the directory and its `[patch.crates-io]`
line. These are a stopgap, not a fork worth keeping.
