// What Aether is allowed to automate on an iPhone.
//
// The Mac is driven by the Go engine: it reads the screen, finds elements and
// synthesises clicks. None of that is possible here, in any language. iOS has
// no API for reading another app's screen and none for injecting touches into
// one, and there is no entitlement that grants either — the sandbox is the
// product. Writing this in Swift rather than Rust changes nothing about that;
// Swift simply has the bindings for the automation iOS *does* sanction.
//
// That leaves two doors, and they are genuinely useful ones:
//
//   * **Shortcuts.** A user's own shortcuts can drive other apps, HomeKit,
//     messages and files, because the user built and authorised them. Running
//     one by name is the closest thing to real automation the platform offers.
//   * **URL schemes.** Opening another app, optionally at a specific place
//     inside it.
//
// Both are fire-and-forget by nature: iOS backgrounds this app to run them, so
// there is no result to return beyond "the system accepted it". Anything that
// needs to observe an outcome belongs on the Mac, over the paired link.

import Foundation

#if canImport(UIKit)
    import UIKit
#endif

/// Hand a URL to the system, on the main thread, and say whether it will go.
///
/// `UIApplication.open` is asynchronous and its completion arrives long after
/// this call has to return across the FFI boundary, so the honest answer here
/// is whether iOS *accepts* the URL — not whether the other app did something
/// with it. `canOpenURL` is what makes that answer worth anything: it is false
/// when the scheme has no handler installed, which is the failure a user is
/// most likely to hit (no Shortcuts app, or an app they do not have).
///
/// The scheme must also be listed in `LSApplicationQueriesSchemes`, or
/// `canOpenURL` returns false for everything. See `project.yml`.
private func offer(_ url: URL) -> Bool {
    #if canImport(UIKit)
        var accepted = false
        // Synchronous so the answer is real. The block is trivial and runs on a
        // main thread that is not waiting on us, so this cannot deadlock —
        // unless it is called *from* the main thread, hence the check.
        if Thread.isMainThread {
            accepted = UIApplication.shared.canOpenURL(url)
            if accepted { UIApplication.shared.open(url) }
        } else {
            DispatchQueue.main.sync {
                accepted = UIApplication.shared.canOpenURL(url)
                if accepted { UIApplication.shared.open(url) }
            }
        }
        return accepted
    #else
        return false
    #endif
}

/// Open a URL — another app, or a place inside one.
///
/// Exposed to Rust as a C symbol; see `src/ios.rs` for the other half.
@_cdecl("aether_ios_open_url")
public func aetherIosOpenUrl(_ raw: UnsafePointer<CChar>) -> Bool {
    guard let url = URL(string: String(cString: raw)) else { return false }
    return offer(url)
}

/// Run one of the user's own Shortcuts, by name.
///
/// Uses the x-callback-url form so a shortcut that takes input gets it. The
/// name is whatever appears in the Shortcuts app, and percent-encoding it is
/// what makes names with spaces work — which is most of them.
///
/// Nothing here can enumerate the user's shortcuts: there is no API for it.
/// The name has to come from the person, who is the only one who knows it.
@_cdecl("aether_ios_run_shortcut")
public func aetherIosRunShortcut(
    _ rawName: UnsafePointer<CChar>,
    _ rawInput: UnsafePointer<CChar>?
) -> Bool {
    let name = String(cString: rawName)
    guard !name.trimmingCharacters(in: .whitespaces).isEmpty else { return false }

    var parts = URLComponents()
    parts.scheme = "shortcuts"
    parts.host = "x-callback-url"
    parts.path = "/run-shortcut"
    var query = [URLQueryItem(name: "name", value: name)]
    if let rawInput {
        let input = String(cString: rawInput)
        if !input.isEmpty {
            query.append(URLQueryItem(name: "input", value: "text"))
            query.append(URLQueryItem(name: "text", value: input))
        }
    }
    parts.queryItems = query

    guard let url = parts.url else { return false }
    return offer(url)
}
