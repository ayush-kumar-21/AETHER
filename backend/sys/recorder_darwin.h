#ifndef AETHER_RECORDER_H
#define AETHER_RECORDER_H

// Opens a capture stream on the primary display at the given frame rate.
// Returns 0 on success, non-zero when the stream could not be started.
int aether_recorder_start(int fps);

// Closes the stream. Safe to call when no stream is open.
void aether_recorder_stop(void);

// Copies the newest frame into a freshly malloc'd RGBA buffer, or returns NULL
// when no frame has arrived yet. The caller owns the buffer and must free it.
unsigned char *aether_recorder_latest(int *px_w, int *px_h, int *pt_w, int *pt_h);

#endif
