import Cocoa
import FlutterMacOS
import XCTest

class RunnerTests: XCTestCase {

  /// The command bar is hidden with `orderOut:` for the whole of every
  /// automation run, and AppKit treats that as the last window closing. If this
  /// ever returns true again, Aether quits the moment it is asked to automate.
  func testSurvivesHavingItsOnlyWindowHidden() {
    XCTAssertFalse(
      AppDelegate().applicationShouldTerminateAfterLastWindowClosed(NSApp),
      "hiding the bar for automation must not terminate the app")
  }

}
