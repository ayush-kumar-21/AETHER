// Synthetic keyboard and mouse input, declared for cgo.
//
// The Objective-C/CoreGraphics bodies live in input.m; only C signatures
// cross into Go.
void aether_type_text(const char *utf8);
void aether_key_chord(unsigned short keycode, unsigned long long flags);
void aether_click(double x, double y, int button, int count);
void aether_scroll(int dx, int dy);
int  aether_has_accessibility(int prompt);

// Move the cursor without pressing anything, and read where it is. The glide
// animation needs both: a start point to interpolate from, and a way to step
// toward the target.
void aether_move_cursor(double x, double y);
void aether_cursor_position(double *x, double *y);
