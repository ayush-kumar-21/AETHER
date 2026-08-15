#import <AppKit/AppKit.h>
#import <ScreenCaptureKit/ScreenCaptureKit.h>
#include <stdlib.h>
#include <string.h>
#include "recorder_darwin.h"

// A persistent capture stream, replacing the per-step one-shot path.
//
// aether_capture_screen makes two semaphore-joined XPC round trips per call —
// getShareableContent, then captureImageWithFilter. At forty vision steps that
// is eighty negotiations returning the same display every time. A stream
// negotiates once for the whole task, which is why continuous capture is
// cheaper here than sampling was.
//
// Nothing on this path touches the filesystem. There is no AVAssetWriter, no
// encoder and no file handle anywhere in this file, and that is the guarantee
// the design rests on: a video that is never created cannot be left behind by a
// crash, a cancel, or the kill switch.

@interface AetherFrameSink : NSObject <SCStreamOutput, SCStreamDelegate>
@end

static SCStream *g_stream = nil;
static AetherFrameSink *g_sink = nil;
static NSLock *g_lock = nil;

// The newest frame, owned by this file and replaced in place.
static unsigned char *g_frame = NULL;
static int g_px_w = 0, g_px_h = 0, g_pt_w = 0, g_pt_h = 0;

// Whether a stream is meant to be delivering. stopCaptureWithCompletionHandler
// is asynchronous, so a frame already in flight can land after the stop has
// freed g_frame; without this it would reinstall a finished task's pixels and
// the next task's first poll would read them.
static BOOL g_open = NO;

static void aether_recorder_init_lock(void) {
    static dispatch_once_t once;
    dispatch_once(&once, ^{ g_lock = [[NSLock alloc] init]; });
}

@implementation AetherFrameSink

- (void)stream:(SCStream *)stream
    didOutputSampleBuffer:(CMSampleBufferRef)sampleBuffer
                   ofType:(SCStreamOutputType)type {
    if (type != SCStreamOutputTypeScreen) return;
    if (!CMSampleBufferIsValid(sampleBuffer)) return;

    CVImageBufferRef pixels = CMSampleBufferGetImageBuffer(sampleBuffer);
    if (pixels == NULL) return;

    CVPixelBufferLockBaseAddress(pixels, kCVPixelBufferLock_ReadOnly);
    size_t w = CVPixelBufferGetWidth(pixels);
    size_t h = CVPixelBufferGetHeight(pixels);
    size_t stride = CVPixelBufferGetBytesPerRow(pixels);
    unsigned char *src = (unsigned char *)CVPixelBufferGetBaseAddress(pixels);

    if (src != NULL && w > 0 && h > 0) {
        unsigned char *copy = (unsigned char *)malloc(w * h * 4);
        if (copy != NULL) {
            // Row by row: the pixel buffer's stride is padded to an alignment
            // boundary and is wider than w*4 on most displays. Copying the
            // whole block in one memcpy reads the padding as image data, which
            // shears every row progressively further right.
            //
            // Channels are exchanged on the way across. ScreenCaptureKit will
            // not hand out RGBA — 32BGRA is the only 8-bit-per-channel format
            // it offers — while ocr.m and the PNG encoder both read this buffer
            // as alpha-last big-endian, i.e. R,G,B,A in memory. Straight memcpy
            // costs nothing and swaps red with blue in every frame the model
            // and the text detector see.
            for (size_t y = 0; y < h; y++) {
                unsigned char *dst = copy + (y * w * 4);
                const unsigned char *row = src + (y * stride);
                for (size_t x = 0; x < w * 4; x += 4) {
                    dst[x + 0] = row[x + 2];
                    dst[x + 1] = row[x + 1];
                    dst[x + 2] = row[x + 0];
                    dst[x + 3] = row[x + 3];
                }
            }
            [g_lock lock];
            if (g_open) {
                free(g_frame);
                g_frame = copy;
                g_px_w = (int)w;
                g_px_h = (int)h;
            } else {
                free(copy);
            }
            [g_lock unlock];
        }
    }
    CVPixelBufferUnlockBaseAddress(pixels, kCVPixelBufferLock_ReadOnly);
}

- (void)stream:(SCStream *)stream didStopWithError:(NSError *)error {
    NSLog(@"[aether] capture stream stopped: %@", error);
}

@end

int aether_recorder_start(int fps) {
    @autoreleasepool {
        aether_recorder_init_lock();
        if (g_stream != nil) return 0; // already running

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
        if (dispatch_semaphore_wait(got_content,
                dispatch_time(DISPATCH_TIME_NOW, 5ull * NSEC_PER_SEC)) != 0) {
            return 1;
        }
        if (display == nil) return 1;

        SCContentFilter *filter =
            [[SCContentFilter alloc] initWithDisplay:display excludingWindows:@[]];
        SCStreamConfiguration *cfg = [[SCStreamConfiguration alloc] init];
        cfg.width  = (size_t)(display.width  * 2);
        cfg.height = (size_t)(display.height * 2);
        cfg.capturesAudio = NO;
        cfg.pixelFormat = kCVPixelFormatType_32BGRA;
        cfg.minimumFrameInterval = CMTimeMake(1, fps > 0 ? fps : 5);
        cfg.queueDepth = 3;

        g_pt_w = (int)display.width;
        g_pt_h = (int)display.height;

        g_sink = [[AetherFrameSink alloc] init];
        NSError *err = nil;
        g_stream = [[SCStream alloc] initWithFilter:filter configuration:cfg delegate:g_sink];
        [g_stream addStreamOutput:g_sink
                             type:SCStreamOutputTypeScreen
               sampleHandlerQueue:dispatch_queue_create("com.aether.capture", NULL)
                            error:&err];
        if (err != nil) { g_stream = nil; g_sink = nil; return 1; }

        [g_lock lock];
        g_open = YES;
        [g_lock unlock];

        __block int failed = 0;
        dispatch_semaphore_t started = dispatch_semaphore_create(0);
        [g_stream startCaptureWithCompletionHandler:^(NSError *e) {
            if (e != nil) failed = 1;
            dispatch_semaphore_signal(started);
        }];
        if (dispatch_semaphore_wait(started,
                dispatch_time(DISPATCH_TIME_NOW, 5ull * NSEC_PER_SEC)) != 0) {
            failed = 1;
        }
        if (failed) {
            [g_lock lock];
            g_open = NO;
            [g_lock unlock];
            g_stream = nil;
            g_sink = nil;
            return 1;
        }
        return 0;
    }
}

void aether_recorder_stop(void) {
    @autoreleasepool {
        aether_recorder_init_lock();
        if (g_stream != nil) {
            [g_stream stopCaptureWithCompletionHandler:^(NSError *e) { (void)e; }];
            g_stream = nil;
            g_sink = nil;
        }
        [g_lock lock];
        g_open = NO;
        free(g_frame);
        g_frame = NULL;
        g_px_w = g_px_h = 0;
        [g_lock unlock];
    }
}

unsigned char *aether_recorder_latest(int *px_w, int *px_h, int *pt_w, int *pt_h) {
    aether_recorder_init_lock();
    [g_lock lock];
    if (g_frame == NULL || g_px_w == 0 || g_px_h == 0) {
        [g_lock unlock];
        return NULL;
    }
    size_t n = (size_t)g_px_w * (size_t)g_px_h * 4;
    unsigned char *out = (unsigned char *)malloc(n);
    if (out == NULL) { [g_lock unlock]; return NULL; }
    memcpy(out, g_frame, n);
    *px_w = g_px_w;
    *px_h = g_px_h;
    *pt_w = g_pt_w;
    *pt_h = g_pt_h;
    [g_lock unlock];
    return out;
}
