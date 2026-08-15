// Native macOS queries, declared for cgo.
//
// cgo compiles its preamble as C, not Objective-C, so the AppKit calls live in
// darwin.m and only their C signatures cross into Go.
//
// Both return malloc'd, NUL-terminated strings the caller must free. Handing
// back an NSString's own UTF8String would be a use-after-free: it belongs to
// the @autoreleasepool inside the function, which drains before the value ever
// reaches Go. It survived for the frontmost app by luck — that buffer is owned
// by a long-lived NSRunningApplication — and did not survive at all for a
// string built on the spot, which came back empty every time.

// Localized name of the frontmost application, or "" when there is none.
char *aether_frontmost_app(void);

// Newline-separated localized names of every running application with a user
// interface.
char *aether_running_apps(void);
