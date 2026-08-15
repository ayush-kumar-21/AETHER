#import <AppKit/AppKit.h>
#import <ApplicationServices/ApplicationServices.h>
#include <pthread.h>
#include "killswitch_darwin.h"

// The emergency stop, and the media keys that need a different event type.
//
// This replaces pynput's GlobalHotKeys. The Python version carried a macOS
// bug worth recording, because it is the reason this is written the way it is:
// pynput subscribed to NSSystemDefined (media keys) and called
// +[NSEvent eventWithCGEvent:] from its tap thread. On a caps-lock toggle that
// path reaches dispatch_assert_queue, which requires the main queue, and off
// the main thread it does not raise — it aborts the process with SIGTRAP.
// Pressing Caps Lock killed Aether outright, with no traceback.
//
// The tap below never converts an event to NSEvent and never subscribes to
// system-defined events. It reads the keycode and flags off the CGEvent
// directly, which is all a modifier chord needs.

// Go's exported callback, fired when the chord is seen.
extern void aetherKillSwitchFired(void);

static CFMachPortRef   gTap       = NULL;
static CFRunLoopSourceRef gSource = NULL;
static CFRunLoopRef    gRunLoop   = NULL;
static unsigned short  gKeycode   = 0;
static CGEventFlags    gFlags     = 0;
static pthread_t       gThread;
static int             gRunning   = 0;

// Only the modifiers matter; the device-dependent bits vary by keyboard.
static const CGEventFlags kModifierMask =
    kCGEventFlagMaskCommand | kCGEventFlagMaskShift |
    kCGEventFlagMaskControl | kCGEventFlagMaskAlternate;

static CGEventRef on_event(CGEventTapProxy proxy, CGEventType type,
                           CGEventRef event, void *ctx) {
    (void)proxy; (void)ctx;

    // A tap that is disabled by timeout stops delivering silently, and the
    // kill switch going quiet is exactly the failure that must not happen
    // without notice. Re-enabling is the documented recovery.
    if (type == kCGEventTapDisabledByTimeout || type == kCGEventTapDisabledByUserInput) {
        if (gTap) CGEventTapEnable(gTap, true);
        return event;
    }

    if (type == kCGEventKeyDown) {
        CGKeyCode code = (CGKeyCode)CGEventGetIntegerValueField(event, kCGKeyboardEventKeycode);
        CGEventFlags flags = CGEventGetFlags(event) & kModifierMask;
        if (code == gKeycode && flags == gFlags) {
            aetherKillSwitchFired();
        }
    }
    // Listen-only: the event is always passed through untouched. Swallowing it
    // is not an option a listen-only tap has, which is why the chord is "K"
    // and not something bound to logging out.
    return event;
}

static void *tap_thread(void *arg) {
    (void)arg;
    @autoreleasepool {
        gTap = CGEventTapCreate(kCGSessionEventTap, kCGHeadInsertEventTap,
                                kCGEventTapOptionListenOnly,
                                CGEventMaskBit(kCGEventKeyDown),
                                on_event, NULL);
        if (gTap == NULL) {
            gRunning = -1;  // refused: the permission is not granted
            return NULL;
        }
        gSource = CFMachPortCreateRunLoopSource(kCFAllocatorDefault, gTap, 0);
        gRunLoop = CFRunLoopGetCurrent();
        CFRunLoopAddSource(gRunLoop, gSource, kCFRunLoopCommonModes);
        CGEventTapEnable(gTap, true);
        gRunning = 1;
        // Its own run loop on its own thread: the main thread belongs to the
        // stdin reader, and a tap with no run loop delivers nothing.
        CFRunLoopRun();
    }
    return NULL;
}

int aether_start_killswitch(unsigned short keycode, unsigned long long flags) {
    if (gRunning == 1) return 1;

    // Asking first means the caller can say what to grant rather than
    // reporting a kill switch that silently never fires.
    if (!AXIsProcessTrusted()) return 0;

    gKeycode = keycode;
    gFlags = (CGEventFlags)flags & kModifierMask;
    gRunning = 0;
    if (pthread_create(&gThread, NULL, tap_thread, NULL) != 0) return 0;

    // The tap is created on that thread, so wait briefly for its verdict
    // rather than reporting success before it is known.
    for (int i = 0; i < 200 && gRunning == 0; i++) {
        usleep(1000);
    }
    return gRunning == 1 ? 1 : 0;
}

void aether_stop_killswitch(void) {
    if (gRunning != 1) return;
    if (gTap) CGEventTapEnable(gTap, false);
    if (gRunLoop) CFRunLoopStop(gRunLoop);
    pthread_join(gThread, NULL);
    if (gSource) { CFRelease(gSource); gSource = NULL; }
    if (gTap) { CFRelease(gTap); gTap = NULL; }
    gRunLoop = NULL;
    gRunning = 0;
}

// Media keys ride NSSystemDefined rather than the virtual-keycode path, which
// is why "mute the music" could not go through aether_key_chord.
void aether_media_key(int nx_keytype) {
    @autoreleasepool {
        for (int down = 1; down >= 0; down--) {
            NSEvent *ev = [NSEvent otherEventWithType:NSEventTypeSystemDefined
                                             location:NSZeroPoint
                                        modifierFlags:(down ? 0xa00 : 0xb00)
                                            timestamp:0
                                         windowNumber:0
                                              context:nil
                                              subtype:8
                                                data1:((nx_keytype << 16) | ((down ? 0xa : 0xb) << 8))
                                                data2:-1];
            CGEventRef cg = [ev CGEvent];
            if (cg) CGEventPost(kCGHIDEventTap, cg);
        }
    }
}
