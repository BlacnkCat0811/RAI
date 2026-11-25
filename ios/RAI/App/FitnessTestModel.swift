import Foundation
import ProductCore
import SyncCore

/// Local storage of the test intent: a date and identifiers only, no health
/// values. Storage failures fall back to "no intent".
enum FieldTestIntentStore {
  private static func key(_ namespace: String) -> String { "rai.fieldTest.intent.v2." + namespace }

  static func load(namespace: String) -> FieldTestIntent? {
    guard let data = UserDefaults.standard.data(forKey: key(namespace)) else { return nil }
    return try? JSONDecoder().decode(FieldTestIntent.self, from: data)
  }
  static func save(_ intent: FieldTestIntent?, namespace: String) {
    let key = key(namespace)
    guard let intent, let data = try? JSONEncoder().encode(intent) else {
      UserDefaults.standard.removeObject(forKey: key)
      return
    }
    UserDefaults.standard.set(data, forKey: key)
  }
}

struct FieldTestFailure: Error, Equatable {
  let message: String
  init(_ message: String) { self.message = message }
}

extension ProductModel {
  func bindFieldTest(namespace: String) {
    guard fieldTestNamespace != namespace else { return }
    fieldTestDetectionTask?.cancel()
    fieldTestGuideTask?.cancel()
    fieldTestGuideTask = nil
    fieldTestNamespace = namespace
    fieldTestIntent = FieldTestIntentStore.load(namespace: namespace)
    fieldTestCandidateID = nil
    fieldTestHomeGuide = nil
    fieldTestGuideNextAttempt = nil
    fieldTestGuides = [:]
    fieldTestHistory = nil
    fieldTestError = nil
    fieldTestLoading = false
  }

  var fieldTestCalendar: Calendar {
    var cal = Calendar(identifier: .gregorian)
    cal.timeZone = statisticsTimezone
    return cal
  }

  /// The time-trial guide (home retest card, running-fitness entry).
  var fieldTestGuide: FieldTestGuide? { fieldTestHomeGuide ?? fieldTestGuides[FieldTestProtocol.tt30] }

  /// Loads one protocol's guide and the confirmed tests. `recent` (distance
  /// m, seconds) only shapes this guide's pacing; it is never stored.
  func loadFieldTests(protocol id: String = FieldTestProtocol.tt30, recent: (Double, Double)? = nil) async {
    await configure()
    guard let api, let namespace = fieldTestNamespace else {
      fieldTestError = "请先连接服务器。"
      return
    }
    fieldTestLoading = true
    defer { if fieldTestNamespace == namespace { fieldTestLoading = false } }
    async let guide = Self.capture { try await api.fieldTestGuide(protocol: id, recentDistanceM: recent?.0, recentSeconds: recent?.1) }
    async let history = Self.capture { try await api.fieldTests() }
    let (g, h) = await (guide, history)
    guard !Task.isCancelled, fieldTestNamespace == namespace else { return }
    switch g {
    case .success(let value):
      fieldTestGuides[id] = value
      if id == FieldTestProtocol.tt30 {
        fieldTestHomeGuide = value
        fieldTestGuideNextAttempt = Date().addingTimeInterval(6 * 3600)
      }
      fieldTestError = nil
    case .failure(let error):
      fieldTestError = Self.fieldTestMessage(error)
    }
    if case .success(let value) = h { fieldTestHistory = value }
    else if case .failure(let error) = h { fieldTestError = Self.fieldTestMessage(error) }
  }

  func refreshFieldTestHistory() async -> String? {
    guard let api else { return "请先连接服务器。" }
    switch await Self.capture({ try await api.fieldTests() }) {
    case .success(let value):
      guard !Task.isCancelled else { return nil }
      fieldTestHistory = value
      return nil
    case .failure(let error):
      return Task.isCancelled ? nil : Self.fieldTestMessage(error)
    }
  }

  /// Keep retest advice and HealthKit matching outside the home refresh.
  func refreshFieldTestHome() {
    fieldTestDetectionTask?.cancel()
    fieldTestDetectionTask = Task { [weak self] in await self?.detectFieldTest() }
    guard let api, let namespace = fieldTestNamespace, fieldTestGuideTask == nil,
      fieldTestGuideNextAttempt.map({ Date() >= $0 }) ?? true
    else { return }
    fieldTestGuideTask = Task { [weak self] in
      let guide = try? await api.fieldTestGuide()
      guard !Task.isCancelled, let self, self.fieldTestNamespace == namespace else { return }
      self.fieldTestGuideTask = nil
      // Keep a newer guide from a foreground request.
      guard self.fieldTestGuideNextAttempt.map({ Date() >= $0 }) ?? true else { return }
      if let guide { self.fieldTestHomeGuide = guide }
      self.fieldTestGuideNextAttempt = Date().addingTimeInterval(guide == nil ? 5 * 60 : 6 * 3600)
    }
  }

  static func fieldTestMessage(_ error: any Error) -> String {
    if let failure = error as? UploadError {
      if failure.status == 404 { return "服务器版本较旧，暂不支持能力测试，请更新服务器。" }
      return "能力测试暂不可用：\(UserFacingText.error(failure.code))"
    }
    return "能力测试暂不可用，请稍后重试。"
  }

  /// Prepares the guided test for Apple Watch: the system preview sheet adds
  /// it to the watch. The plan ID is remembered so the synced run can be
  /// recognized exactly; cancelling the intent forgets it.
  func prepareFieldTestForWatch(protocol id: String) -> Result<WatchPreviewRequest, FieldTestFailure> {
    guard let guide = fieldTestGuides[id] else { return .failure(FieldTestFailure("请先加载测试说明。")) }
    do {
      try WatchWorkoutPublisher.validate(guide.watchWorkout)
    } catch {
      return .failure(FieldTestFailure("无法生成手表训练：\(WatchWorkoutPublisher.message(error))。也可以自己开“户外跑步”按步骤完成。"))
    }
    let planID = UUID()
    setFieldTestIntent(FieldTestIntent(day: FieldTestIntent.dayString(Date(), calendar: fieldTestCalendar), planID: planID, protocol: id))
    return .success(WatchPreviewRequest(id: planID, workout: guide.watchWorkout))
  }

  /// The fallback path: the user starts an Outdoor Run themselves.
  func startFieldTestManually(protocol id: String) {
    setFieldTestIntent(FieldTestIntent(day: FieldTestIntent.dayString(Date(), calendar: fieldTestCalendar), protocol: id))
  }

  /// Adds the test to the training plan as a user session on `date` (the
  /// existing add override) and remembers it as the intent for that day.
  func scheduleFieldTest(protocol id: String, date: Date) async -> String? {
    let planID = data.plan.string("planID")
    guard !planID.isEmpty else { return "还没有训练计划，先在「训练」创建一个。" }
    guard fieldTestIntent == nil else { return "已有一次能力测试安排。" }
    let day = FieldTestIntent.dayString(date, calendar: fieldTestCalendar)
    if day == data.plan["config"]["goal"].string("date") { return UserFacingText.error("training_quality_on_goal_day") }
    let sessionID = Wire.id()
    let session = FieldTestIntent.TrainingSession(planID: planID, sessionID: sessionID)
    let intent = FieldTestIntent(day: day, trainingSession: session, protocol: id)
    fieldTestSchedulingSessionID = sessionID
    setFieldTestIntent(intent)
    let ok = await override(
      session: sessionID, operation: "add", manual: FieldTestPlanSession.manual(protocol: id, date: day, sessionID: sessionID),
      observed: data.effective.string("effectiveVersionID"))
    fieldTestSchedulingSessionID = nil
    if ok { return nil }
    if !hasPendingFieldTestChange(session), fieldTestIntent == intent { setFieldTestIntent(nil) }
    return error ?? "安排失败，请稍后重试。"
  }

  func cancelFieldTest() async -> String? {
    guard let intent = fieldTestIntent else { return nil }
    if let session = intent.trainingSession {
      if hasPendingFieldTestChange(session) { return "这节测试课的修改还在等待确认，请稍后重试。" }
      guard data.plan.string("planID") == session.planID, data.effective != .null else {
        return "暂时无法读取这节测试课，请刷新训练计划后再取消。"
      }
      if data.sessions.contains(where: { $0.id == session.sessionID && $0.runnable }) {
        let ok = await override(session: session.sessionID, operation: "delete", observed: data.effective.string("effectiveVersionID"))
        guard ok else { return error ?? "取消失败，请稍后重试。" }
      }
    }
    if fieldTestIntent == intent { setFieldTestIntent(nil) }
    return nil
  }

  private func hasPendingFieldTestChange(_ session: FieldTestIntent.TrainingSession) -> Bool {
    fieldTestSchedulingSessionID == session.sessionID ||
      (pending?.path == "/v2/training/plans/" + session.planID + "/overrides" &&
        pending?.body.string("sessionID") == session.sessionID)
  }

  private func setFieldTestIntent(_ intent: FieldTestIntent?) {
    guard let namespace = fieldTestNamespace else { return }
    if fieldTestIntent != intent { fieldTestCandidateID = nil }
    fieldTestIntent = intent
    FieldTestIntentStore.save(intent, namespace: namespace)
  }

  /// After each home refresh: find the synced test run. With a plan ID the
  /// HealthKit record names its WorkoutKit plan; otherwise a run on the
  /// intent day long enough for the protocol is proposed. The user confirms.
  private func detectFieldTest() async {
    guard !Task.isCancelled, var intent = fieldTestIntent else { return }
    if let session = intent.trainingSession {
      guard !hasPendingFieldTestChange(session) else { return }
      if data.failures["plan"] == "training_not_found" {
        setFieldTestIntent(nil)
        return
      }
      guard data.failures["plan"] == nil else { return }
      if data.plan.string("planID") != session.planID {
        setFieldTestIntent(nil)
        return
      }
      guard data.effective != .null else { return }
      guard let planned = data.sessions.first(where: { $0.id == session.sessionID && $0.runnable }) else {
        setFieldTestIntent(nil)
        return
      }
      if intent.day != planned.date {
        intent.day = planned.date
        setFieldTestIntent(intent)
      }
    }
    guard fieldTestCandidateID == nil else { return }
    let cal = fieldTestCalendar
    let today = FieldTestIntent.dayString(Date(), calendar: cal)
    let oldest = FieldTestIntent.dayString(cal.date(byAdding: .day, value: -2, to: Date()) ?? Date(), calendar: cal)
    if intent.day < oldest {
      setFieldTestIntent(nil)
      return
    }
    let runs: [(id: String, start: Date, seconds: Double, indoor: Bool?)] = data.workouts.compactMap { w in
      // Workout list items carry startUs and durationS (no endUs).
      guard w.raw.number("activityType") == 37, let s = w.raw.number("startUs"), let d = w.raw.number("durationS"), d > 0 else { return nil }
      let indoor: Bool? = if case .bool(let value) = w.raw["indoor"] { value } else { nil }
      return (w.id, Date(timeIntervalSince1970: s / 1e6), d, indoor)
    }
    // The previewed field test has its own plan ID; a test scheduled in the
    // training plan goes to the watch under the plan IDs in the watch ledger.
    var plans = Set([intent.planID].compactMap { $0 })
    if let session = intent.trainingSession { plans.formUnion(SyncModel.shared.watchSchedule.planIDs(session: session.sessionID)) }
    if !plans.isEmpty {
      for run in runs where (intent.protocol == FieldTestProtocol.tt30 || run.seconds >= FieldTestProtocol.mainSeconds(intent.protocol))
        && FieldTestIntent.dayString(run.start, calendar: cal) >= intent.day && FieldTestIntent.dayString(run.start, calendar: cal) <= today
        && !intent.handledWorkoutIDs.contains(run.id.lowercased())
      {
        let matched = await WorkoutPlanMatcher.planID(workoutID: run.id).map(plans.contains) == true
        guard !Task.isCancelled, fieldTestIntent == intent else { return }
        if matched {
          fieldTestCandidateID = run.id
          return
        }
      }
    }
    fieldTestCandidateID = intent.fallbackCandidates(runs, calendar: cal).first
  }

  /// Suggested or evaluated main segment for one run.
  func fieldTestSuggestion(_ workoutID: String, protocol id: String = FieldTestProtocol.tt30, startOffsetSeconds: Int? = nil) async -> Result<FieldTestSuggestion, FieldTestFailure> {
    await configure()
    guard let api else { return .failure(FieldTestFailure("请先连接服务器。")) }
    switch await Self.capture({ try await api.fieldTestSuggestion(workoutID: workoutID, protocol: id, startOffsetSeconds: startOffsetSeconds) }) {
    case .success(let value): return .success(value)
    case .failure(let error as UploadError) where error.code == "features_not_ready":
      return .failure(FieldTestFailure("这次跑步的数据还在分析，稍后再试。"))
    case .failure(let error): return .failure(FieldTestFailure(Self.fieldTestMessage(error)))
    }
  }

  /// Confirms the run as a field test through the existing workout-efforts
  /// model input; the server then recomputes.
  func confirmFieldTest(_ workoutID: String, protocol id: String, startOffsetSeconds: Int, confirmedActualBounds: Bool) async -> String? {
    var segment: [String: JSON] = [
      "startOffsetSeconds": .number(Double(startOffsetSeconds)), "durationSeconds": .number(FieldTestProtocol.mainSeconds(id)),
      "protocol": .string(id),
    ]
    if confirmedActualBounds { segment["confirmedActualBounds"] = .bool(true) }
    let payload: [String: JSON] = [
      "workoutID": .string(workoutID.lowercased()), "mode": .string(FieldTestProtocol.effortKind(id)), "userConfirmed": .bool(true), "segment": .object(segment),
    ]
    if let failure = await submitModelInput(kind: "workout_effort", payload: payload, effectiveFrom: Date()) { return failure }
    // The intent is fulfilled: stop proposing runs for it.
    if fieldTestCandidateID == workoutID {
      setFieldTestIntent(nil)
    }
    fieldTestGuideTask?.cancel()
    fieldTestGuideTask = nil
    fieldTestGuideNextAttempt = nil
    await loadFieldTests(protocol: id)
    return nil
  }

  /// "Not a test": never propose this run again for the current intent.
  func dismissFieldTestCandidate(workoutID: String) {
    guard let id = fieldTestCandidateID, id == workoutID, var intent = fieldTestIntent else { return }
    fieldTestCandidateID = nil
    if !intent.handledWorkoutIDs.contains(id.lowercased()) { intent.handledWorkoutIDs.append(id.lowercased()) }
    setFieldTestIntent(intent)
  }
}
