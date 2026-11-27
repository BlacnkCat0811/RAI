import Foundation
import HealthKit
import OSLog
import ProductCore
import SyncCore
import UIKit
import WorkoutKit

/// Keeps today's training session on Apple Watch. Owned by SyncModel, so it
/// runs on HealthKit background wakes too, when no product page exists. Every
/// trigger calls `request`; concurrent requests coalesce into one more pass.
///
/// The plan comes from the product model in the foreground, from the server
/// on wakes, and offline from a small window file in Application Support
/// (the home snapshot lives in Caches, which the system may purge). Settings
/// and the ledger are per sync session.
///
/// A cold start reads the window file before anything else, so a plan
/// fetched on a background wake never overwrites the synced runs and App
/// completions the file holds. Clearing the watch (sync off, session left)
/// runs inside the same serial loop as the passes, so it can never remove a
/// workout a later pass has just scheduled.
@MainActor @Observable
final class WatchScheduleService {
  enum Reason: String, Sendable {
    case refresh, planChanged, workoutSynced, dayChanged, dailyWake, foreground, enabled, manual, retry
  }

  private(set) var namespace: String?
  private(set) var enabled = false
  private(set) var status: WatchReconcileResult.Status?
  private(set) var desired: DesiredWatchWorkout?
  private(set) var running = false
  private(set) var planTimeZone: TimeZone?
  /// Plan day → sessions the ledger records as completed (persisted).
  private(set) var completedSessions: [String: Set<String>] = [:]
  var supported: Bool { scheduler.isSupported }

  private let scheduler: any WatchWorkoutScheduling
  private let defaults: UserDefaults
  private let directory: URL?
  private let runs: @Sendable (Date) async -> [WatchRunSummary]?
  private let fetchPlan: @Sendable () async -> JSON?
  private let clock: @Sendable () -> Date
  private let backgroundTasks: Bool
  private var plan: JSON = .null
  private var serverRuns: [WatchRunSummary] = []
  private var finished: Set<String> = []
  /// The window file has been read into memory (once per session binding).
  private var hydrated = false
  /// `plan` came from the server or the product model this binding, not
  /// only from the window file.
  private var planFresh = false
  /// The watch must be emptied before the next pass.
  private var pendingClear = false
  /// Session whose local state goes with that clear, if sync is still off.
  private var pendingLocalClear: String?
  private var activePass: Task<Void, Never>?
  private var backgroundTaskID: UIBackgroundTaskIdentifier = .invalid
  private var needsRerun = false
  /// A day change or wake that arrived while a pass ran: the rerun must read
  /// the server's plan again, which a plain refresh skips once it is fresh.
  private var rerunReason: Reason?
  /// Counts plans handed in by the product model; a pass adopts a plan it
  /// fetched only if none arrived while it was fetching.
  private var planGeneration = 0
  private var waiters: [CheckedContinuation<Void, Never>] = []
  private var retryTask: Task<Void, Never>?
  private var retries = 0
  static let retryDelays: [Double] = [30, 120, 600]

  init(
    scheduler: any WatchWorkoutScheduling = SystemWatchScheduler(),
    defaults: UserDefaults = .standard,
    directory: URL? = WatchScheduleService.defaultDirectory(),
    runs: @escaping @Sendable (Date) async -> [WatchRunSummary]? = { await WatchRunReader.runs(since: $0) },
    fetchPlan: @escaping @Sendable () async -> JSON? = { await WatchScheduleService.fetchCurrentPlan() },
    clock: @escaping @Sendable () -> Date = { Date() },
    backgroundTasks: Bool = true
  ) {
    self.scheduler = scheduler
    self.defaults = defaults
    self.directory = directory
    self.runs = runs
    self.fetchPlan = fetchPlan
    self.clock = clock
    self.backgroundTasks = backgroundTasks
  }

  // MARK: Session

  /// Follows the active sync session. Leaving a session that had sync on
  /// clears the watch and that session's local state first.
  func bind(namespace new: String?) {
    guard new != namespace else { return }
    let old = namespace, wasEnabled = enabled
    namespace = new
    plan = .null
    serverRuns = []
    finished = []
    hydrated = false
    planFresh = false
    desired = nil
    status = nil
    activePass?.cancel()
    retryTask?.cancel()
    retries = 0
    planTimeZone = nil
    enabled = new.map { defaults.bool(forKey: key($0, "enabled")) } ?? false
    completedSessions = new.map { loadLedger($0).allCompletedSessions } ?? [:]
    if let old, wasEnabled || pendingLocalClear == old {
      // A pass still running for the old session stops before it saves.
      clearLocalState(old)
      if pendingLocalClear == old { pendingLocalClear = nil }
      if wasEnabled { pendingClear = true }
    }
    if pendingClear || (old != nil && enabled) {
      Task { await request(.refresh) }
    }
  }

  // MARK: Inputs

  /// The product model's latest plan and synced runs (foreground). A model
  /// of another sync session (its refresh outlived a session switch) is
  /// ignored.
  func update(plan newPlan: JSON, workouts: [ProductWorkout], finishedSessionIDs: Set<String>, namespace source: String) {
    guard let ns = namespace, ns == source else { return }
    planGeneration += 1
    adopt(newPlan)
    serverRuns = WatchRunSummary.synced(workouts)
    finished = finishedSessionIDs
    hydrated = true
    planFresh = true
    if enabled { saveWindow() }
    Task { await request(.planChanged) }
  }

  /// Whether the ledger records the session as completed on its plan day.
  func isCompleted(_ sessionID: String, on date: String) -> Bool {
    completedSessions[date]?.contains(sessionID) ?? false
  }

  /// Every plan issued for a session on any retained day (field tests).
  func planIDs(session: String) -> Set<UUID> {
    guard let ns = namespace else { return [] }
    return loadLedger(ns).planIDs(session: session)
  }

  // MARK: Switch

  /// Asks for the watch-schedule authorization and turns sync on.
  @discardableResult func enable() async -> Bool {
    guard let ns = namespace else { return false }
    guard scheduler.isSupported else {
      status = .unsupported
      return false
    }
    let authorization = await scheduler.requestAuthorization()
    // The session may have changed while the system prompt was up; this
    // answer belongs to the session that asked.
    guard namespace == ns else { return false }
    switch authorization {
    case .authorized: break
    case .notDetermined:
      status = .notAuthorized
      return false
    case .denied, .restricted:
      status = .denied
      return false
    }
    enabled = true
    defaults.set(true, forKey: key(ns, "enabled"))
    saveWindow()
    await request(.enabled)
    return true
  }

  /// Turns sync off and empties the watch of RAI workouts. Sync turned back
  /// on meanwhile wins: the clear then runs before that pass and leaves its
  /// state alone.
  func disable() async {
    guard let ns = namespace else { return }
    enabled = false
    defaults.set(false, forKey: key(ns, "enabled"))
    activePass?.cancel()
    retryTask?.cancel()
    retries = 0
    pendingClear = true
    pendingLocalClear = ns
    await request(.refresh)
    if !enabled, namespace == ns {
      desired = nil
      status = nil
    }
  }

  // MARK: Reconcile

  /// Runs a pass now, or once more after the pass in flight. Returns when the
  /// watch has been reconciled (or sync is off).
  func request(_ reason: Reason) async {
    // A pending clear runs even with no session left (signed out).
    guard pendingClear || (namespace != nil && enabled) else { return }
    if running {
      needsRerun = true
      if reason == .dayChanged || reason == .dailyWake { rerunReason = reason }
      await idle()
      return
    }
    running = true
    if backgroundTasks { beginBackgroundIfNeeded() }
    defer { endBackgroundIfNeeded() }
    var reason = reason
    repeat {
      needsRerun = false
      if pendingClear { await clearWatch() }
      if enabled {
        let r = reason
        let task = Task { await self.pass(r) }
        activePass = task
        await task.value
        activePass = nil
      }
      reason = rerunReason ?? .refresh
      rerunReason = nil
    } while (needsRerun && enabled) || pendingClear
    running = false
    let resumed = waiters
    waiters = []
    resumed.forEach { $0.resume() }
  }

  /// Empties the watch; with sync still off (or the session already left),
  /// also that session's local state.
  private func clearWatch() async {
    pendingClear = false
    let local = pendingLocalClear
    pendingLocalClear = nil
    if scheduler.isSupported, await scheduler.authorization() == .authorized { await scheduler.removeAllWorkouts() }
    if let local {
      if local != namespace {
        clearLocalState(local)
      } else if !enabled {
        clearLocalState(local)
        completedSessions = [:]
        desired = nil
        status = nil
      }
    }
  }

  private func pass(_ reason: Reason) async {
    guard let ns = namespace else { return }
    // Cold start: the window file first, so a plan fetched below never
    // replaces its synced runs and App completions with empty ones.
    if !hydrated {
      hydrated = true
      if let window = loadWindow(ns) {
        if plan == .null { adopt(window.plan) }
        if serverRuns.isEmpty { serverRuns = window.serverRuns.map(\.summary) }
        if finished.isEmpty { finished = Set(window.finished) }
      }
    }
    // A wake, a new day or a cold start reads the server's current plan;
    // offline, the window file stands in.
    if reason == .dailyWake || reason == .dayChanged || !planFresh {
      let generation = planGeneration
      // A plan the product model handed in meanwhile (a just-saved edit) is
      // newer than this fetch's answer and stays.
      if let fresh = await fetchPlan(), namespace == ns, planGeneration == generation {
        adopt(fresh)
        planFresh = true
        saveWindow()
      }
    }
    // Out of background time: leave the watch as it is for the next trigger.
    guard !Task.isCancelled, namespace == ns, enabled else { return }
    let zone = WatchSchedulePlanner.timeZone(plan: plan)
    let now = clock()
    let cal = WatchSchedulePlanner.calendar(zone)
    let today = WatchSchedulePlanner.day(now, in: zone)
    var ledger = loadLedger(ns)
    ledger.prune(before: WatchSchedulePlanner.day(cal.date(byAdding: .day, value: -3, to: now) ?? now, in: zone))
    let since = cal.date(byAdding: .day, value: -1, to: cal.startOfDay(for: now)) ?? now
    // nil: HealthKit is unreadable (locked). The ledger still keeps every
    // completed session off; nothing is concluded from the missing runs.
    let local = await runs(since)
    if local == nil { Self.log.info("watch_schedule stage=local_runs code=unavailable") }
    guard !Task.isCancelled, namespace == ns, enabled else { return }
    let input = WatchScheduleInput(
      plan: plan, localRuns: local, serverRuns: serverRuns, finishedSessionIDs: finished,
      completedPlanIDs: ledger.completedPlanIDs, issuedPlanIDs: ledger.issued(on: today),
      completedSessionIDs: ledger.completedSessions(on: today), thresholdSessionIDs: ledger.thresholdSessions(on: today),
      now: now, timeZone: zone, enabled: enabled)
    let result = await WatchScheduleReconciler.reconcile(scheduler) { watchCompleted in
      var i = input
      i.completedPlanIDs.formUnion(watchCompleted)
      return WatchSchedulePlanner.evaluate(i)
    }
    // A session switch or sync turned off meanwhile: the clear owns the state.
    guard namespace == ns, enabled else { return }
    ledger.complete(result.completedPlanIDs)
    if let d = result.desired {
      ledger.clearThreshold(d.sessionID, date: d.date)
      if result.status == .synced || result.status == .unconfirmed {
        ledger.issue(d.planID, session: d.sessionID, date: d.date)
      }
    }
    if let x = result.decision?.excluded, x.reason.records {
      if x.reason == .thresholdReached {
        ledger.recordThreshold(x.sessionID, date: x.date)
      } else {
        ledger.recordCompleted(x.sessionID, date: x.date)
      }
    }
    saveLedger(ledger, ns)
    completedSessions = ledger.allCompletedSessions
    desired = result.status == .synced ? result.desired : nil
    status = result.status
    if result.status == .invalid { Self.log.error("watch_schedule stage=reconcile code=invalid_workout") }
    defaults.set(result.status.rawValue, forKey: key(ns, "status"))
    defaults.set(now, forKey: key(ns, "statusAt"))
    scheduleRetry(after: result.status)
  }

  /// Stage names and codes only: no paces, heart rates, session or workout IDs.
  nonisolated static let log = Logger(subsystem: "com.rai.v2.ios", category: "watch.schedule")

  private func scheduleRetry(after status: WatchReconcileResult.Status) {
    retryTask?.cancel()
    guard status == .unconfirmed else {
      retries = 0
      return
    }
    guard retries < Self.retryDelays.count else {
      Self.log.error("watch_schedule stage=retry code=unconfirmed_exhausted")
      return
    }
    let delay = Self.retryDelays[retries]
    retries += 1
    retryTask = Task { [weak self] in
      try? await Task.sleep(for: .seconds(delay))
      guard !Task.isCancelled else { return }
      await self?.request(.retry)
    }
  }

  private func idle() async {
    guard running else { return }
    await withCheckedContinuation { waiters.append($0) }
  }

  private func adopt(_ newPlan: JSON) {
    plan = newPlan
    planTimeZone = newPlan == .null ? nil : WatchSchedulePlanner.timeZone(plan: newPlan)
  }

  private func beginBackgroundIfNeeded() {
    guard backgroundTaskID == .invalid, UIApplication.shared.applicationState != .active else { return }
    backgroundTaskID = UIApplication.shared.beginBackgroundTask(withName: "rai.watch-schedule") { [weak self] in
      // Time is up: stop the pass and end the task before this handler
      // returns (the system calls it on the main thread). The next trigger
      // reconciles again.
      MainActor.assumeIsolated {
        self?.activePass?.cancel()
        self?.endBackgroundIfNeeded()
      }
    }
  }
  private func endBackgroundIfNeeded() {
    guard backgroundTaskID != .invalid else { return }
    UIApplication.shared.endBackgroundTask(backgroundTaskID)
    backgroundTaskID = .invalid
  }

  // MARK: Presentation

  /// One status line; nil while sync is off and nothing went wrong.
  var statusText: String? {
    let base: String?
    switch status {
    case .unsupported: base = "当前设备未配对支持自定义训练的 Apple Watch"
    case .notAuthorized: base = "尚未允许 RAI 安排手表训练"
    case .denied: base = "授权已关闭，可在系统「设置」中重新允许"
    case .synced: base = "Apple Watch 已同步今日训练"
    case .rest: base = "今日休息，手表无待办课表"
    case .completed: base = "今日训练已完成，已从手表移除"
    case .noProjection: base = "服务器暂未提供今日手表训练（需更新服务器）"
    case .unconfirmed: base = "同步未确认，稍后自动重试"
    case .invalid: base = "今日训练无法转换为手表训练"
    case nil: base = enabled ? "正在同步到 Apple Watch…" : nil
    }
    guard let base else { return nil }
    if enabled, let zone = planTimeZone, zone.secondsFromGMT() != TimeZone.current.secondsFromGMT() {
      return base + "（手表按设备时区显示日期）"
    }
    return base
  }

  // MARK: Local state

  private func key(_ ns: String, _ name: String) -> String { "rai.watchSchedule." + ns + "." + name }

  private func loadLedger(_ ns: String) -> WatchScheduleLedger {
    guard let data = defaults.data(forKey: key(ns, "ledger")),
      let ledger = try? JSONDecoder().decode(WatchScheduleLedger.self, from: data)
    else { return WatchScheduleLedger() }
    return ledger
  }
  private func saveLedger(_ ledger: WatchScheduleLedger, _ ns: String) {
    if let data = try? JSONEncoder().encode(ledger) { defaults.set(data, forKey: key(ns, "ledger")) }
  }
  private func clearLocalState(_ ns: String) {
    defaults.removeObject(forKey: key(ns, "ledger"))
    defaults.removeObject(forKey: key(ns, "status"))
    defaults.removeObject(forKey: key(ns, "statusAt"))
    if let url = windowURL(ns) { try? FileManager.default.removeItem(at: url) }
  }

  struct Window: Codable, Equatable {
    struct Run: Codable, Equatable {
      var id: String, start: Date, durationS: Double, distanceM: Double
      var summary: WatchRunSummary { WatchRunSummary(id: id, start: start, durationS: durationS, distanceM: distanceM) }
    }
    var plan: JSON
    var serverRuns: [Run]
    var finished: [String]
  }

  nonisolated static func defaultDirectory() -> URL? {
    FileManager.default.urls(for: .applicationSupportDirectory, in: .userDomainMask).first?
      .appendingPathComponent("RAIWatchSchedule")
  }
  private func windowURL(_ ns: String) -> URL? { directory?.appendingPathComponent(ns + ".json") }

  /// The plan trimmed to yesterday through eight days ahead, plus the day's
  /// synced runs: enough to switch days and judge a free run offline.
  static func window(plan: JSON, serverRuns: [WatchRunSummary], finished: Set<String>, now: Date) -> Window {
    let zone = WatchSchedulePlanner.timeZone(plan: plan)
    let cal = WatchSchedulePlanner.calendar(zone)
    let first = WatchSchedulePlanner.day(cal.date(byAdding: .day, value: -1, to: now) ?? now, in: zone)
    let last = WatchSchedulePlanner.day(cal.date(byAdding: .day, value: 8, to: now) ?? now, in: zone)
    var trimmed: JSON = .null
    if plan != .null {
      var top: [String: JSON] = [:]
      for k in ["planID", "active", "timezone"] where plan[k] != .null { top[k] = plan[k] }
      let eff = plan["effective"]
      if eff != .null {
        var e: [String: JSON] = [:]
        for k in ["planID", "timezone", "asOf", "effectiveVersionID"] where eff[k] != .null { e[k] = eff[k] }
        e["sessions"] = .array(eff["sessions"].list.filter { $0.string("date") >= first && $0.string("date") <= last })
        top["effective"] = .object(e)
      } else {
        top["effective"] = .null
      }
      trimmed = .object(top)
    }
    let runs = serverRuns.filter { $0.start >= (cal.date(byAdding: .day, value: -1, to: cal.startOfDay(for: now)) ?? now) }
      .map { Window.Run(id: $0.id, start: $0.start, durationS: $0.durationS, distanceM: $0.distanceM) }
    return Window(plan: trimmed, serverRuns: runs, finished: finished.sorted())
  }

  private func saveWindow() {
    guard let ns = namespace, enabled, let url = windowURL(ns) else { return }
    let w = Self.window(plan: plan, serverRuns: serverRuns, finished: finished, now: clock())
    guard let data = try? JSONEncoder().encode(w) else { return }
    try? FileManager.default.createDirectory(at: url.deletingLastPathComponent(), withIntermediateDirectories: true)
    try? data.write(to: url, options: [.atomic, .completeFileProtectionUntilFirstUserAuthentication])
  }
  private func loadWindow(_ ns: String) -> Window? {
    guard let url = windowURL(ns), let data = try? Data(contentsOf: url) else { return nil }
    return try? JSONDecoder().decode(Window.self, from: data)
  }

  // MARK: Server

  /// The current plan; `.null` when the server confirms there is none, nil
  /// when it cannot be read.
  nonisolated static func fetchCurrentPlan() async -> JSON? {
    guard let secret = try? ClientConfiguration.load() else { return nil }
    let api = ProductAPI(client: RAIAPIClient(baseURL: secret.configuration.baseURL, token: secret.token))
    do { return try await api.get("/v2/training/plans/current") } catch let e as UploadError where e.code == "training_not_found" {
      return .null
    } catch { return nil }
  }
}

/// Read-only: this device's runs since `start`, newest first, with the
/// WorkoutKit plan each was started from. Plan IDs stay on the device. nil
/// when the store cannot be read (it is encrypted while the device is
/// locked), which is not the same as no runs.
enum WatchRunReader {
  static func runs(since start: Date) async -> [WatchRunSummary]? {
    guard HKHealthStore.isHealthDataAvailable(), UserDefaults.standard.bool(forKey: "healthAuthorizationRequested") else { return [] }
    let predicate = NSCompoundPredicate(andPredicateWithSubpredicates: [
      HKQuery.predicateForWorkouts(with: .running), HKQuery.predicateForSamples(withStart: start, end: nil),
    ])
    let query = HKSampleQueryDescriptor(
      predicates: [.workout(predicate)], sortDescriptors: [SortDescriptor(\HKWorkout.startDate, order: .reverse)], limit: 50)
    guard let workouts = try? await query.result(for: HKHealthStore()) else { return nil }
    var out: [WatchRunSummary] = []
    for w in workouts {
      let plan = try? await w.workoutPlan?.id
      let meters = w.statistics(for: HKQuantityType(.distanceWalkingRunning))?.sumQuantity()?.doubleValue(for: .meter()) ?? 0
      out.append(WatchRunSummary(id: w.uuid.uuidString, planID: plan ?? nil, start: w.startDate, durationS: w.duration, distanceM: meters))
    }
    return out
  }
}
