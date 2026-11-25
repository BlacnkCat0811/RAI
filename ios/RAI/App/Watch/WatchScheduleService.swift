import Foundation
import HealthKit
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
  var supported: Bool { scheduler.isSupported }

  private let scheduler: any WatchWorkoutScheduling
  private let defaults: UserDefaults
  private let directory: URL?
  private let runs: @Sendable (Date) async -> [WatchRunSummary]
  private let fetchPlan: @Sendable () async -> JSON?
  private let clock: @Sendable () -> Date
  private let backgroundTasks: Bool
  private var plan: JSON = .null
  private var serverRuns: [WatchRunSummary] = []
  private var finished: Set<String> = []
  private var needsRerun = false
  private var waiters: [CheckedContinuation<Void, Never>] = []
  private var retryTask: Task<Void, Never>?
  private var retries = 0
  static let retryDelays: [Double] = [30, 120, 600]

  init(
    scheduler: any WatchWorkoutScheduling = SystemWatchScheduler(),
    defaults: UserDefaults = .standard,
    directory: URL? = WatchScheduleService.defaultDirectory(),
    runs: @escaping @Sendable (Date) async -> [WatchRunSummary] = { await WatchRunReader.runs(since: $0) },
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
    desired = nil
    status = nil
    retryTask?.cancel()
    retries = 0
    planTimeZone = nil
    enabled = new.map { defaults.bool(forKey: key($0, "enabled")) } ?? false
    if let old, wasEnabled {
      clearLocalState(old)
      Task {
        await idle()
        if await scheduler.authorization() == .authorized { await scheduler.removeAllWorkouts() }
        if enabled { await request(.refresh) }
      }
    }
  }

  // MARK: Inputs

  /// The product model's latest plan and synced runs (foreground).
  func update(plan newPlan: JSON, workouts: [ProductWorkout], finishedSessionIDs: Set<String>) {
    guard namespace != nil else { return }
    adopt(newPlan)
    serverRuns = WatchRunSummary.synced(workouts)
    finished = finishedSessionIDs
    if enabled { saveWindow() }
    Task { await request(.planChanged) }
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
    switch await scheduler.requestAuthorization() {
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

  /// Turns sync off and empties the watch of RAI workouts.
  func disable() async {
    guard let ns = namespace else { return }
    enabled = false
    defaults.set(false, forKey: key(ns, "enabled"))
    retryTask?.cancel()
    retries = 0
    await idle()
    if scheduler.isSupported, await scheduler.authorization() == .authorized { await scheduler.removeAllWorkouts() }
    clearLocalState(ns)
    desired = nil
    status = nil
  }

  // MARK: Reconcile

  /// Runs a pass now, or once more after the pass in flight. Returns when the
  /// watch has been reconciled (or sync is off).
  func request(_ reason: Reason) async {
    guard namespace != nil, enabled else { return }
    if running {
      needsRerun = true
      await idle()
      return
    }
    running = true
    let background = backgroundTasks ? beginBackground() : .invalid
    var reason = reason
    repeat {
      needsRerun = false
      await pass(reason)
      reason = .refresh
    } while needsRerun && enabled
    running = false
    let resumed = waiters
    waiters = []
    resumed.forEach { $0.resume() }
    if background != .invalid { UIApplication.shared.endBackgroundTask(background) }
  }

  private func pass(_ reason: Reason) async {
    guard let ns = namespace else { return }
    // A wake or a new day reads the server's current plan; offline, the
    // window file stands in.
    if reason == .dailyWake || reason == .dayChanged || plan == .null {
      if let fresh = await fetchPlan(), namespace == ns {
        adopt(fresh)
        saveWindow()
      }
    }
    if plan == .null, let window = loadWindow(ns) {
      adopt(window.plan)
      serverRuns = window.serverRuns.map(\.summary)
      finished = Set(window.finished)
    }
    let zone = WatchSchedulePlanner.timeZone(plan: plan)
    let now = clock()
    let cal = WatchSchedulePlanner.calendar(zone)
    let today = WatchSchedulePlanner.day(now, in: zone)
    var ledger = loadLedger(ns)
    ledger.prune(before: WatchSchedulePlanner.day(cal.date(byAdding: .day, value: -3, to: now) ?? now, in: zone))
    let since = cal.date(byAdding: .day, value: -1, to: cal.startOfDay(for: now)) ?? now
    let local = await runs(since)
    let input = WatchScheduleInput(
      plan: plan, localRuns: local, serverRuns: serverRuns, finishedSessionIDs: finished,
      completedPlanIDs: ledger.completedPlanIDs, issuedPlanIDs: ledger.issued(on: today), now: now, timeZone: zone,
      enabled: enabled)
    let result = await WatchScheduleReconciler.reconcile(scheduler) { watchCompleted in
      var i = input
      i.completedPlanIDs.formUnion(watchCompleted)
      return WatchSchedulePlanner.desired(i)
    }
    guard namespace == ns else { return }
    ledger.complete(result.completedPlanIDs)
    if let d = result.desired, result.status == .synced || result.status == .unconfirmed {
      ledger.issue(d.planID, session: d.sessionID, date: d.date)
    }
    saveLedger(ledger, ns)
    desired = result.status == .synced ? result.desired : nil
    status = result.status
    defaults.set(result.status.rawValue, forKey: key(ns, "status"))
    defaults.set(now, forKey: key(ns, "statusAt"))
    scheduleRetry(after: result.status)
  }

  private func scheduleRetry(after status: WatchReconcileResult.Status) {
    retryTask?.cancel()
    guard status == .unconfirmed else {
      retries = 0
      return
    }
    guard retries < Self.retryDelays.count else { return }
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

  private func beginBackground() -> UIBackgroundTaskIdentifier {
    guard UIApplication.shared.applicationState != .active else { return .invalid }
    var id: UIBackgroundTaskIdentifier = .invalid
    id = UIApplication.shared.beginBackgroundTask(withName: "rai.watch-schedule") {
      // Time is up: the next trigger reconciles again.
      MainActor.assumeIsolated { UIApplication.shared.endBackgroundTask(id) }
    }
    return id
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
    case .rest: base = "今日休息或已完成，手表无待办课表"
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

/// Read-only: this device's runs since `start`, with the WorkoutKit plan each
/// was started from. Plan IDs stay on the device.
enum WatchRunReader {
  static func runs(since start: Date) async -> [WatchRunSummary] {
    guard HKHealthStore.isHealthDataAvailable(), UserDefaults.standard.bool(forKey: "healthAuthorizationRequested") else { return [] }
    let predicate = NSCompoundPredicate(andPredicateWithSubpredicates: [
      HKQuery.predicateForWorkouts(with: .running), HKQuery.predicateForSamples(withStart: start, end: nil),
    ])
    let query = HKSampleQueryDescriptor(predicates: [.workout(predicate)], sortDescriptors: [SortDescriptor(\HKWorkout.startDate)], limit: 50)
    guard let workouts = try? await query.result(for: HKHealthStore()) else { return [] }
    var out: [WatchRunSummary] = []
    for w in workouts {
      let plan = try? await w.workoutPlan?.id
      let meters = w.statistics(for: HKQuantityType(.distanceWalkingRunning))?.sumQuantity()?.doubleValue(for: .meter()) ?? 0
      out.append(WatchRunSummary(id: w.uuid.uuidString, planID: plan ?? nil, start: w.startDate, durationS: w.duration, distanceM: meters))
    }
    return out
  }
}
