import Foundation
import SyncCore

// Which training session, if any, belongs on Apple Watch right now. Pure
// values only: no WorkoutKit, no HealthKit. The App's Watch layer reads the
// watch's scheduled workouts and this device's runs, asks the planner for the
// desired state and reconciles the watch to it. Every prescription number and
// completion threshold comes from the server's `watchWorkout`; the planner
// only selects and compares.

/// One recorded run, from HealthKit on this device (with the WorkoutKit plan
/// it was started from, if any) or from the server's synced Workouts.
public struct WatchRunSummary: Equatable, Sendable {
  public var id: String
  public var planID: UUID?
  public var start: Date
  public var durationS: Double
  public var distanceM: Double
  public init(id: String, planID: UUID? = nil, start: Date, durationS: Double, distanceM: Double) {
    self.id = id
    self.planID = planID
    self.start = start
    self.durationS = durationS
    self.distanceM = distanceM
  }
  /// The server's synced running Workouts; other activities never count.
  public static func synced(_ workouts: [ProductWorkout]) -> [WatchRunSummary] {
    workouts.compactMap { w in
      guard w.raw.number("activityType") == 37, w.raw.number("startUs") != nil else { return nil }
      return WatchRunSummary(
        id: w.id, start: w.date, durationS: max(0, w.raw.number("durationS") ?? 0),
        distanceM: max(0, w.raw.number("distanceM") ?? 0))
    }
  }
}

/// The single session the watch should hold.
public struct DesiredWatchWorkout: Equatable, Sendable {
  public var planID: UUID
  public var sessionID: String
  /// yyyy-MM-dd in the plan's time zone.
  public var date: String
  public var year: Int, month: Int, day: Int
  public var workout: WatchWorkout
}

public struct WatchScheduleInput: Sendable {
  /// The plan response (`GET /v2/training/plans/current` or the offline window).
  public var plan: JSON
  /// HealthKit runs on this device; `planID` set when started from a watch
  /// plan. nil when HealthKit could not be read (the device is locked): the
  /// pass then judges from the server's runs and the ledger only, and reads
  /// nothing into the absence of local runs.
  public var localRuns: [WatchRunSummary]?
  /// Runs the server has synced.
  public var serverRuns: [WatchRunSummary]
  /// Sessions completed or skipped in the App (training executions).
  public var finishedSessionIDs: Set<String>
  /// Watch plans the watch reports complete (`ScheduledWorkoutPlan.complete`).
  public var completedPlanIDs: Set<UUID>
  /// Session → every watch plan ID issued for it today (the device ledger).
  public var issuedPlanIDs: [String: Set<UUID>]
  /// Sessions the ledger unconditionally records as completed today (done on
  /// the server, finished in the App, or run from the watch): never put back,
  /// whatever this pass can or cannot read.
  public var completedSessionIDs: Set<String>
  /// Sessions a previous pass excluded because running reached the threshold.
  /// Kept off while HealthKit cannot be read (`localRuns == nil`, locked);
  /// re-checked once runs can be read so lengthening the session works.
  public var thresholdSessionIDs: Set<String>
  public var now: Date
  /// Falls back to the plan's time zone, then to the device's.
  public var timeZone: TimeZone?
  public var enabled: Bool
  public init(
    plan: JSON, localRuns: [WatchRunSummary]? = [], serverRuns: [WatchRunSummary] = [],
    finishedSessionIDs: Set<String> = [], completedPlanIDs: Set<UUID> = [], issuedPlanIDs: [String: Set<UUID>] = [:],
    completedSessionIDs: Set<String> = [], thresholdSessionIDs: Set<String> = [],
    now: Date, timeZone: TimeZone? = nil, enabled: Bool = true
  ) {
    self.plan = plan
    self.localRuns = localRuns
    self.serverRuns = serverRuns
    self.finishedSessionIDs = finishedSessionIDs
    self.completedPlanIDs = completedPlanIDs
    self.issuedPlanIDs = issuedPlanIDs
    self.completedSessionIDs = completedSessionIDs
    self.thresholdSessionIDs = thresholdSessionIDs
    self.now = now
    self.timeZone = timeZone
    self.enabled = enabled
  }
}

/// The planner's verdict for one pass: what the watch should hold and, when
/// today's primary session is left off, why.
public struct WatchScheduleDecision: Equatable, Sendable {
  public enum Reason: String, Equatable, Sendable {
    /// The server judged the session done.
    case outcomeDone
    /// Completed or skipped in the App.
    case finishedInApp
    /// The watch reports one of the session's plans complete.
    case watchCompleted
    /// A local run was started from one of the session's plans.
    case ranFromWatch
    /// The day's running reached the server's completion threshold.
    case thresholdReached
    /// The ledger already records the session as completed today.
    case recorded
    /// The server judged the session missed.
    case outcomeMissed
    /// No usable watch projection (older server, or none could be built).
    case noProjection

    /// A completion this pass concluded, to be recorded in the ledger.
    public var records: Bool {
      switch self {
      case .outcomeDone, .finishedInApp, .watchCompleted, .ranFromWatch, .thresholdReached: true
      default: false
      }
    }
    /// The session counts as completed today.
    public var completed: Bool { records || self == .recorded }
  }
  public struct Exclusion: Equatable, Sendable {
    public var sessionID: String
    /// yyyy-MM-dd in the plan's time zone.
    public var date: String
    public var reason: Reason
    public init(sessionID: String, date: String, reason: Reason) {
      self.sessionID = sessionID
      self.date = date
      self.reason = reason
    }
  }
  public var desired: DesiredWatchWorkout?
  /// Today's primary session, whether or not it goes on the watch.
  public var primarySessionID: String?
  public var excluded: Exclusion?
  public init(desired: DesiredWatchWorkout? = nil, primarySessionID: String? = nil, excluded: Exclusion? = nil) {
    self.desired = desired
    self.primarySessionID = primarySessionID
    self.excluded = excluded
  }
}

public enum WatchSchedulePlanner {
  /// The plan's time zone, else the device's.
  public static func timeZone(plan: JSON) -> TimeZone {
    TimeZone(identifier: plan.string("timezone")) ?? TimeZone(identifier: plan["effective"].string("timezone")) ?? .current
  }

  public static func calendar(_ zone: TimeZone) -> Calendar {
    var c = Calendar(identifier: .gregorian)
    c.timeZone = zone
    return c
  }

  public static func day(_ date: Date, in zone: TimeZone) -> String {
    let c = calendar(zone).dateComponents([.year, .month, .day], from: date)
    return String(format: "%04d-%02d-%02d", c.year ?? 0, c.month ?? 0, c.day ?? 0)
  }

  /// The day's running: the larger of this device's and the server's totals,
  /// so a run counts once whether or not it has been uploaded yet.
  public static func runTotals(_ input: WatchScheduleInput, day: String, zone: TimeZone) -> (seconds: Double, meters: Double) {
    func sum(_ runs: [WatchRunSummary]) -> (Double, Double) {
      runs.filter { Self.day($0.start, in: zone) == day }.reduce((0, 0)) { ($0.0 + $1.durationS, $0.1 + $1.distanceM) }
    }
    let local = sum(input.localRuns ?? []), server = sum(input.serverRuns)
    return (max(local.0, server.0), max(local.1, server.1))
  }

  /// The day's candidates in selection order: user-added, then user-modified,
  /// then generated; ties by slot and session ID.
  public static func candidates(_ plan: JSON, day: String) -> [ProductSession] {
    func rank(_ s: ProductSession) -> Int { s.origin == "user_added" ? 0 : s.modified ? 1 : 2 }
    return plan["effective"]["sessions"].list.map(ProductSession.init)
      .filter { $0.date == day && $0.type != "REST" && $0.raw.string("status") == "scheduled" }
      .sorted {
        let a = (rank($0), Int($0.raw.number("slot") ?? 0), $0.id), b = (rank($1), Int($1.raw.number("slot") ?? 0), $1.id)
        return a < b
      }
  }

  /// At most one workout: today's primary session, unless it is done,
  /// finished in the App, run from the watch, or reached its completion
  /// threshold. A second session of the same day never moves up.
  public static func desired(_ input: WatchScheduleInput) -> DesiredWatchWorkout? { evaluate(input).desired }

  /// `desired` with the reason today's primary session stays off the watch.
  public static func evaluate(_ input: WatchScheduleInput) -> WatchScheduleDecision {
    var decision = WatchScheduleDecision()
    guard input.enabled, input.plan != .null, input.plan["active"] != .bool(false), input.plan["effective"] != .null else {
      return decision
    }
    let zone = input.timeZone ?? timeZone(plan: input.plan)
    let today = day(input.now, in: zone)
    guard let primary = candidates(input.plan, day: today).first else { return decision }
    decision.primarySessionID = primary.id
    func excluded(_ reason: WatchScheduleDecision.Reason) -> WatchScheduleDecision {
      decision.excluded = WatchScheduleDecision.Exclusion(sessionID: primary.id, date: today, reason: reason)
      return decision
    }
    if primary.outcome == "done" { return excluded(.outcomeDone) }
    if primary.outcome == "missed" { return excluded(.outcomeMissed) }
    if input.completedSessionIDs.contains(primary.id) { return excluded(.recorded) }
    if input.localRuns == nil, input.thresholdSessionIDs.contains(primary.id) { return excluded(.recorded) }
    if input.finishedSessionIDs.contains(primary.id) { return excluded(.finishedInApp) }
    let workout = primary.watchWorkout
    var issued = input.issuedPlanIDs[primary.id] ?? []
    if let id = workout?.planID { issued.insert(id) }
    if !issued.isDisjoint(with: input.completedPlanIDs) { return excluded(.watchCompleted) }
    if (input.localRuns ?? []).contains(where: { $0.planID.map(issued.contains) == true }) { return excluded(.ranFromWatch) }
    let totals = runTotals(input, day: today, zone: zone)
    if workout?.completion?.reached(seconds: totals.seconds, meters: totals.meters) == true { return excluded(.thresholdReached) }
    guard let workout, let planID = workout.planID else { return excluded(.noProjection) }
    let parts = today.split(separator: "-").compactMap { Int($0) }
    guard parts.count == 3 else { return excluded(.noProjection) }
    decision.desired = DesiredWatchWorkout(
      planID: planID, sessionID: primary.id, date: today, year: parts[0], month: parts[1], day: parts[2], workout: workout)
    return decision
  }
}

extension ProductSession {
  public var origin: String { raw.string("origin") }
  /// The server's Apple Watch projection; nil for sessions that cannot go on
  /// the watch (done, missed, rest, history responses) or older servers.
  /// Decodes the whole structure; render paths use `hasWatchWorkout` and
  /// `watchCompletion` instead.
  public var watchWorkout: WatchWorkout? {
    let w = raw["watchWorkout"]
    guard w != .null, let data = try? JSONEncoder().encode(w) else { return nil }
    return try? JSONDecoder().decode(WatchWorkout.self, from: data)
  }
  /// Whether the server sent a watch projection, without decoding it.
  public var hasWatchWorkout: Bool { raw["watchWorkout"] != .null }
  /// The projection's completion threshold, read straight from the JSON.
  public var watchCompletion: WatchCompletion? {
    let c = raw["watchWorkout"]["completion"]
    guard c != .null else { return nil }
    return WatchCompletion(minRunS: c.number("minRunS"), minRunM: c.number("minRunM"))
  }
  /// Whether "start training" applies: a scheduled running session that is
  /// not done or missed, not in the past, and whose completion threshold the
  /// day's running has not reached. A short warm-up logged before the main
  /// run (outcome partial) still allows the start. `runnable` keeps its
  /// meaning (the session is scheduled), which the field-test flow relies on.
  public func canStart(today: String, todayRunSeconds: Double = 0, todayRunDistanceM: Double = 0) -> Bool {
    guard runnable, outcome != "done", outcome != "missed" else { return false }
    if !today.isEmpty && date < today { return false }
    if date == today, watchCompletion?.reached(seconds: todayRunSeconds, meters: todayRunDistanceM) == true {
      return false
    }
    return true
  }
}

extension ProductSnapshot {
  /// The plan day's synced running totals (server Workouts only).
  public func runTotals(on day: String) -> (seconds: Double, meters: Double) {
    let zone = WatchSchedulePlanner.timeZone(plan: plan)
    let input = WatchScheduleInput(plan: plan, serverRuns: WatchRunSummary.synced(workouts), now: Date(), timeZone: zone)
    return WatchSchedulePlanner.runTotals(input, day: day, zone: zone)
  }
  /// `canStart` against today and today's synced runs.
  public func canStart(_ session: ProductSession, now: Date = Date()) -> Bool {
    let today = effectiveToday(now: now)
    let totals = session.date == today ? runTotals(on: today) : (seconds: 0, meters: 0)
    return session.canStart(today: today, todayRunSeconds: totals.seconds, todayRunDistanceM: totals.meters)
  }
  /// The server's today, unless the overview is missing or failed to load
  /// while the plan's own time zone has already moved on (offline the next
  /// morning): then the device clock in the plan's time zone. The watch
  /// switches days the same way, so both sides agree.
  public func effectiveToday(now: Date = Date()) -> String {
    let server = today
    guard plan != .null else { return server }
    let local = WatchSchedulePlanner.day(now, in: WatchSchedulePlanner.timeZone(plan: plan))
    return server.isEmpty || (failures["overview"] != nil && local > server) ? local : server
  }
}
