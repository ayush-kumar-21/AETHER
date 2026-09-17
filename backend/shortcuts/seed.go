package shortcuts

// The shipped shortcut table.
//
// Vendored rather than fetched. The data is static — these combinations have
// not moved in a decade — so a runtime download would buy nothing and cost
// three things that matter here: it would make the agent's behaviour depend on
// a web page being up, it would put unreviewed text into a prompt that drives
// the user's keyboard, and it would make a bad row impossible to catch in
// review. Every row below was checked against the vendor's own documentation
// (Apple HT201236 / support.apple.com/102650 and support.apple.com/guide/safari,
// Microsoft's "Keyboard shortcuts in Windows", "...in Word" and "...in Excel",
// Google's Chrome Help keyboard-shortcuts page, and help.gnome.org's
// shell-keyboard-shortcuts) and then written out by hand in the dispatcher's
// own syntax.
//
// An app-specific row (Word, Excel, Chrome, Safari, Finder) names the app in
// Does, the same way the original Finder rows already did — there is no
// per-app field, so that sentence is the only thing standing between the
// model and pressing an Excel chord with a browser in front. Two real
// constraints shaped what could go in at all:
//
//   - The table is flat per platform, one entry per chord (see
//     TestNoDuplicateChordsWithinAPlatform) — a chord already claimed by one
//     app is not available to another, no matter how well documented the
//     second binding is. Several genuine Word/Excel shortcuts lost this way
//     were dropped rather than double-booked; where the vendor also
//     documents a Ctrl-based alternative for Mac (several Excel commands
//     do), that alternative was used instead to dodge the collision, and
//     that substitution is called out per row below.
//   - Only keys sys.AvailableKeys actually knows how to press belong here
//     (see TestEverySeededKeyCanActuallyBePressed) — no bracket, semicolon,
//     quote or backtick keys exist in that table today, which is why, for
//     instance, Excel's Insert Date (Ctrl+;) and Word's real indent
//     shortcuts that use them could not be included. A few more were left
//     out even though every key exists and the vendor page lists them,
//     because the OS is known to intercept the same chord first on a
//     default install (bare F11 for Mission Control's Show Desktop, Ctrl+
//     Space for the input-source switcher) — a shortcut that sometimes does
//     something else entirely is worse than no shortcut.
//
// SeedVersion must be bumped whenever this table changes; the store re-seeds
// when the version it finds on disk is older. Without it a user who upgraded
// would keep whatever was seeded on first run forever.
const SeedVersion = 2

// Keys are written exactly as the dispatcher parses them — lowercase names
// joined by "+", modifiers first. A shortcut naming a key sys.AvailableKeys
// does not have is not a shortcut, it is a step that fails; TestEverySeededKeyCanActuallyBePressed
// is what stops one being added.
var seed = []Shortcut{
	// ---------------------------------------------------------------- macOS
	{"Darwin", "cmd+c", "copy the selection", "clipboard"},
	{"Darwin", "cmd+x", "cut the selection", "clipboard"},
	{"Darwin", "cmd+v", "paste the clipboard", "clipboard"},
	{"Darwin", "cmd+shift+v", "paste and match the surrounding style", "clipboard"},
	{"Darwin", "cmd+z", "undo the last action", "edit"},
	{"Darwin", "cmd+shift+z", "redo the undone action", "edit"},
	{"Darwin", "cmd+a", "select everything", "edit"},
	{"Darwin", "cmd+f", "find within the current document or page", "find"},
	{"Darwin", "cmd+g", "jump to the next find result", "find"},
	{"Darwin", "cmd+s", "save the current document", "document"},
	{"Darwin", "cmd+shift+s", "save as / duplicate", "document"},
	{"Darwin", "cmd+p", "print the current document", "document"},
	{"Darwin", "cmd+n", "new document or window", "document"},
	{"Darwin", "cmd+o", "open a file", "document"},
	{"Darwin", "cmd+w", "close the front window (not the app)", "window"},
	{"Darwin", "cmd+q", "quit the frontmost app entirely", "window"},
	{"Darwin", "cmd+m", "minimise the front window to the Dock", "window"},
	{"Darwin", "cmd+h", "hide the frontmost app", "window"},
	{"Darwin", "cmd+tab", "switch to the next most recent app", "window"},
	{"Darwin", "ctrl+cmd+f", "toggle full screen", "window"},
	{"Darwin", "cmd+space", "open Spotlight search", "system"},
	{"Darwin", "cmd+comma", "open the frontmost app's settings", "system"},
	{"Darwin", "cmd+shift+3", "screenshot the whole screen to a file", "screenshot"},
	{"Darwin", "cmd+shift+4", "screenshot a selected region to a file", "screenshot"},
	{"Darwin", "cmd+shift+5", "open the screenshot and screen-recording tools", "screenshot"},
	{"Darwin", "cmd+ctrl+q", "lock the screen", "system"},
	{"Darwin", "cmd+shift+n", "new folder in Finder", "files"},
	{"Darwin", "cmd+shift+g", "go to a folder by typing its path in Finder", "files"},
	{"Darwin", "cmd+shift+period", "show hidden files in Finder", "files"},
	{"Darwin", "cmd+delete", "move the selection to the Trash", "files"},
	{"Darwin", "cmd+shift+delete", "empty the Trash", "files"},
	{"Darwin", "cmd+i", "get info on the selected file", "files"},
	{"Darwin", "cmd+t", "new tab", "browser"},
	{"Darwin", "cmd+shift+t", "reopen the last closed tab", "browser"},
	{"Darwin", "cmd+l", "focus the address bar", "browser"},
	{"Darwin", "cmd+r", "reload the page", "browser"},
	{"Darwin", "ctrl+tab", "next tab", "browser"},
	{"Darwin", "ctrl+shift+tab", "previous tab", "browser"},
	{"Darwin", "cmd+equal", "zoom in", "view"},
	{"Darwin", "cmd+minus", "zoom out", "view"},
	{"Darwin", "cmd+0", "reset zoom to actual size", "view"},
	{"Darwin", "cmd+up", "move the cursor to the start of the document", "navigation"},
	{"Darwin", "cmd+down", "move the cursor to the end of the document", "navigation"},
	{"Darwin", "cmd+left", "move the cursor to the start of the line", "navigation"},
	{"Darwin", "cmd+right", "move the cursor to the end of the line", "navigation"},
	{"Darwin", "escape", "dismiss a dialog, menu or sheet without acting", "dialog"},
	{"Darwin", "enter", "confirm the focused button in a dialog", "dialog"},

	// System-wide text editing (Apple HT201236 / support.apple.com/102650).
	// Bold/underline only — Italic is Cmd+I, already claimed by Finder's
	// "get info" above, and a chord cannot mean two things.
	{"Darwin", "cmd+b", "make the selection bold", "format"},
	{"Darwin", "cmd+u", "underline the selection", "format"},
	{"Darwin", "cmd+k", "add a link to the selection", "format"},
	{"Darwin", "option+delete", "delete the word to the left of the cursor", "edit"},
	{"Darwin", "ctrl+cmd+d", "show or hide the definition of the selected word", "edit"},

	// Finder (support.apple.com/102650). Cmd+Up/Down for document start/end
	// and Cmd+Delete for Trash are already covered above.
	{"Darwin", "cmd+d", "duplicate the selected files", "files"},
	{"Darwin", "cmd+y", "use Quick Look to preview the selected files", "files"},
	{"Darwin", "cmd+1", "view the Finder window as icons", "view"},
	{"Darwin", "cmd+2", "view the Finder window as a list", "view"},
	{"Darwin", "cmd+3", "view the Finder window in columns", "view"},
	{"Darwin", "cmd+option+n", "create a new Smart Folder in Finder", "files"},

	// Word (Microsoft's "Keyboard shortcuts in Word", Mac section). Save,
	// Save As, Print, Find and New are already covered by the generic
	// document rows above. Cmd+I for Italic, Cmd+L/Cmd+R for align
	// left/right, and the font-size pair (Cmd+Shift+</>) collide with rows
	// already claimed elsewhere and were dropped rather than double-booked.
	{"Darwin", "cmd+shift+x", "strikethrough the selection in Word", "format"},
	{"Darwin", "cmd+shift+minus", "make the selection superscript in Word", "format"},
	{"Darwin", "shift+f3", "cycle the capitalisation of the selection in Word", "edit"},
	{"Darwin", "cmd+e", "centre the paragraph in Word", "format"},
	{"Darwin", "cmd+j", "justify the paragraph in Word", "format"},
	{"Darwin", "cmd+option+a", "insert a comment in Word", "document"},
	{"Darwin", "cmd+option+f", "insert a footnote in Word", "document"},
	{"Darwin", "ctrl+h", "find and replace in Word", "find"},
	{"Darwin", "cmd+option+g", "go to a specific page in Word", "navigation"},
	{"Darwin", "f7", "check spelling and grammar in Word", "edit"},
	{"Darwin", "cmd+shift+l", "start a bulleted list in Word", "edit"},
	{"Darwin", "cmd+return", "insert a page break in Word", "document"},
	{"Darwin", "cmd+shift+e", "toggle Track Changes in Word", "edit"},
	{"Darwin", "ctrl+shift+m", "increase the paragraph's indent in Word", "format"},
	{"Darwin", "cmd+shift+m", "decrease the paragraph's indent in Word", "format"},

	// Excel (Microsoft's "Keyboard shortcuts in Excel", Mac section). Bold
	// and Underline are the system-wide rows above; Cmd+D fill-down, Cmd+R
	// fill-right, Cmd+1 Format Cells, Cmd+T create-table and Cmd+Shift+T
	// AutoSum all collide with rows claimed elsewhere (Finder duplicate,
	// browser reload, Finder icon view, browser new tab, browser reopen
	// tab) — used the Ctrl-based Mac alternative Microsoft documents for
	// each instead. F11 alone (create a chart) was dropped: it is Mission
	// Control's Show Desktop key on a default Mac.
	{"Darwin", "shift+f11", "insert a new worksheet in Excel", "document"},
	{"Darwin", "ctrl+d", "fill down: copy the top cell into the selected range in Excel", "edit"},
	{"Darwin", "ctrl+r", "fill right: copy the left cell into the selected range in Excel", "edit"},
	{"Darwin", "ctrl+shift+equal", "insert blank cells, shifting the rest, in Excel", "edit"},
	{"Darwin", "ctrl+minus", "delete the selected cells in Excel", "edit"},
	{"Darwin", "ctrl+1", "open the Format Cells dialog in Excel", "dialog"},
	{"Darwin", "shift+f2", "insert a note on the selected cell in Excel", "document"},
	{"Darwin", "ctrl+l", "define a named range in Excel", "document"},
	{"Darwin", "ctrl+option+f9", "recalculate every open workbook in Excel", "document"},
	{"Darwin", "shift+space", "select the entire row in Excel", "edit"},
	{"Darwin", "ctrl+t", "create a table from the selected range in Excel", "edit"},
	{"Darwin", "cmd+shift+f", "apply or remove AutoFilter in Excel", "edit"},

	// Chrome (Google's Chrome Help keyboard-shortcuts page). New Incognito
	// window (Cmd+Shift+N) collides with Finder's new-folder chord above and
	// was dropped rather than double-booked.
	{"Darwin", "cmd+option+i", "open Developer Tools in Chrome", "browser"},
	{"Darwin", "cmd+option+u", "view the page source in Chrome", "browser"},
	{"Darwin", "cmd+shift+j", "open the Downloads page in Chrome", "browser"},
	{"Darwin", "cmd+option+b", "open the Bookmarks manager in Chrome", "browser"},

	// Safari (support.apple.com/guide/safari). Tab overview (Shift-Cmd-\)
	// needs a backslash key sys.AvailableKeys does not have, so it was left
	// out rather than mis-bound to a nearby key.
	{"Darwin", "ctrl+cmd+2", "show or hide the Reading List sidebar in Safari", "browser"},

	// -------------------------------------------------------------- Windows
	{"Windows", "ctrl+c", "copy the selection", "clipboard"},
	{"Windows", "ctrl+x", "cut the selection", "clipboard"},
	{"Windows", "ctrl+v", "paste the clipboard", "clipboard"},
	{"Windows", "ctrl+z", "undo the last action", "edit"},
	{"Windows", "ctrl+y", "redo the undone action", "edit"},
	{"Windows", "ctrl+a", "select everything", "edit"},
	{"Windows", "ctrl+f", "find within the current document or page", "find"},
	{"Windows", "ctrl+s", "save the current document", "document"},
	{"Windows", "ctrl+p", "print the current document", "document"},
	{"Windows", "ctrl+n", "new document or window", "document"},
	{"Windows", "ctrl+o", "open a file", "document"},
	{"Windows", "alt+f4", "close the active window", "window"},
	{"Windows", "ctrl+f4", "close the active document within an app", "window"},
	{"Windows", "alt+tab", "switch between open windows", "window"},
	{"Windows", "win+d", "show or hide the desktop", "window"},
	{"Windows", "win+m", "minimise every window", "window"},
	{"Windows", "win+left", "snap the window to the left half", "window"},
	{"Windows", "win+right", "snap the window to the right half", "window"},
	{"Windows", "win+up", "maximise the window", "window"},
	{"Windows", "win+e", "open File Explorer", "files"},
	{"Windows", "ctrl+shift+n", "new folder in File Explorer", "files"},
	{"Windows", "delete", "move the selection to the Recycle Bin", "files"},
	{"Windows", "shift+delete", "delete the selection permanently", "files"},
	{"Windows", "win", "open the Start menu", "system"},
	{"Windows", "win+r", "open the Run dialog", "system"},
	{"Windows", "win+l", "lock the computer", "system"},
	{"Windows", "win+i", "open Settings", "system"},
	{"Windows", "ctrl+shift+escape", "open Task Manager", "system"},
	{"Windows", "print_screen", "screenshot the whole screen", "screenshot"},
	{"Windows", "win+shift+s", "screenshot a selected region", "screenshot"},
	{"Windows", "win+ctrl+d", "create a virtual desktop", "window"},
	{"Windows", "win+ctrl+left", "switch to the virtual desktop on the left", "window"},
	{"Windows", "win+ctrl+right", "switch to the virtual desktop on the right", "window"},
	{"Windows", "ctrl+t", "new tab", "browser"},
	{"Windows", "ctrl+shift+t", "reopen the last closed tab", "browser"},
	{"Windows", "ctrl+l", "focus the address bar", "browser"},
	{"Windows", "ctrl+r", "reload the page", "browser"},
	{"Windows", "ctrl+tab", "next tab", "browser"},
	{"Windows", "ctrl+equal", "zoom in", "view"},
	{"Windows", "ctrl+minus", "zoom out", "view"},
	{"Windows", "ctrl+0", "reset zoom to actual size", "view"},
	{"Windows", "home", "move the cursor to the start of the line", "navigation"},
	{"Windows", "end", "move the cursor to the end of the line", "navigation"},
	{"Windows", "ctrl+home", "move the cursor to the start of the document", "navigation"},
	{"Windows", "ctrl+end", "move the cursor to the end of the document", "navigation"},
	{"Windows", "escape", "dismiss a dialog or menu without acting", "dialog"},
	{"Windows", "enter", "confirm the focused button in a dialog", "dialog"},

	// Bold/Italic/Underline: the one Office/text-editing convention confident
	// enough to add without a Windows-specific vendor pass of its own — it is
	// the same chord Microsoft documents for Word on Windows as on Mac.
	// Deeper Word/Excel/browser parity for Windows needs that pass and was
	// deliberately left for later rather than guessed.
	{"Windows", "ctrl+b", "make the selection bold", "format"},
	{"Windows", "ctrl+i", "make the selection italic", "format"},
	{"Windows", "ctrl+u", "underline the selection", "format"},

	// ---------------------------------------------------------------- Linux
	{"Linux", "ctrl+c", "copy the selection", "clipboard"},
	{"Linux", "ctrl+x", "cut the selection", "clipboard"},
	{"Linux", "ctrl+v", "paste the clipboard", "clipboard"},
	{"Linux", "ctrl+shift+c", "copy in a terminal", "clipboard"},
	{"Linux", "ctrl+shift+v", "paste in a terminal", "clipboard"},
	{"Linux", "ctrl+z", "undo the last action", "edit"},
	{"Linux", "ctrl+a", "select everything", "edit"},
	{"Linux", "ctrl+f", "find within the current document or page", "find"},
	{"Linux", "ctrl+s", "save the current document", "document"},
	{"Linux", "ctrl+p", "print the current document", "document"},
	{"Linux", "ctrl+n", "new document or window", "document"},
	{"Linux", "ctrl+o", "open a file", "document"},
	{"Linux", "ctrl+w", "close the current tab or document", "window"},
	{"Linux", "ctrl+q", "quit the application", "window"},
	{"Linux", "alt+f4", "close the active window", "window"},
	{"Linux", "alt+tab", "switch between open windows", "window"},
	{"Linux", "super", "open the Activities overview", "system"},
	{"Linux", "super+a", "show the list of applications", "system"},
	{"Linux", "super+l", "lock the screen", "system"},
	{"Linux", "super+tab", "switch between windows", "window"},
	{"Linux", "alt+f2", "open the run-a-command dialog", "system"},
	{"Linux", "ctrl+alt+t", "open a terminal", "system"},
	{"Linux", "ctrl+alt+delete", "show the power-off dialog", "system"},
	{"Linux", "print_screen", "launch the screenshot tool", "screenshot"},
	{"Linux", "alt+print_screen", "screenshot the focused window", "screenshot"},
	{"Linux", "shift+print_screen", "screenshot the entire screen", "screenshot"},
	{"Linux", "super+page_up", "switch to the previous workspace", "window"},
	{"Linux", "super+page_down", "switch to the next workspace", "window"},
	{"Linux", "ctrl+t", "new tab", "browser"},
	{"Linux", "ctrl+shift+t", "reopen the last closed tab", "browser"},
	{"Linux", "ctrl+l", "focus the address bar", "browser"},
	{"Linux", "ctrl+r", "reload the page", "browser"},
	{"Linux", "ctrl+equal", "zoom in", "view"},
	{"Linux", "ctrl+minus", "zoom out", "view"},
	{"Linux", "home", "move the cursor to the start of the line", "navigation"},
	{"Linux", "end", "move the cursor to the end of the line", "navigation"},
	{"Linux", "escape", "dismiss a dialog or menu without acting", "dialog"},
	{"Linux", "enter", "confirm the focused button in a dialog", "dialog"},

	// Same convention as the Windows block above — LibreOffice and GTK/Qt
	// text widgets honour it too. Deeper parity left for later.
	{"Linux", "ctrl+b", "make the selection bold", "format"},
	{"Linux", "ctrl+i", "make the selection italic", "format"},
	{"Linux", "ctrl+u", "underline the selection", "format"},
}
