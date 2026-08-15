package syscmd

// The shipped system-command table.
//
// Vendored rather than fetched, for the same reason package shortcuts is: the
// data barely moves, a runtime download would make the agent's behaviour
// depend on a web page staying up, and it would put unreviewed text into a
// string the dispatcher actually executes. Every row was checked against the
// vendor's own documentation or long-standing, still-current platform
// behaviour, then written out by hand in the exact shell dialect
// dispatch/shell.go invokes: /bin/sh on Darwin and Linux, cmd.exe on Windows
// (see shell_unix.go / shell_windows.go).
//
// Two hard rules every row here follows:
//
//  1. No sudo, and nothing else that can block on an interactive prompt.
//     dispatch/shell.go sets cmd.Stdin = nil — see the comment there — so a
//     command waiting on a password or a [y/n] would not hang briefly, it
//     would sit until ShellTimeout (120s) and then report a timeout that looks
//     like the command itself failed.
//  2. No unscoped destructive filesystem writes — no bare `rm -rf` with a
//     placeholder standing for the path. A wrong substitution there is not a
//     failed step, it is data loss. Where the underlying action is genuinely
//     destructive (emptying the Trash, clearing the Recycle Bin, force-quitting
//     an app), the command itself is still a well-known, narrowly-scoped one —
//     and it still passes through the same confirmation gate as any other
//     shell step regardless of what this table says about it.
//
// SeedVersion exists for symmetry with package shortcuts' store, in case a
// database-backed override is ever added here too; nothing reads it yet, and
// this package has no store of its own — see the ponytail note in syscmd.go's
// package comment.
const SeedVersion = 1

var seed = []Command{
	// ---------------------------------------------------------------- macOS
	//
	// The x-apple.systempreferences pane identifiers below have been stable
	// since System Preferences and still route to the matching pane under
	// System Settings (Ventura onward); Apple does not publish a canonical
	// list, so these are drawn from long-running, still-current community
	// documentation rather than a single vendor page — worth a spot check if
	// a future macOS release ever renames a pane.
	{"Darwin", "open x-apple.systempreferences:com.apple.preference.security",
		"open Privacy & Security settings", "settings"},
	{"Darwin", "open x-apple.systempreferences:com.apple.preferences.softwareupdate",
		"open Software Update settings", "settings"},
	{"Darwin", "open x-apple.systempreferences:com.apple.preference.network",
		"open Network settings", "settings"},
	{"Darwin", "open x-apple.systempreferences:com.apple.preference.displays",
		"open Displays settings", "settings"},
	{"Darwin", "open x-apple.systempreferences:com.apple.preference.sound",
		"open Sound settings", "settings"},
	{"Darwin", "open x-apple.systempreferences:com.apple.preference.trackpad",
		"open Trackpad settings", "settings"},
	{"Darwin", "open x-apple.systempreferences:com.apple.preference.keyboard",
		"open Keyboard settings", "settings"},
	{"Darwin", "open x-apple.systempreferences:com.apple.preferences.Bluetooth",
		"open Bluetooth settings", "settings"},
	{"Darwin", "open x-apple.systempreferences:com.apple.preference.notifications",
		"open Notifications settings", "settings"},
	{"Darwin", "open x-apple.systempreferences:com.apple.preferences.AppleIDPrefPane",
		"open Apple ID settings", "settings"},

	{"Darwin", "pmset -g batt", "check battery charge and power source", "power"},
	{"Darwin", "caffeinate -t <seconds>",
		"keep the Mac awake for a number of seconds (blocks until done, capped by the shell timeout)", "power"},

	{"Darwin", "df -h", "show disk space used and free on every volume", "disk"},
	{"Darwin", "diskutil list", "list disks and volumes", "disk"},
	{"Darwin", "du -sh <path>", "show the total size of a folder", "disk"},

	{"Darwin", "ipconfig getifaddr en0",
		"get this Mac's IPv4 address (en0 is usually Wi-Fi, but not on every Mac)", "network"},
	{"Darwin", "networksetup -getairportnetwork en0", "show the current Wi-Fi network name", "network"},
	{"Darwin", "ping -c 3 <host>", "check network connectivity to a host", "network"},

	{"Darwin", "sw_vers", "show the macOS product name and version", "system"},
	{"Darwin", "sysctl -n hw.memsize", "show total installed memory in bytes", "system"},
	{"Darwin", "system_profiler SPHardwareDataType", "show hardware details: model, chip, memory", "system"},
	{"Darwin", "top -l 1 -n 5 -o cpu", "show the top CPU-consuming processes right now", "system"},

	{"Darwin", `killall "<AppName>"`, "force-quit an app by its process name", "process"},
	{"Darwin", `pkill -f "<pattern>"`, "kill every process whose command line matches a pattern", "process"},

	{"Darwin", `printf '%s' "<text>" | pbcopy`, "put text onto the clipboard", "clipboard"},
	{"Darwin", "pbpaste", "print the current clipboard contents", "clipboard"},

	{"Darwin", "screencapture -x <path>", "take a screenshot to a file, silently, no delay", "screenshot"},

	{"Darwin", `osascript -e 'tell application "Finder" to empty trash'`, "empty the Trash", "files"},
	{"Darwin", "osascript -e 'set volume output volume <0-100>'", "set the system volume to a percentage", "media"},
	{"Darwin", `osascript -e 'tell application "System Events" to tell appearance preferences to set dark mode to true'`,
		"turn on dark mode", "display"},
	{"Darwin", `osascript -e 'tell application "System Events" to tell appearance preferences to set dark mode to false'`,
		"turn off dark mode", "display"},

	// -------------------------------------------------------------- Windows
	//
	// PowerShell rather than the older wmic/net family throughout: wmic is
	// deprecated and removed on newer Windows builds, PowerShell 5.1 ships on
	// every supported Windows version and cmd.exe can invoke it directly.
	{"Windows", "start ms-settings:", "open the Settings home page", "settings"},
	{"Windows", "start ms-settings:network", "open Network & Internet settings", "settings"},
	{"Windows", "start ms-settings:bluetooth", "open Bluetooth settings", "settings"},
	{"Windows", "start ms-settings:display", "open Display settings", "settings"},
	{"Windows", "start ms-settings:personalization-background", "open Background personalization settings", "settings"},
	{"Windows", "start ms-settings:appsfeatures", "open the installed apps list", "settings"},
	{"Windows", "start ms-settings:windowsupdate", "open Windows Update settings", "settings"},
	{"Windows", "start ms-settings:privacy", "open Privacy settings", "settings"},
	{"Windows", "start ms-settings:powersleep", "open Power & Sleep settings", "settings"},
	{"Windows", "start ms-settings:sound", "open Sound settings", "settings"},

	{"Windows", "shutdown /s /t 0", "shut down immediately", "power"},
	{"Windows", "shutdown /r /t 0", "restart immediately", "power"},
	{"Windows", "shutdown /l", "sign out the current user", "power"},
	{"Windows", "shutdown /a", "cancel a shutdown or restart that was scheduled with a delay", "power"},

	{"Windows", `powershell -Command "Get-Volume"`, "show disk space used and free on every volume", "disk"},
	{"Windows", `powershell -Command "Clear-RecycleBin -Force"`, "empty the Recycle Bin", "files"},
	{"Windows", `explorer "<path>"`, "open File Explorer at a specific folder", "files"},

	{"Windows", "ping <host>", "check network connectivity to a host", "network"},
	{"Windows", `powershell -Command "Get-NetIPAddress -AddressFamily IPv4 | Select-Object IPAddress"`,
		"list this machine's IPv4 addresses", "network"},

	{"Windows", `powershell -Command "Get-ComputerInfo | Select-Object WindowsProductName,OsVersion"`,
		"show the Windows edition and version", "system"},
	{"Windows", `powershell -Command "(Get-WmiObject Win32_Battery).EstimatedChargeRemaining"`,
		"check battery percentage (laptops only)", "power"},
	{"Windows", `powershell -Command "Get-Process | Sort-Object CPU -Descending | Select-Object -First 5"`,
		"show the top CPU-consuming processes right now", "system"},

	{"Windows", `taskkill /IM <name>.exe /F`, "force-close an app by its process name", "process"},

	{"Windows", `powershell -Command "Get-Clipboard"`, "print the current clipboard contents", "clipboard"},
	{"Windows", `powershell -Command "Set-Clipboard -Value '<text>'"`, "put text onto the clipboard", "clipboard"},

	{"Windows",
		`powershell -Command "Set-ItemProperty -Path 'HKCU:\Software\Microsoft\Windows\CurrentVersion\Themes\Personalize' -Name AppsUseLightTheme -Value 0"`,
		"switch to dark mode", "display"},
	{"Windows",
		`powershell -Command "Set-ItemProperty -Path 'HKCU:\Software\Microsoft\Windows\CurrentVersion\Themes\Personalize' -Name AppsUseLightTheme -Value 1"`,
		"switch to light mode", "display"},

	// ---------------------------------------------------------------- Linux
	//
	// A much smaller set than the other two platforms, and honestly so: the
	// automation core in this repo (package sys) is macOS-only today, desktop
	// tooling on Linux is genuinely fragmented across GNOME/KDE and X11/Wayland,
	// and a command that looks right but is not installed on the machine
	// running it is worse than no suggestion. What is here is either portable
	// across any distro (uname, df, free, lsblk, systemctl) or GNOME-specific
	// and marked as such — matching the same assumption the Linux keyboard
	// shortcuts already make (the "super" key opening Activities is a GNOME
	// behaviour, not a universal one). Clipboard tools (xclip / wl-clipboard)
	// are deliberately left out: neither ships by default on most distros, and
	// a command nobody can actually run erodes trust in the rest of the table.
	{"Linux", "xdg-open <url-or-path>",
		"open a URL or file with its default application — this platform has no built-in launch action, this is the way", "files"},
	{"Linux", "df -h", "show disk space used and free on every volume", "disk"},
	{"Linux", "free -h", "show memory used and free", "system"},
	{"Linux", "lsblk", "list disks and their partitions", "disk"},
	{"Linux", "uname -a", "show the kernel and OS version", "system"},
	{"Linux", "nmcli device wifi list", "list nearby Wi-Fi networks (needs NetworkManager)", "network"},
	{"Linux", "nmcli general status", "show network connection status (needs NetworkManager)", "network"},
	{"Linux", "systemctl reboot", "restart the machine (needs systemd)", "power"},
	{"Linux", "systemctl poweroff", "shut down the machine (needs systemd)", "power"},
	{"Linux", "gsettings set org.gnome.desktop.interface color-scheme 'prefer-dark'",
		"turn on dark mode (GNOME only)", "display"},
	{"Linux", "gsettings set org.gnome.desktop.interface color-scheme 'prefer-light'",
		"turn off dark mode (GNOME only)", "display"},
	{"Linux", "gnome-screenshot -f <path>", "take a screenshot to a file (GNOME only)", "screenshot"},
}
