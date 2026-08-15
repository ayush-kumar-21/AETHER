// Global kill-switch hotkey and media keys, declared for cgo. Body in
// killswitch.m.

// Start a listen-only event tap watching for the emergency-stop chord.
// Returns 1 when the tap was created, 0 when the OS refused it (which means
// Input Monitoring / Accessibility has not been granted).
int aether_start_killswitch(unsigned short keycode, unsigned long long flags);

// Stop the tap and let its run loop thread exit.
void aether_stop_killswitch(void);

// Post a media key (play/pause, next, previous). These are NX system-defined
// events rather than ordinary virtual keycodes, which is why they cannot go
// through aether_key_chord.
void aether_media_key(int nx_keytype);
