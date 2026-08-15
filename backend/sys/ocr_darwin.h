// On-device text detection over a captured frame, declared for cgo. Body in
// ocr.m.
//
// Takes the RGBA buffer aether_capture_screen already produced — no second
// capture, no round trip through PNG — and returns a malloc'd, NUL-terminated
// record list the caller must free:
//
//     text \x1f x \x1f y \x1f w \x1f h \x1e   (repeated)
//
// Coordinates are captured *pixels*, origin top-left. Converting to logical
// points needs the display scale, which only the Go side knows.
//
// Returns NULL when the request itself failed, and an empty string when it ran
// and found no text — the caller has to tell those apart.
char *aether_detect_text(const unsigned char *rgba, int w, int h, int max_items);
