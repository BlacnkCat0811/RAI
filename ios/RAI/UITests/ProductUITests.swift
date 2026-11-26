import XCTest

@MainActor
final class ProductUITests: XCTestCase {
  private let privateRoot = "/tmp/rai-p6-native-acceptance"
  private var app: XCUIApplication!
  private var timings: [String: Double] = [:]
  private func launchApp(expectHomeHero: Bool = true, accessibility: Bool = false) throws {
    continueAfterFailure = false
    XCTAssertTrue(
      FileManager.default.fileExists(atPath: privateRoot + "/config-app.json"),
      "Start the isolated P6 host and synthetic driver first")
    app = XCUIApplication()
    app.launchEnvironment["RAI_SYNTHETIC_ACCEPTANCE"] = "1"
    app.launchEnvironment["RAI_ACCEPTANCE_CONFIG"] = privateRoot + "/config-app.json"
    app.launchArguments = ["-AppleLanguages", "(zh-Hans)", "-AppleLocale", "zh_CN"]
    if accessibility {
      app.launchArguments += ["-UIPreferredContentSizeCategoryName", "UICTContentSizeCategoryAccessibilityXXXL", "-AppleInterfaceStyle", "Dark"]
    }
    let launchStart = Date()
    app.launch()
    let ready = expectHomeHero ? "home.hero" : "screen.home"
    guard element(ready).waitForExistence(timeout: 60) else {
      throw UIFlowFailure.missing(ready + " after live API bootstrap")
    }
    timings["process_launch_to_live_home_ms"] = Date().timeIntervalSince(launchStart) * 1000
  }
  private func element(_ id: String) -> XCUIElement {
    app.descendants(matching: .any).matching(identifier: id).firstMatch
  }
  private func tap(_ id: String) throws {
    let e = element(id)
    guard e.waitForExistence(timeout: 15) else { throw UIFlowFailure.missing(id) }
    let ready = XCTNSPredicateExpectation(
      predicate: NSPredicate(format: "enabled == true"), object: e)
    guard XCTWaiter.wait(for: [ready], timeout: 20) == .completed else {
      throw UIFlowFailure.disabled(id)
    }
    for _ in 0..<5 where !e.isHittable { app.swipeUp() }
    guard e.isHittable else { throw UIFlowFailure.missing(id + ": not hittable") }
    let start = Date()
    e.tap()
    timings["tap_" + id + "_ms"] = Date().timeIntervalSince(start) * 1000
  }
  private func tab(_ title: String) {
    let start = Date()
    app.tabBars.buttons[title].tap()
    timings["tab_" + title + "_ms"] = Date().timeIntervalSince(start) * 1000
  }
  private func scroll(_ screen: String, up: Bool = true) {
    // Use the content margin so large button labels do not own the gesture.
    let view = app.scrollViews.matching(identifier: screen).firstMatch
    let start = view.coordinate(withNormalizedOffset: CGVector(dx: 0.98, dy: up ? 0.80 : 0.20))
    let end = view.coordinate(withNormalizedOffset: CGVector(dx: 0.98, dy: up ? 0.20 : 0.80))
    start.press(forDuration: 0.05, thenDragTo: end)
  }
  private func auditVisibleText() throws {
    do {
      try app.performAccessibilityAudit(for: .textClipped)
    } catch let error as NSError
      where error.domain == "com.apple.xcode.xctest.accessibilityAudit" && error.code == -56
    {
      // A busy simulator can time out before producing any audit result.
      // Retry that infrastructure error once; clipping findings are not ignored.
      try app.performAccessibilityAudit(for: .textClipped)
    }
  }
  private func screen(_ name: String) throws {
    let shot = app.screenshot()
    let attachment = XCTAttachment(screenshot: shot)
    attachment.name = "P6-" + name
    attachment.lifetime = .keepAlways
    add(attachment)
    let directory = URL(fileURLWithPath: privateRoot).appendingPathComponent("screens")
      .appendingPathComponent(
        ProcessInfo.processInfo.environment["SIMULATOR_MODEL_IDENTIFIER"] ?? "simulator")
    try FileManager.default.createDirectory(at: directory, withIntermediateDirectories: true)
    try shot.pngRepresentation.write(to: directory.appendingPathComponent(name + ".png"))
    try JSONSerialization.data(
      withJSONObject: [
        "scope": "simulator UI automation; includes XCTest overhead", "timings": timings,
      ], options: [.sortedKeys]
    ).write(to: directory.appendingPathComponent("ui-timings.json"))
  }
  func test01NavigationVisualBaselineAndDiagnostics() throws {
    try launchApp()
    try screen("Home")
    tab("运动")
    XCTAssertTrue(element("screen.activities").exists)
    try screen("Activities")
    tab("统计")
    try tap("statistics.analysis")
    XCTAssertTrue(element("screen.analysis").exists)
    try screen("Analysis")
    tab("训练")
    XCTAssertTrue(element("screen.training").exists)
    try screen("Training")
    tab("我的")
    try tap("profile.sync")
    XCTAssertTrue(app.buttons["请求读取权限"].exists)
    tab("首页")
    try tap("home.hero")
    XCTAssertTrue(element("session.edit").waitForExistence(timeout: 10))
    try screen("SessionDetail")
  }
  func test02EditConflictMoveSkipAddRevokeExecutionFeedback() async throws {
    try await freshPlan()
    try launchApp()
    try tap("home.hero")
    try tap("session.edit")
    let value = app.textFields["edit.value"]
    XCTAssertTrue(value.waitForExistence(timeout: 10))
    value.tap()
    value.press(forDuration: 1.2)
    if app.menuItems["全选"].exists { app.menuItems["全选"].tap() }
    let old = value.value as? String ?? ""
    value.typeText(String(repeating: XCUIKeyboardKey.delete.rawValue, count: old.count) + "7100")
    try await concurrentOverride()
    try tap("edit.save")
    XCTAssertTrue(element("edit.review").waitForExistence(timeout: 15))
    XCTAssertEqual(value.value as? String, "7100")
    try screen("Conflict")
    try tap("edit.review")
    try tap("edit.save")
    XCTAssertTrue(element("session.edit").waitForExistence(timeout: 20))
    app.swipeUp()
    try tap("session.revoke")
    app.navigationBars.buttons.firstMatch.tap()
    try tap("home.hero")
    try tap("session.move")
    try tap("edit.nextDay")
    try tap("edit.save")
    XCTAssertTrue(element("session.start").waitForExistence(timeout: 15))
    try tap("session.start")
    XCTAssertTrue(element("execution.complete").waitForExistence(timeout: 15))
    try screen("ExecutionStarted")
    try tap("execution.complete")
    XCTAssertTrue(element("execution.associate").waitForExistence(timeout: 15))
    try tap("execution.associate")
    try tap("associate.candidate")
    XCTAssertTrue(element("feedback.card").waitForExistence(timeout: 15))
    try tap("execution.refresh")
    try screen("Feedback")
    try screen("Execution")
    app.navigationBars.buttons.firstMatch.tap()
    app.navigationBars.buttons.firstMatch.tap()
    tab("训练")
    app.swipeUp()
    try tap("training.add")
    let distance = app.textFields["add.distance"]
    XCTAssertTrue(distance.waitForExistence(timeout: 10))
    distance.tap()
    distance.typeText("3200")
    let duration = app.textFields["add.duration"]
    duration.tap()
    duration.typeText("20")
    try tap("edit.save")
    XCTAssertTrue(element("screen.training").waitForExistence(timeout: 15))
    tab("首页")
    app.swipeDown()
    try tap("home.hero")
    try screen("BeforeSkip")
    try tap("session.skip")
    try screen("Skip")
    try tap("edit.save")
    XCTAssertTrue(element("screen.session").waitForExistence(timeout: 15))
  }
  func test03LaunchAndHomeScrollPerformance() async throws {
    try await freshPlan()
    try launchApp()
    let originalY = element("home.hero").frame.minY
    scroll("screen.home")
    XCTAssertLessThan(element("home.hero").frame.minY, originalY - 20)
    scroll("screen.home", up: false)
    let options = XCTMeasureOptions()
    options.iterationCount = 3
    measure(metrics: [XCTClockMetric(), XCTMemoryMetric(application: app)], options: options) {
      scroll("screen.home")
      scroll("screen.home", up: false)
    }
  }
  func test04AccessibilityLayout() throws {
    try launchApp(accessibility: true)
    tab("我的")
    let flags = element("profile.a11y")
    if !flags.isHittable { app.swipeUp() }
    XCTAssertTrue(flags.waitForExistence(timeout: 10))
    guard flags.label.contains("辅助功能字号") else {
      throw XCTSkip("Run the dedicated matrix with an Accessibility Dynamic Type size")
    }
    XCTAssertTrue(flags.label.contains("动态效果=减弱"), flags.label)
    XCTAssertTrue(flags.label.contains("透明度=降低"), flags.label)
    XCTAssertTrue(flags.label.contains("辅助功能字号"), flags.label)
    tab("首页")
    try auditVisibleText()
    try screen("HomeAccessibility")
    try tap("home.hero")
    try auditVisibleText()
    try screen("SessionDetailAccessibility")
    scroll("screen.session")
    try auditVisibleText()
    try screen("SessionActionsAccessibility")
    app.navigationBars.buttons.firstMatch.tap()
    scroll("screen.home")
    try auditVisibleText()
    try screen("HomeAccessibilityScrolled")
    let weekly = app.staticTexts["近 7 天负荷"].firstMatch
    for _ in 0..<8 {
      if weekly.isHittable { break }
      scroll("screen.home", up: false)
    }
    XCTAssertTrue(
      weekly.isHittable, "Weekly heading must be visible, not only present in the hierarchy")
    try auditVisibleText()
    try screen("WeeklyAccessibility")
    scroll("screen.home")
    try auditVisibleText()
    try screen("WeeklyLoadAccessibility")
    tab("训练")
    try auditVisibleText()
    try screen("TrainingAccessibility")
    tab("运动")
    try auditVisibleText()
    try screen("ActivitiesAccessibility")
    tab("统计")
    try tap("statistics.analysis")
    try auditVisibleText()
    try screen("AnalysisAccessibility")
    scroll("screen.analysis")
    try auditVisibleText()
    try screen("AnalysisTrendAccessibility")
    tab("训练")
    for _ in 0..<6 {
      if element("training.execution").isHittable { break }
      scroll("screen.training")
    }
    try tap("training.execution")
    try auditVisibleText()
    try screen("ExecutionAccessibility")
    scroll("screen.execution")
    try auditVisibleText()
    try screen("FeedbackAccessibility")
  }
  func test05VisualRegressionCandidate() throws {
    try test01NavigationVisualBaselineAndDiagnostics()
    app.navigationBars.buttons.firstMatch.tap()
    tab("训练")
    app.swipeUp()
    try tap("training.execution")
    XCTAssertTrue(element("feedback.card").waitForExistence(timeout: 15))
    try screen("Execution")
  }
  func test06AuditPagination() async throws {
    try await freshPlan()
    var plan = try await call("/v2/training/plans/current")
    let overview = try await call("/v2/product/overview")
    let effective = plan["effective"] as! [String: Any]
    let sessions = effective["sessions"] as! [[String: Any]]
    let session = sessions.first { $0["date"] as? String == overview["today"] as? String }!
    for _ in 0..<21 {
      let result = try await call(
        "/v2/training/plans/" + (plan["planID"] as! String) + "/overrides",
        body: [
          "commandID": UUID().uuidString.lowercased(), "overrideID": UUID().uuidString.lowercased(),
          "sessionID": session["sessionID"]!, "expectedOverrideRevision": plan["overrideRevision"]!,
          "operation": "edit", "path": "notes", "value": "synthetic audit pagination",
        ])
      plan["overrideRevision"] = result["overrideRevision"]
    }
    try launchApp()
    try tap("home.hero")
    let more = element("session.auditMore")
    if !more.isHittable { app.swipeUp() }
    XCTAssertTrue(more.waitForExistence(timeout: 20))
    try tap("session.auditMore")
    let finished = XCTNSPredicateExpectation(
      predicate: NSPredicate(format: "exists == false"), object: more)
    XCTAssertEqual(XCTWaiter.wait(for: [finished], timeout: 20), .completed)
    XCTAssertTrue(element("session.revoke").exists)
    try screen("AuditPagination")
  }
  func test07PendingSessionResendsOriginalAutomaticallyAfterRestart() async throws {
    try await freshPlan(includingToday: true)
    let plan = try await call("/v2/training/plans/current")
    let overview = try await call("/v2/product/overview")
    let effective = plan["effective"] as! [String: Any]
    let sessions = effective["sessions"] as! [[String: Any]]
    let session = sessions.first { $0["date"] as? String == overview["today"] as? String }!
    let planID = plan["planID"] as! String
    // The loopback fault proxy forwards to the actual server, then loses its
    // successful ACK. The journal must keep the immutable original request.
    _ = try await call(
      "/__maintenance/drop-next", body: ["path": "/v2/training/plans/" + planID + "/overrides"])
    try launchApp()
    try tap("home.hero")
    try tap("session.edit")
    var value = app.textFields["edit.value"]
    replace(value, with: "5000")
    try tap("edit.save")
    XCTAssertTrue(element("pending.message").waitForExistence(timeout: 20))
    XCTAssertFalse(value.isEnabled)
    XCTAssertFalse(app.buttons["edit.save"].isEnabled)
    XCTAssertEqual(value.value as? String, "5000")
    app.terminate()
    try launchApp()
    try tap("home.hero")
    try tap("session.edit")
    // The relaunch resends the original command by itself; no retry button.
    XCTAssertFalse(app.buttons["pending.retry"].exists)
    var confirmed = try await call("/v2/training/plans/current")
    for _ in 0..<30 where confirmed["overrideRevision"] as? Int != 1 {
      try await Task.sleep(for: .seconds(1))
      confirmed = try await call("/v2/training/plans/current")
    }
    if !element("session.edit").exists { app.buttons["关闭"].firstMatch.tap() }
    XCTAssertTrue(element("session.edit").waitForExistence(timeout: 30))
    XCTAssertEqual(confirmed["overrideRevision"] as? Int, 1)
    try tap("session.edit")
    value = app.textFields["edit.value"]
    replace(value, with: "8000")
    try tap("edit.save")
    XCTAssertTrue(element("session.edit").waitForExistence(timeout: 20))
    let current = try await call("/v2/training/plans/current")
    let updated = (current["effective"] as! [String: Any])["sessions"] as! [[String: Any]]
    XCTAssertEqual(
      updated.first { $0["sessionID"] as? String == session["sessionID"] as? String }?["distanceM"]
        as? Double, 8000)
    XCTAssertEqual(
      current["overrideRevision"] as? Int, 2,
      "Retry must not create another override; changed draft must create a new command")
  }
  func test08CreatePlanPendingCannotSubmitAnotherDraft() async throws {
    // Run first on the fresh synthetic dataset, before the native seed. The
    // acceptance runner supplies its private configuration.
    _ = try await call("/__maintenance/drop-next", body: ["path": "/v2/training/plans"])
    try launchApp(expectHomeHero: false)
    tab("训练")
    try tap("training.create")
    let target = app.textFields["create.target"]
    replace(target, with: "21")
    let baseline = app.textFields["create.baseline"]
    replace(baseline, with: "30")
    let longest = app.textFields["create.longest"]
    replace(longest, with: "12")
    XCTAssertEqual(target.value as? String, "21")
    XCTAssertEqual(baseline.value as? String, "30")
    XCTAssertEqual(longest.value as? String, "12")
    try screen("MaintenanceCreateBeforeSave")
    let createButton = app.buttons["创建"].firstMatch
    XCTAssertTrue(createButton.waitForExistence(timeout: 15))
    XCTAssertTrue(createButton.isEnabled)
    createButton.tap()
    try screen("MaintenanceCreateAfterSave")
    XCTAssertTrue(element("pending.message").waitForExistence(timeout: 20))
    XCTAssertFalse(target.isEnabled)
    XCTAssertFalse(app.buttons["create.save"].isEnabled)
    let accepted = try await call("/v2/training/plans/current")
    XCTAssertNotNil(accepted["planID"] as? String)
    // Resent automatically after a short back-off; the sheet closes itself.
    let closed = XCTNSPredicateExpectation(
      predicate: NSPredicate(format: "exists == false"), object: target)
    XCTAssertEqual(XCTWaiter.wait(for: [closed], timeout: 30), .completed)
    let replayed = try await call("/v2/training/plans/current")
    XCTAssertEqual(replayed["planID"] as? String, accepted["planID"] as? String)
  }
  private func replace(_ field: XCUIElement, with text: String) {
    XCTAssertTrue(field.waitForExistence(timeout: 10))
    field.tap()
    let old = field.value as? String ?? ""
    field.typeText(String(repeating: XCUIKeyboardKey.delete.rawValue, count: old.count) + text)
  }
  private func call(_ path: String, body: [String: Any]? = nil) async throws -> [String: Any] {
    let bytes = try Data(contentsOf: URL(fileURLWithPath: privateRoot + "/config.json"))
    let config = try JSONSerialization.jsonObject(with: bytes) as! [String: String]
    var request = URLRequest(url: URL(string: config["baseURL"]! + path)!)
    request.setValue("Bearer " + config["token"]!, forHTTPHeaderField: "Authorization")
    request.setValue("application/json", forHTTPHeaderField: "Content-Type")
    if let body {
      request.httpMethod = "POST"
      request.httpBody = try JSONSerialization.data(withJSONObject: body)
    }
    for attempt in 0..<5 {
      let (data, response) = try await URLSession.shared.data(for: request)
      let http = response as! HTTPURLResponse
      if http.statusCode == 429 && attempt < 4 {
        try await Task.sleep(
          for: .seconds(max(1, Double(http.value(forHTTPHeaderField: "Retry-After") ?? "1") ?? 1)))
        continue
      }
      XCTAssertEqual(http.statusCode, 200)
      return try JSONSerialization.jsonObject(with: data) as! [String: Any]
    }
    throw UIFlowFailure.missing("HTTP retry limit")
  }
  private func freshPlan(includingToday: Bool = false) async throws {
    let current = try await call("/v2/training/plans/current")
    var config = current["config"] as! [String: Any]
    if includingToday { config["availableDays"] = [1, 2, 3, 4, 5, 7] }
    _ = try await call(
      "/v2/training/plans",
      body: [
        "commandID": UUID().uuidString.lowercased(), "planID": UUID().uuidString.lowercased(),
        "config": config,
      ])
    for _ in 0..<45 {
      let plan = try await call("/v2/training/plans/current")
      if plan["effective"] is [String: Any] && plan["generationState"] as? String == "succeeded" {
        return
      }
      try await Task.sleep(for: .seconds(2))
    }
    XCTFail("Actual Worker did not publish a fresh synthetic Effective plan")
  }
  private func concurrentOverride() async throws {
    let plan = try await call("/v2/training/plans/current")
    let effective = plan["effective"] as! [String: Any]
    let sessions = effective["sessions"] as! [[String: Any]]
    let session = sessions.first { $0["type"] as? String != "REST" }!
    _ = try await call(
      "/v2/training/plans/" + (plan["planID"] as! String) + "/overrides",
      body: [
        "commandID": UUID().uuidString.lowercased(), "overrideID": UUID().uuidString.lowercased(),
        "sessionID": session["sessionID"]!, "expectedOverrideRevision": plan["overrideRevision"]!,
        "operation": "edit", "path": "notes", "value": "synthetic UI concurrent update",
      ])
  }
}

private enum UIFlowFailure: Error {
  case missing(String)
  case disabled(String)
}

extension ProductUITests {
  func test90WorkoutDetailNativeSections() throws {
    try launchApp(expectHomeHero: false)
    tab("运动")
    XCTAssertTrue(element("screen.activities").waitForExistence(timeout: 20))
    let row = element("workout.row")
    XCTAssertTrue(row.waitForExistence(timeout: 20), "workout row missing after live API sync")
    row.tap()
    XCTAssertTrue(element("screen.workout.detail").waitForExistence(timeout: 30))
    XCTAssertTrue(element("workout.route").waitForExistence(timeout: 20))
    XCTAssertTrue(element("workout.summary").exists)
    Thread.sleep(forTimeInterval: 1.0)
    try screen("WorkoutDetailTop")
    app.swipeUp()
    try screen("WorkoutDetailEffect")
    app.swipeUp()
    app.swipeUp()
    try screen("WorkoutDetailSeries")
    app.swipeUp()
    app.swipeUp()
    try screen("WorkoutDetailSplits")
    app.swipeUp()
    app.swipeUp()
    try screen("WorkoutDetailDynamicsQuality")
  }
}

@MainActor
final class WorkoutSyncScreenUITests: XCTestCase {
  func testScreenOpensAndShowsAutoUploadNote() {
    continueAfterFailure = false
    let app = XCUIApplication()
    app.launchArguments = ["-AppleLanguages", "(zh-Hans)", "-AppleLocale", "zh_CN"]
    app.launch()
    XCTAssertTrue(app.tabBars.buttons["我的"].waitForExistence(timeout: 20))
    app.tabBars.buttons["我的"].tap()
    let link = app.buttons["profile.workout-sync"]
    XCTAssertTrue(link.waitForExistence(timeout: 10))
    link.tap()
    let screen = app.descendants(matching: .any).matching(identifier: "screen.workout-sync").firstMatch
    XCTAssertTrue(screen.waitForExistence(timeout: 10))
    let note = app.staticTexts.matching(NSPredicate(format: "label CONTAINS %@", "自动上传")).firstMatch
    XCTAssertTrue(note.waitForExistence(timeout: 10))
  }
}

@MainActor
final class ModelStackLiveUITests: XCTestCase {
  func testActiveModelProductAndRollback() async throws {
    let env = ProcessInfo.processInfo.environment
    guard let configPath = env["RAI_MODEL_E2E_CONFIG"],
      let control = env["RAI_MODEL_E2E_CONTROL"].flatMap(URL.init(string:)),
      control.host == "127.0.0.1" else { throw XCTSkip("Requires isolated model-stack harness") }
    // The test runner reads the host file; the app only receives the JSON
    // string because its sandbox cannot read the harness temporary directory.
    let config = try String(contentsOfFile: configPath, encoding: .utf8)
    continueAfterFailure = false
    let app = XCUIApplication()
    app.launchEnvironment["RAI_SYNTHETIC_ACCEPTANCE"] = "1"
    app.launchEnvironment["RAI_ACCEPTANCE_CONFIG"] = config
    // The diagnostics section below only shows with experimental metrics on.
    app.launchArguments = ["-AppleLanguages", "(zh-Hans)", "-AppleLocale", "zh_CN", "-showExperimentalMetrics", "YES"]
    app.launch()
    let model = app.descendants(matching: .any).matching(identifier: "model.home.active").firstMatch
    XCTAssertTrue(model.waitForExistence(timeout: 35))
    let tab = app.tabBars.buttons["统计"]
    XCTAssertTrue(tab.waitForExistence(timeout: 10))
    tab.tap()
    let analysis = app.descendants(matching: .any).matching(identifier: "statistics.analysis").firstMatch
    for _ in 0..<5 where !analysis.isHittable { app.swipeUp() }
    XCTAssertTrue(analysis.waitForExistence(timeout: 10))
    analysis.tap()
    let history = app.descendants(matching: .any).matching(identifier: "model.history.link").firstMatch
    for _ in 0..<4 where !history.isHittable { app.swipeUp() }
    XCTAssertTrue(history.waitForExistence(timeout: 10))
    history.tap()
    XCTAssertTrue(app.descendants(matching: .any).matching(identifier: "model.history.point").firstMatch.waitForExistence(timeout: 15))
    app.navigationBars.buttons.element(boundBy: 0).tap()

    let card = app.descendants(matching: .any).matching(identifier: "model.card").firstMatch
    for _ in 0..<3 where !card.exists { app.swipeDown() }
    XCTAssertTrue(card.waitForExistence(timeout: 10))
    let running = app.descendants(matching: .any).matching(identifier: "runningFitness.entry").firstMatch
    for _ in 0..<4 where !running.isHittable { app.swipeDown() }
    XCTAssertTrue(running.waitForExistence(timeout: 10))
    running.tap()
    XCTAssertTrue(app.descendants(matching: .any).matching(identifier: "runningFitness.score").firstMatch.waitForExistence(timeout: 15))
    for identifier in ["runningFitness.dimensions", "runningFitness.predictions", "runningFitness.zones", "runningFitness.diagnostics"] {
      let element = app.descendants(matching: .any).matching(identifier: identifier).firstMatch
      for _ in 0..<4 where !element.exists { app.swipeUp() }
      XCTAssertTrue(element.waitForExistence(timeout: 15), identifier)
    }
    let fitnessHistory = app.descendants(matching: .any).matching(identifier: "runningFitness.history").firstMatch
    for _ in 0..<3 where !fitnessHistory.exists { app.swipeUp() }
    XCTAssertTrue(fitnessHistory.exists)
    app.navigationBars.buttons.element(boundBy: 0).tap()

    app.tabBars.buttons["运动"].tap()
    let workout = app.descendants(matching: .any).matching(identifier: "workout.row").firstMatch
    XCTAssertTrue(workout.waitForExistence(timeout: 12))
    workout.tap()
    let personalPace = app.descendants(matching: .any).matching(identifier: "workout.zones.pace").firstMatch
    for _ in 0..<3 where !personalPace.exists { app.swipeUp() }
    XCTAssertTrue(personalPace.waitForExistence(timeout: 12))

    app.tabBars.buttons["首页"].tap()
    XCTAssertTrue(model.waitForExistence(timeout: 10))
    var request = URLRequest(url: control.appendingPathComponent("rollback"))
    request.httpMethod = "POST"
    let (_, response) = try await URLSession.shared.data(for: request)
    XCTAssertEqual((response as? HTTPURLResponse)?.statusCode, 204)
    let switched = XCTNSPredicateExpectation(predicate: NSPredicate(format: "exists == false"), object: model)
    XCTAssertEqual(XCTWaiter.wait(for: [switched], timeout: 10), .completed)
  }
}


/// Runs without an account, backend, HealthKit authorization or fixture data.
@MainActor
final class SportStyleOfflineUITests: XCTestCase {
  func testTabHeadingsAndSettingsBackNavigation() throws {
    continueAfterFailure = false
    let app = XCUIApplication()
    app.launchArguments = ["-AppleLanguages", "(zh-Hans)", "-AppleLocale", "zh_CN"]
    app.launch()

    for (title, identifier) in [("运动", "activities"), ("训练", "training"), ("我的", "profile")] {
      let tab = app.tabBars.buttons[title]
      XCTAssertTrue(tab.waitForExistence(timeout: 15))
      tab.tap()
      XCTAssertTrue(app.descendants(matching: .any)["screen." + identifier].firstMatch.waitForExistence(timeout: 10))
      XCTAssertTrue(app.staticTexts[title].isHittable)
      saveScreenshot(app, name: "Sport-" + identifier)
    }

    let settings = app.buttons["profile.sync"]
    for _ in 0..<4 where !settings.isHittable { app.swipeUp() }
    XCTAssertTrue(settings.isHittable)
    settings.tap()
    let bar = app.navigationBars["服务器与健康授权"]
    let back = bar.buttons.firstMatch
    XCTAssertTrue(back.waitForExistence(timeout: 10))
    XCTAssertTrue(back.isHittable)
    saveScreenshot(app, name: "Sport-ServerSettings")
    back.tap()
    XCTAssertTrue(app.descendants(matching: .any)["screen.profile"].firstMatch.waitForExistence(timeout: 10))
  }

  func testOfflineStatisticsAndAnalysisNavigation() throws {
    continueAfterFailure = false
    let app = XCUIApplication()
    app.launchArguments = ["-AppleLanguages", "(zh-Hans)", "-AppleLocale", "zh_CN"]
    app.launch()
    let home = app.descendants(matching: .any).matching(identifier: "screen.home").firstMatch
    XCTAssertTrue(home.waitForExistence(timeout: 20))
    saveScreenshot(app, name: "Sport-Home")
    app.tabBars.buttons["统计"].tap()
    let statistics = app.descendants(matching: .any).matching(identifier: "screen.statistics").firstMatch
    XCTAssertTrue(statistics.waitForExistence(timeout: 10))
    let period = app.segmentedControls["statistics.period"]
    XCTAssertTrue(period.waitForExistence(timeout: 10))
    period.buttons["月"].tap()
    XCTAssertTrue(period.buttons["月"].isSelected)
    period.buttons["年"].tap()
    XCTAssertTrue(period.buttons["年"].isSelected)
    let range = app.staticTexts["statistics.range"]
    let currentYear = range.label
    app.buttons["statistics.previous"].tap()
    XCTAssertNotEqual(range.label, currentYear)
    app.buttons["statistics.next"].tap()
    XCTAssertEqual(range.label, currentYear)
    let metric = app.segmentedControls["statistics.metric"]
    XCTAssertTrue(metric.waitForExistence(timeout: 5))
    metric.buttons["时间"].tap()
    XCTAssertTrue(metric.buttons["时间"].isSelected)
    metric.buttons["负荷"].tap()
    XCTAssertTrue(metric.buttons["负荷"].isSelected)
    period.buttons["周"].tap()
    XCTAssertTrue(period.buttons["周"].isSelected)
    XCTAssertTrue(metric.buttons["负荷"].isSelected)
    metric.buttons["距离"].tap()
    XCTAssertTrue(metric.buttons["距离"].isSelected)
    saveScreenshot(app, name: "Sport-Statistics")
    let analysis = app.descendants(matching: .any).matching(identifier: "statistics.analysis").firstMatch
    for _ in 0..<6 where !analysis.isHittable { app.swipeUp() }
    XCTAssertTrue(analysis.isHittable)
    analysis.tap()
    XCTAssertTrue(app.descendants(matching: .any).matching(identifier: "screen.analysis").firstMatch.waitForExistence(timeout: 10))
    saveScreenshot(app, name: "Sport-Analysis")
  }
  private func saveScreenshot(_ app: XCUIApplication, name: String) {
    let attachment = XCTAttachment(screenshot: app.screenshot())
    attachment.name = name
    attachment.lifetime = .keepAlways
    add(attachment)
  }
}

@MainActor
final class RunningStatisticsLiveUITests: XCTestCase {
  func testStatisticsWithSyntheticWorkouts() throws {
    guard let path = ProcessInfo.processInfo.environment["RAI_STATISTICS_UI_CONFIG"] else {
      throw XCTSkip("Requires the isolated perfsim API and Worker")
    }
    continueAfterFailure = false
    let app = XCUIApplication()
    app.launchEnvironment["RAI_SYNTHETIC_ACCEPTANCE"] = "1"
    app.launchEnvironment["RAI_ACCEPTANCE_CONFIG"] = try String(contentsOfFile: path, encoding: .utf8)
    app.launchArguments = ["-AppleLanguages", "(zh-Hans)", "-AppleLocale", "zh_CN"]
    app.launch()
    let tab = app.tabBars.buttons["统计"]
    XCTAssertTrue(tab.waitForExistence(timeout: 25))
    tab.tap()

    let period = app.segmentedControls["statistics.period"]
    let metric = app.segmentedControls["statistics.metric"]
    let total = app.descendants(matching: .any)["statistics.metricTotal"].firstMatch
    func assertMetric(_ label: String, unit: String) {
      let predicate = NSPredicate(format: "exists == true AND label CONTAINS %@ AND label CONTAINS %@", label, unit)
      let expectation = XCTNSPredicateExpectation(predicate: predicate, object: total)
      XCTAssertEqual(XCTWaiter.wait(for: [expectation], timeout: 90), .completed)
    }
    assertMetric("总距离", unit: "km")
    metric.buttons["时间"].tap()
    assertMetric("总时间", unit: "分")
    metric.buttons["负荷"].tap()
    assertMetric("总负荷", unit: "AU")
    period.buttons["月"].tap()
    assertMetric("总负荷", unit: "AU")
    period.buttons["年"].tap()
    assertMetric("总负荷", unit: "AU")
    metric.buttons["距离"].tap()
    assertMetric("总距离", unit: "km")

    let chart = XCTAttachment(screenshot: app.screenshot())
    chart.name = "Yearly distance chart"
    chart.lifetime = .keepAlways
    add(chart)
    let heart = app.descendants(matching: .any)["statistics.averageHeartRate"].firstMatch
    app.swipeUp()
    for _ in 0..<4 where !heart.isHittable { app.swipeUp() }
    XCTAssertTrue(heart.label.contains("bpm"))
    let zone = app.descendants(matching: .any)["statistics.dominantZone"].firstMatch
    XCTAssertTrue(zone.label.contains("Z"))
    let distribution = XCTAttachment(screenshot: app.screenshot())
    distribution.name = "Yearly pace distribution and average heart rate"
    distribution.lifetime = .keepAlways
    add(distribution)
  }
}

/// Adaptive training plan (training_plan/v4) against an isolated local API.
/// The runner passes the private config path as TEST_RUNNER_RAI_TRAINING_V4_CONFIG;
/// screenshots are written next to it.
@MainActor
final class TrainingV4UITests: XCTestCase {
  private var app: XCUIApplication!
  private var root = ""
  private func element(_ id: String) -> XCUIElement {
    app.descendants(matching: .any).matching(identifier: id).firstMatch
  }
  private func tap(_ id: String) {
    let e = element(id)
    XCTAssertTrue(e.waitForExistence(timeout: 15), id)
    for _ in 0..<6 where !e.isHittable { app.swipeUp() }
    e.tap()
  }
  private func shot(_ name: String) throws {
    let s = app.screenshot()
    let a = XCTAttachment(screenshot: s)
    a.name = name
    a.lifetime = .keepAlways
    add(a)
    let dir = URL(fileURLWithPath: root).appendingPathComponent("screens")
    try FileManager.default.createDirectory(at: dir, withIntermediateDirectories: true)
    try s.pngRepresentation.write(to: dir.appendingPathComponent(name + ".png"))
  }
  /// Pulls to refresh until the element appears (the Worker publishes async).
  private func waitRefreshing(_ id: String, timeout: TimeInterval = 90) -> Bool {
    let end = Date().addingTimeInterval(timeout)
    while Date() < end {
      // The training screen polls while a generation is queued or running.
      if element(id).waitForExistence(timeout: 10) { return true }
      let start = app.coordinate(withNormalizedOffset: CGVector(dx: 0.5, dy: 0.3))
      start.press(forDuration: 0.05, thenDragTo: app.coordinate(withNormalizedOffset: CGVector(dx: 0.5, dy: 0.8)))
    }
    try? app.debugDescription.write(toFile: root + "/tree-\(id).txt", atomically: true, encoding: .utf8)
    try? shot("timeout-" + id)
    return false
  }
  func testIsolatedTrainingScreenCreatesPlanWithoutNormalSessionSwitch() throws {
    continueAfterFailure = false
    let config = try XCTUnwrap(ProcessInfo.processInfo.environment["RAI_LOCAL_TRAINING_CONFIG"])
    root = (config as NSString).deletingLastPathComponent
    app = XCUIApplication()
    app.launchEnvironment["RAI_LOCAL_DEVICE_ACCEPTANCE"] = "1"
    app.launchEnvironment["RAI_SYNTHETIC_ACCEPTANCE"] = "1"
    app.launchEnvironment["RAI_LOCAL_DEVICE_TEST_CONFIG"] = try String(contentsOfFile: config, encoding: .utf8)
    app.launchArguments = ["-AppleLanguages", "(zh-Hans)", "-AppleLocale", "zh_CN"]
    app.launch()
    XCTAssertTrue(element("screen.training").waitForExistence(timeout: 60))
    XCTAssertFalse(element("screen.home").exists)
    tap("training.create")
    let baseline = app.textFields["create.baseline"]
    for _ in 0..<6 where !baseline.isHittable { app.swipeUp() }
    baseline.tap()
    baseline.typeText("180")
    tap("create.save")
    XCTAssertTrue(waitRefreshing("training.week"))
    try shot("Local-Training-Isolated")
    // A second command must use the isolated ProductJournal as well.
    tap("training.recalculate")
    XCTAssertTrue(waitRefreshing("training.week"))
  }
  func testAdaptivePlanCreateFitnessThenRaceGoal() throws {
    continueAfterFailure = false
    let config = try XCTUnwrap(ProcessInfo.processInfo.environment["RAI_TRAINING_V4_CONFIG"], "config path")
    root = (config as NSString).deletingLastPathComponent
    app = XCUIApplication()
    app.launchEnvironment["RAI_SYNTHETIC_ACCEPTANCE"] = "1"
    app.launchEnvironment["RAI_ACCEPTANCE_CONFIG"] = try String(contentsOfFile: config, encoding: .utf8)
    app.launchArguments = ["-AppleLanguages", "(zh-Hans)", "-AppleLocale", "zh_CN"]
    app.launch()
    XCTAssertTrue(element("screen.home").waitForExistence(timeout: 60))
    app.tabBars.buttons["训练"].tap()
    XCTAssertTrue(element("screen.training").waitForExistence(timeout: 15))
    try shot("V4-01-Empty")
    // Create a plan without a goal: training days and weekly time only.
    tap("training.create")
    XCTAssertTrue(app.switches["create.hasGoal"].waitForExistence(timeout: 10))
    XCTAssertFalse(element("create.raceDate").exists, "goal fields hidden without a goal")
    let baseline = app.textFields["create.baseline"]
    for _ in 0..<6 where !baseline.isHittable { app.swipeUp() }
    baseline.tap()
    baseline.typeText("200")
    try shot("V4-02-CreateForm")
    tap("create.save")
    XCTAssertTrue(waitRefreshing("training.week"), "fitness plan published")
    try shot("V4-03-FitnessPlan")
    XCTAssertTrue(app.staticTexts["自适应训练"].exists)
    // Set a half-marathon goal with a target time on the same plan.
    tap("training.editGoal")
    let goal = app.switches["create.hasGoal"]
    XCTAssertTrue(goal.waitForExistence(timeout: 10))
    if (goal.value as? String) != "1" { goal.tap() }
    if (goal.value as? String) != "1" { goal.coordinate(withNormalizedOffset: CGVector(dx: 0.93, dy: 0.5)).tap() }
    XCTAssertTrue(element("create.raceDate").waitForExistence(timeout: 10))
    let target = app.textFields["create.targetTime"]
    // LabeledContent exposes the full row as the field. Tap the trailing input.
    target.coordinate(withNormalizedOffset: CGVector(dx: 0.85, dy: 0.5)).tap()
    target.typeText("1:55:00")
    try shot("V4-04-GoalForm")
    tap("create.save")
    XCTAssertTrue(waitRefreshing("training.phase"), "race plan published")
    try shot("V4-05-RacePlan")
    // Open the next scheduled run (not a rest day) and check its detail.
    let f = DateFormatter()
    f.calendar = Calendar(identifier: .gregorian)
    f.locale = Locale(identifier: "en_US_POSIX")
    f.dateFormat = "yyyy-MM-dd"
    var opened = false
    for offset in 1...7 where !opened {
      let day = f.string(from: Calendar.current.date(byAdding: .day, value: offset, to: Date())!)
      let chip = element("training.date." + day)
      guard chip.waitForExistence(timeout: 5) else { continue }
      if !chip.isHittable { app.swipeDown() }
      chip.tap()
      let run = app.buttons.matching(NSPredicate(format: "identifier BEGINSWITH 'session.' AND NOT (label CONTAINS '休息日')")).firstMatch
      if run.waitForExistence(timeout: 3) {
        try shot("V4-06-NextRun")
        for _ in 0..<4 where !run.isHittable { app.swipeUp() }
        XCTAssertTrue(run.label.contains("分钟"), "time-prescribed run: \(run.label)")
        run.tap()
        XCTAssertTrue(element("screen.session").waitForExistence(timeout: 10))
        XCTAssertTrue(app.staticTexts.matching(NSPredicate(format: "label BEGINSWITH '目的：'")).firstMatch.exists, "purpose shown")
        try shot("V4-07-SessionDetail")
        opened = true
      }
    }
    XCTAssertTrue(opened, "a run within the next week")
  }
}
