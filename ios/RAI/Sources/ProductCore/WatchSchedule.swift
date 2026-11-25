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
  /// HealthKit runs on this device; `planID` set when started from a watch plan.
  public var localRuns: [WatchRunSummary]
  /// Runs the server has synced.
  public var serverRuns: [WatchRunSummary]
  /// Sessions completed or skipped in the App (training executions).
  public var finishedSessionIDs: Set<String>
  /// Watch plans the watch reports complete (`ScheduledWorkoutPlan.complete`).
  public var completedPlanIDs: Set<UUID>
  /// Session → every watch plan ID issued for it today (the device ledger).
  public var issuedPlanIDs: [String: Set<UUID>]
  public var now: Date
  /// Falls back to the plan's time zone, then to the device's.
  public var timeZone: TimeZone?
  public var enabled: Bool
  public init(
    plan: JSON, localRuns: [WatchRunSummary] = [], serverRuns: [WatchRunSummary] = [],
    finishedSessionIDs: Set<String> = [], completedPlanIDs: Set<UUID> = [], issuedPlanIDs: [String: Set<UUID>] = [:],
    now: Date, timeZone: TimeZone? = nil, enabled: Bool = true
  ) {
    self.plan = plan
    self.localRuns = localRuns
    self.serverRuns = serverRuns
    self.finishedSessionIDs = finishedSessionIDs
    self.completedPlanIDs = completedPlanIDs
    self.issuedPlanIDs = issuedPlanIDs
    self.now = now
    self.timeZone = timeZone
    self.enabled = enabled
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
    let local = sum(input.localRuns), server = sum(input.serverRuns)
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
  public static func desired(_ input: WatchScheduleInput) -> DesiredWatchWorkout? {
    guard input.enabled, input.plan != .null, input.plan["active"] != .bool(false), input.plan["effective"] != .null else { return nil }
    let zone = input.timeZone ?? timeZone(plan: input.plan)
    let today = day(input.now, in: zone)
    guard let primary = candidates(input.plan, day: today).first else { return nil }
    if primary.outcome == "done" || primary.outcome == "missed" || input.finishedSessionIDs.contains(primary.id) { return nil }
    let workout = primary.watchWorkout
    var issued = input.issuedPlanIDs[primary.id] ?? []
    if let id = workout?.planID { issued.insert(id) }
    if !issued.isDisjoint(with: input.completedPlanIDs) { return nil }
    if input.localRuns.contains(where: { $0.planID.map(issued.contains) == true }) { return nil }
    let totals = runTotals(input, day: today, zone: zone)
    if workout?.completion?.reached(seconds: totals.seconds, meters: totals.meters) == true { return nil }
    guard let workout, let planID = workout.planID else { return nil }
    let parts = today.split(separator: "-").compactMap { Int($0) }
    guard parts.count == 3 else { return nil }
    return DesiredWatchWorkout(
      planID: planID, sessionID: primary.id, date: today, year: parts[0], month: parts[1], day: parts[2], workout: workout)
  }
}

extension ProductSession {
  public var origin: String { raw.string("origin") }
  /// The server's Apple Watch projection; nil for sessions that cannot go on
  /// the watch (done, missed, rest, history responses) or older servers.
  public var watchWorkout: WatchWorkout? {
    let w = raw["watchWorkout"]
    guard w != .null, let data = try? JSONEncoder().encode(w) else { return nil }
    return try? JSONDecoder().decode(WatchWorkout.self, from: data)
  }
  /// Whether "start training" applies: a scheduled running session that is
  /// not done or missed, not in the past, and whose completion threshold the
  /// day's running has not reached. A short warm-up logged before the main
  /// run (outcome partial) still allows the start. `runnable` keeps its
  /// meaning (the session is scheduled), which the field-test flow relies on.
  public func canStart(today: String, todayRunSeconds: Double = 0, todayRunDistanceM: Double = 0) -> Bool {
    guard runnable, outcome != "done", outcome != "missed" else { return false }
    if !today.isEmpty && date < today { return false }
    if date == today, watchWorkout?.completion?.reached(seconds: todayRunSeconds, meters: todayRunDistanceM) == true {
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
  public func canStart(_ session: ProductSession) -> Bool {
    let totals = session.date == today ? runTotals(on: today) : (seconds: 0, meters: 0)
    return session.canStart(today: today, todayRunSeconds: totals.seconds, todayRunDistanceM: totals.meters)
  }
}
