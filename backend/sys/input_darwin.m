#import <ApplicationServices/ApplicationServices.h>
#import <Foundation/Foundation.h>
#include "input_darwin.h"

// Events are posted to the HID tap rather than to a specific application.
//
// A targeted post needs the PID of whatever is in front and silently does
// nothing when that guess is wrong; the HID tap is the same path a real
// keyboard takes, so the frontmost app receives it whatever it happens to be.
static const CGEventTapLocation kTap = kCGHIDEventTap;

// Type a string as Unicode, not as keycodes.
//
// Keycodes are layout-dependent: the key that produces "a" on QWERTY produces
// "q" on AZERTY, so a keycode-based typer writes gibberish on a French
// keyboard. Posting the characters directly sidesteps layout entirely.
void aether_type_text(const char *utf8) {
    if (utf8 == NULL) return;
    @autoreleasepool {
        NSString *text = [NSString stringWithUTF8String:utf8];
        if (text == nil) return;
        NSUInteger len = [text length];
        // UniChar is UTF-16, so an emoji is a surrogate pair and must be sent
        // as one event or it arrives as two broken halves.
        unichar buf[128];
        NSUInteger i = 0;
        while (i < len) {
            NSUInteger chunk = MIN((NSUInteger)128, len - i);
            NSRange r = NSMakeRange(i, chunk);
            // Do not split a surrogate pair across two events.
            NSRange safe = [text rangeOfComposedCharacterSequencesForRange:r];
            chunk = safe.length > 0 ? safe.length : chunk;
            if (i + chunk > len) chunk = len - i;
            [text getCharacters:buf range:NSMakeRange(i, chunk)];

            CGEventRef down = CGEventCreateKeyboardEvent(NULL, 0, true);
            CGEventKeyboardSetUnicodeString(down, chunk, buf);
            CGEventPost(kTap, down);
            CFRelease(down);

            CGEventRef up = CGEventCreateKeyboardEvent(NULL, 0, false);
            CGEventKeyboardSetUnicodeString(up, chunk, buf);
            CGEventPost(kTap, up);
            CFRelease(up);

            i += chunk;
        }
    }
}

// Press a key with modifiers held, then release in reverse.
void aether_key_chord(unsigned short keycode, unsigned long long flags) {
    CGEventRef down = CGEventCreateKeyboardEvent(NULL, (CGKeyCode)keycode, true);
    CGEventRef up   = CGEventCreateKeyboardEvent(NULL, (CGKeyCode)keycode, false);
    if (down == NULL || up == NULL) { if (down) CFRelease(down); if (up) CFRelease(up); return; }
    CGEventSetFlags(down, (CGEventFlags)flags);
    CGEventSetFlags(up,   (CGEventFlags)flags);
    CGEventPost(kTap, down);
    CGEventPost(kTap, up);
    CFRelease(down);
    CFRelease(up);
}

void aether_click(double x, double y, int button, int count) {
    CGPoint at = CGPointMake(x, y);
    CGMouseButton btn   = button == 1 ? kCGMouseButtonRight : kCGMouseButtonLeft;
    CGEventType downType = button == 1 ? kCGEventRightMouseDown : kCGEventLeftMouseDown;
    CGEventType upType   = button == 1 ? kCGEventRightMouseUp   : kCGEventLeftMouseUp;

    // Move first. Clicking without moving lands the press wherever the cursor
    // happened to be, which is the classic "it clicked the wrong thing" bug.
    CGEventRef move = CGEventCreateMouseEvent(NULL, kCGEventMouseMoved, at, btn);
    if (move) { CGEventPost(kTap, move); CFRelease(move); }

    for (int i = 1; i <= (count < 1 ? 1 : count); i++) {
        CGEventRef down = CGEventCreateMouseEvent(NULL, downType, at, btn);
        CGEventRef up   = CGEventCreateMouseEvent(NULL, upType,   at, btn);
        if (down && up) {
            // The click count is what turns two clicks into a double-click
            // rather than two separate ones.
            CGEventSetIntegerValueField(down, kCGMouseEventClickState, i);
            CGEventSetIntegerValueField(up,   kCGMouseEventClickState, i);
            CGEventPost(kTap, down);
            CGEventPost(kTap, up);
        }
        if (down) CFRelease(down);
        if (up) CFRelease(up);
    }
}

void aether_move_cursor(double x, double y) {
    CGEventRef move = CGEventCreateMouseEvent(
        NULL, kCGEventMouseMoved, CGPointMake(x, y), kCGMouseButtonLeft);
    if (move) { CGEventPost(kTap, move); CFRelease(move); }
}

// Read the cursor from a null event, which is the documented way to ask.
//
// NSEvent's mouseLocation would answer in a bottom-left origin while every
// coordinate elsewhere here is top-left, so the two would disagree by the
// height of the display.
void aether_cursor_position(double *x, double *y) {
    CGEventRef ev = CGEventCreate(NULL);
    if (ev == NULL) { *x = 0; *y = 0; return; }
    CGPoint p = CGEventGetLocation(ev);
    CFRelease(ev);
    *x = p.x;
    *y = p.y;
}

void aether_scroll(int dx, int dy) {
    CGEventRef ev = CGEventCreateScrollWheelEvent(
        NULL, kCGScrollEventUnitPixel, 2, (int32_t)dy, (int32_t)dx);
    if (ev) { CGEventPost(kTap, ev); CFRelease(ev); }
}

// Whether this process may post events at all.
//
// Without Accessibility permission every call above is silently discarded —
// no error, no exception, the automation simply does nothing. Checking is the
// difference between "it is broken" and a message that says what to grant.
int aether_has_accessibility(int prompt) {
    @autoreleasepool {
        NSDictionary *opts = @{ (__bridge id)kAXTrustedCheckOptionPrompt: @(prompt != 0) };
        return AXIsProcessTrustedWithOptions((__bridge CFDictionaryRef)opts) ? 1 : 0;
    }
}
