#import <Vision/Vision.h>
#import <CoreGraphics/CoreGraphics.h>
#include <stdlib.h>
#include <string.h>
#include <math.h>
#include "ocr_darwin.h"

// Find the UI by looking at it.
//
// This replaces asking System Events for `entire contents of window 1` through
// `osascript`, which was the single slowest thing in the interaction loop: a
// scripting host is spawned, the Apple Event crosses a process boundary, and
// the target app then walks its own accessibility tree synchronously on its
// main thread. A busy window took seconds, an Electron app frequently took
// longer than the 15 s timeout, and an app with no accessibility support
// returned nothing at all after paying the full cost.
//
// Vision reads the pixels instead. It runs in-process on the frame that was
// captured anyway, needs no permission beyond the Screen Recording the capture
// already required, and does not care whether the app in front is native,
// Electron, a game, or a remote desktop session — if a label is legible to the
// user it is legible here.
//
// What is lost is the role: OCR sees "Save", not "a button called Save". That
// is deliberate. The model reads the screenshot for what a thing *is*; this
// only has to answer *where*, and for anything with no text at all — a bare
// toolbar icon — the model still grounds coordinates off the image directly.

// Below this, Vision is guessing. Measured on a real desktop: 69 of 70
// readings came back at exactly 1.000 and the only sub-1.0 reading was
// "0n[o0e)x" at 0.300 — genuine garbage sitting right on the old floor. So the
// threshold does almost nothing, and what it does do it should do properly.
//
// Note what this cannot filter: an icon that Vision reads as "••" scores 1.000,
// because it *did* read those pixels correctly. Confidence measures certainty
// about the glyphs, not whether the glyphs are text. Dropping that noise is the
// Go side's job, in cleanLabel.
static const float kMinConfidence = 0.5f;

char *aether_detect_text(const unsigned char *rgba, int w, int h, int max_items) {
    @autoreleasepool {
        if (rgba == NULL || w <= 0 || h <= 0) return NULL;

        // Wrapped, not copied: this is a ~60 MB buffer on a Retina display and
        // it stays alive in the caller for the whole of this synchronous call.
        CGDataProviderRef provider =
            CGDataProviderCreateWithData(NULL, rgba, (size_t)w * (size_t)h * 4, NULL);
        if (provider == NULL) return NULL;

        CGColorSpaceRef space = CGColorSpaceCreateDeviceRGB();
        CGImageRef img = CGImageCreate(
            (size_t)w, (size_t)h, 8, 32, (size_t)w * 4, space,
            kCGImageAlphaPremultipliedLast | kCGBitmapByteOrder32Big,
            provider, NULL, NO, kCGRenderingIntentDefault);
        CGColorSpaceRelease(space);
        CGDataProviderRelease(provider);
        if (img == NULL) return NULL;

        VNRecognizeTextRequest *req = [[VNRecognizeTextRequest alloc] init];

        // Accurate, not Fast. Fast is roughly 3-5x quicker and misreads exactly
        // the strings a desktop is full of — "Settings" for "Setting",
        // "l"/"1"/"I" in a path, anything in a condensed system font. A misread
        // label here is not a cosmetic error: it is what the goal is matched
        // against, so it becomes a confident click on the wrong control.
        //
        // ponytail: if this shows up in the step latency, the knob is
        // VNRequestTextRecognitionLevelFast, not a smaller image — Vision
        // already downsamples internally.
        req.recognitionLevel = VNRequestTextRecognitionLevelAccurate;

        // Off. Language correction exists to fix prose, and a UI is not prose:
        // it "corrects" Cmd+K, file names, identifiers and truncated labels
        // into real words, which is precisely the text a click has to match.
        req.usesLanguageCorrection = NO;

        // Explicit, because the default is 1/32 of the image height — about 90
        // px on a Retina capture, which is taller than any label on screen and
        // would find nothing at all. This is roughly a 9 pt label at 2x.
        req.minimumTextHeight = 0.008f;

        VNImageRequestHandler *handler =
            [[VNImageRequestHandler alloc] initWithCGImage:img options:@{}];
        NSError *err = nil;
        BOOL ok = [handler performRequests:@[req] error:&err];
        CGImageRelease(img);
        if (!ok) return NULL;

        NSMutableString *out = [NSMutableString string];
        int emitted = 0;
        for (VNRecognizedTextObservation *obs in req.results) {
            if (emitted >= max_items) break;

            VNRecognizedText *best = [[obs topCandidates:1] firstObject];
            if (best == nil || best.confidence < kMinConfidence) continue;

            NSString *text = [best.string stringByTrimmingCharactersInSet:
                [NSCharacterSet whitespaceAndNewlineCharacterSet]];
            if (text.length == 0) continue;

            // Vision normalises to 0-1 with the origin at the BOTTOM left;
            // every other coordinate in this program has it at the top left.
            // Flipping here rather than in Go keeps the one place that knows
            // about Vision's convention next to the call that established it.
            CGRect bb = obs.boundingBox;
            int px = (int)lround(bb.origin.x * (double)w);
            int py = (int)lround((1.0 - bb.origin.y - bb.size.height) * (double)h);
            int pw = (int)lround(bb.size.width * (double)w);
            int ph = (int)lround(bb.size.height * (double)h);

            [out appendFormat:@"%@\x1f%d\x1f%d\x1f%d\x1f%d\x1e", text, px, py, pw, ph];
            emitted++;
        }

        const char *utf8 = [out UTF8String];
        return strdup(utf8 ? utf8 : "");
    }
}
