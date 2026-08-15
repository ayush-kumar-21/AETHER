// Primary-display capture, declared for cgo. Body in screen.m.
//
// Returns malloc'd RGBA that the caller must free, and reports both the pixel
// size and the logical point size — the two differ on a Retina display and
// conflating them is what puts every click at twice the intended offset.
unsigned char *aether_capture_screen(int *px_w, int *px_h, int *pt_w, int *pt_h);
