#import <AppKit/AppKit.h>
#import <ScreenCaptureKit/ScreenCaptureKit.h>
#include <stdlib.h>
#include "screen_darwin.h"

// Capture the primary display straight into a buffer.
//
// ScreenCaptureKit rather than CGDisplayCreateImage: that call is *obsoleted*
// in macOS 15, not merely deprecated — the compiler refuses it outright, and
// hand-declaring the symbol to get past that only moves the failure to
// runtime, where it returns NULL and the vision loop reasons about a blank
// screen instead of the desktop.
//
// SCK is asynchronous and this is not, so the completion handler is joined on
// a semaphore. That is deliberate: the caller is a worker goroutine that has
// nothing to do until the pixels arrive, and threading an async boundary all
// the way up to it would buy nothing.
unsigned char *aether_capture_screen(int *px_w, int *px_h, int *pt_w, int *pt_h) {
    @autoreleasepool {
        __block SCDisplay *display = nil;
        dispatch_semaphore_t got_content = dispatch_semaphore_create(0);

        [SCShareableContent getShareableContentExcludingDesktopWindows:NO
                                                   onScreenWindowsOnly:NO
                                                     completionHandler:^(SCShareableContent *content, NSError *err) {
            if (err == nil && content.displays.count > 0) {
                display = content.displays.firstObject;
            }
            dispatch_semaphore_signal(got_content);
        }];
        // Bounded: without Screen Recording the handler still fires, but a
        // wedged daemon would otherwise hang the worker for good.
        if (dispatch_semaphore_wait(got_content,
                dispatch_time(DISPATCH_TIME_NOW, 5ull * NSEC_PER_SEC)) != 0) {
            return NULL;
        }
        if (display == nil) return NULL;

        SCContentFilter *filter =
            [[SCContentFilter alloc] initWithDisplay:display excludingWindows:@[]];
        SCStreamConfiguration *cfg = [[SCStreamConfiguration alloc] init];
        // Native pixels, not points: the model reads this image in pixels and
        // the scale is derived from the ratio further up.
        cfg.width  = (size_t)(display.width  * 2);
        cfg.height = (size_t)(display.height * 2);
        cfg.capturesAudio = NO;

        __block CGImageRef shot = NULL;
        dispatch_semaphore_t got_image = dispatch_semaphore_create(0);
        [SCScreenshotManager captureImageWithFilter:filter
                                      configuration:cfg
                                  completionHandler:^(CGImageRef img, NSError *err) {
            if (err == nil && img != NULL) shot = CGImageRetain(img);
            dispatch_semaphore_signal(got_image);
        }];
        if (dispatch_semaphore_wait(got_image,
                dispatch_time(DISPATCH_TIME_NOW, 5ull * NSEC_PER_SEC)) != 0) {
            return NULL;
        }
        if (shot == NULL) return NULL;

        size_t w = CGImageGetWidth(shot);
        size_t h = CGImageGetHeight(shot);
        if (w == 0 || h == 0) { CGImageRelease(shot); return NULL; }

        unsigned char *buf = (unsigned char *)calloc(w * h * 4, 1);
        if (buf == NULL) { CGImageRelease(shot); return NULL; }

        CGColorSpaceRef space = CGColorSpaceCreateDeviceRGB();
        CGContextRef ctx = CGBitmapContextCreate(
            buf, w, h, 8, w * 4, space,
            kCGImageAlphaPremultipliedLast | kCGBitmapByteOrder32Big);
        CGColorSpaceRelease(space);
        if (ctx == NULL) { free(buf); CGImageRelease(shot); return NULL; }

        CGContextDrawImage(ctx, CGRectMake(0, 0, w, h), shot);
        CGContextRelease(ctx);
        CGImageRelease(shot);

        *px_w = (int)w;
        *px_h = (int)h;
        // SCDisplay reports its size in points; the capture above is pixels.
        *pt_w = (int)display.width;
        *pt_h = (int)display.height;
        return buf;
    }
}
