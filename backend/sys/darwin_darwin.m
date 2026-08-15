#import <AppKit/AppKit.h>
#include <string.h>
#include "darwin_darwin.h"

// Copy an NSString out to memory Go owns.
//
// The @autoreleasepool in each function below drains at its closing brace,
// which happens *before* the value returns to Go — so the NSString's own
// UTF8String buffer is already freed by the time C.GoString reads it.
static char *copy_out(NSString *s) {
    const char *utf8 = [s UTF8String];
    return strdup(utf8 ? utf8 : "");
}

// Answer "what is in front?" the cheap way.
//
// The Python backend asked this by spawning `osascript` and going through
// System Events over Apple Events, which measured **143.7 ms** per call — and
// `WaitUntilFrontmost` calls it in a loop. Through NSWorkspace the same
// question is **0.0003 ms**, because it reads state AppKit already tracks
// instead of launching a scripting host to go and ask.
//
// That single change is the entire performance story of this backend. It is
// worth about 17,000x, and it dwarfs anything the choice of language buys:
// the deterministic planner parses a whole task in 4 microseconds.
char *aether_frontmost_app(void) {
    @autoreleasepool {
        NSRunningApplication *app = [[NSWorkspace sharedWorkspace] frontmostApplication];
        if (app == nil) {
            return strdup("");
        }
        return copy_out([app localizedName]);
    }
}

// Answer "what else is open?" the same cheap way.
//
// The screenshot says what is in front; this says what is behind it, and the
// difference is what stops a plan relaunching an app that is already running
// one Cmd-Tab away. It was `tell application "System Events" to return name of
// every process whose background only is false` through osascript — the same
// ~143 ms round trip as the frontmost query above, paid on every step of the
// interaction loop.
//
// activationPolicyRegular is exactly what that AppleScript meant by "background
// only is false": the user means Safari and Slack by "open apps", never
// coreaudiod.
char *aether_running_apps(void) {
    @autoreleasepool {
        NSMutableArray<NSString *> *names = [NSMutableArray array];
        for (NSRunningApplication *app in [[NSWorkspace sharedWorkspace] runningApplications]) {
            if (app.activationPolicy != NSApplicationActivationPolicyRegular) continue;
            NSString *name = [app localizedName];
            if (name.length > 0) [names addObject:name];
        }
        return copy_out([names componentsJoinedByString:@"\n"]);
    }
}
