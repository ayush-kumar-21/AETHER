import Cocoa
import FlutterMacOS

@main
class AppDelegate: FlutterAppDelegate {
  /// Must be false. Automation's first act is to order the command bar out so
  /// it stays out of its own screenshots, and AppKit runs this check on
  /// `orderOut:` as well as on a real close. With the bar as the only window,
  /// returning true quit the app the instant any task was classified as
  /// automation — taking the backend child process with it.
  override func applicationShouldTerminateAfterLastWindowClosed(_ sender: NSApplication) -> Bool {
    return false
  }

  override func applicationSupportsSecureRestorableState(_ app: NSApplication) -> Bool {
    return true
  }
}
