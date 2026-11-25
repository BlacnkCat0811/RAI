import Foundation
import ProductCore
@preconcurrency import WorkoutKit

/// The only file that touches the watch schedule (scripts/check-product-
/// boundaries.py confines it to this directory). It reconciles the RAI
/// workouts on the watch to the planner's desired state: at most one workout,
/// today's. The scheduler's writes report no errors, so every pass reads the
/// schedule back and reports what is actually there.

/// Authorization without WorkoutKit types, for callers outside this directory.
enum WatchScheduleAuthorization: String, Sendable {
  case notDetermined, restricted, denied, authorized
}

protocol WatchWorkoutScheduling: Sendable {
  var isSupported: Bool { get }
  var maxCount: Int { get }
  func authorization() async -> WatchScheduleAuthorization
  func requestAuthorization() async -> WatchScheduleAuthorization
  func scheduledWorkouts() async -> [ScheduledWorkoutPlan]
  func schedule(_ plan: WorkoutPlan, at date: DateComponents) async
  func remove(_ plan: WorkoutPlan, at date: DateComponents) async
  func removeAllWorkouts() async
}

/// The system scheduler. Every call goes through here, so WorkoutScheduler
/// (not Sendable) never crosses an isolation boundary as a value.
struct SystemWatchScheduler: WatchWorkoutScheduling {
  var isSupported: Bool { WorkoutScheduler.isSupported }
  var maxCount: Int { WorkoutScheduler.maxAllowedScheduledWorkoutCount }
  func authorization() async -> WatchScheduleAuthorization { Self.map(await WorkoutScheduler.shared.authorizationState) }
  func requestAuthorization() async -> WatchScheduleAuthorization { Self.map(await WorkoutScheduler.shared.requestAuthorization()) }
  func scheduledWorkouts() async -> [ScheduledWorkoutPlan] { await WorkoutScheduler.shared.scheduledWorkouts }
  func schedule(_ plan: WorkoutPlan, at date: DateComponents) async { await WorkoutScheduler.shared.schedule(plan, at: date) }
  func remove(_ plan: WorkoutPlan, at date: DateComponents) async { await WorkoutScheduler.shared.remove(plan, at: date) }
  func removeAllWorkouts() async { await WorkoutScheduler.shared.removeAllWorkouts() }
  private static func map(_ s: WorkoutScheduler.AuthorizationState) -> WatchScheduleAuthorization {
    switch s {
    case .authorized: return .authorized
    case .denied: return .denied
    case .restricted: return .restricted
    default: return .notDetermined
    }
  }
}

struct WatchReconcileResult: Sendable, Equatable {
  enum Status: String, Sendable, Codable {
    /// No paired watch that takes custom workouts (always on Simulator).
    case unsupported
    case notAuthorized, denied
    /// Today's workout is on the watch, confirmed by reading it back.
    case synced
    /// Nothing should be on the watch, and nothing is.
    case rest
    /// The read-back differs from the desired state.
    case unconfirmed
    /// Today's workout cannot be expressed as a WorkoutKit workout.
    case invalid
  }
  var status: Status
  var desired: DesiredWatchWorkout?
  /// Plans the watch reported complete in this pass.
  var completedPlanIDs: Set<UUID> = []
  /// Schedule writes this pass made (0 for an unchanged watch).
  var writes = 0
}

enum WatchScheduleReconciler {
  static func components(_ d: DesiredWatchWorkout) -> DateComponents {
    DateComponents(calendar: Calendar(identifier: .gregorian), year: d.year, month: d.month, day: d.day)
  }
  /// Only year, month and day are compared; the system may add fields when it
  /// reads a schedule back.
  static func sameDay(_ c: DateComponents, _ d: DesiredWatchWorkout) -> Bool {
    c.year == d.year && c.month == d.month && c.day == d.day
  }
  static func matches(_ entries: [ScheduledWorkoutPlan], _ target: DesiredWatchWorkout) -> Bool {
    entries.count == 1 && entries[0].plan.id == target.planID && sameDay(entries[0].date, target) && !entries[0].complete
  }

  /// One pass. `desired` receives the plans the watch reports complete, so a
  /// workout run from the watch is never removed and then scheduled again.
  static func reconcile(
    _ scheduler: any WatchWorkoutScheduling, desired: @Sendable (Set<UUID>) -> DesiredWatchWorkout?
  ) async -> WatchReconcileResult {
    guard scheduler.isSupported else { return WatchReconcileResult(status: .unsupported) }
    switch await scheduler.authorization() {
    case .authorized: break
    case .denied, .restricted: return WatchReconcileResult(status: .denied)
    case .notDetermined: return WatchReconcileResult(status: .notAuthorized)
    }
    let actual = await scheduler.scheduledWorkouts()
    let completed = Set(actual.filter(\.complete).map(\.plan.id))
    var writes = 0
    guard let target = desired(completed) else {
      if !actual.isEmpty {
        await scheduler.removeAllWorkouts()
        writes += 1
      }
      let after = writes == 0 ? actual : await scheduler.scheduledWorkouts()
      return WatchReconcileResult(status: after.isEmpty ? .rest : .unconfirmed, completedPlanIDs: completed, writes: writes)
    }
    if matches(actual, target) {
      return WatchReconcileResult(status: .synced, desired: target, completedPlanIDs: completed)
    }
    // Remove everything that is not today's target: completed, other days,
    // replaced prescriptions, duplicates. Each entry is removed with its own
    // plan and date as the system returned them.
    var kept = false
    for entry in actual {
      if !kept, !entry.complete, entry.plan.id == target.planID, sameDay(entry.date, target) {
        kept = true
        continue
      }
      await scheduler.remove(entry.plan, at: entry.date)
      writes += 1
    }
    if !kept {
      guard let plan = try? WatchWorkoutPublisher.plan(target.workout, id: target.planID) else {
        return WatchReconcileResult(status: .invalid, desired: target, completedPlanIDs: completed, writes: writes)
      }
      if scheduler.maxCount > 0 {
        await scheduler.schedule(plan, at: components(target))
        writes += 1
      }
    }
    let after = await scheduler.scheduledWorkouts()
    return WatchReconcileResult(
      status: matches(after, target) ? .synced : .unconfirmed, desired: target, completedPlanIDs: completed, writes: writes)
  }
}

/// Per-session device ledger: every watch plan issued for a session, by day,
/// and which of them the watch reported complete. It outlives the removal of
/// a workout from the watch, so a completed session is never scheduled again,
/// also after the server re-prices it under a new plan ID. Plan IDs, dates
/// and session IDs only; no health values.
struct WatchScheduleLedger: Codable, Equatable, Sendable {
  struct Entry: Codable, Equatable, Sendable {
    var date: String
    var sessionID: String
    var planIDs: [UUID]
    var completed: [UUID]
  }
  var entries: [Entry] = []

  mutating func issue(_ planID: UUID, session: String, date: String) {
    if let i = entries.firstIndex(where: { $0.date == date && $0.sessionID == session }) {
      if !entries[i].planIDs.contains(planID) { entries[i].planIDs.append(planID) }
    } else {
      entries.append(Entry(date: date, sessionID: session, planIDs: [planID], completed: []))
    }
  }
  mutating func complete(_ ids: Set<UUID>) {
    for i in entries.indices {
      for id in entries[i].planIDs where ids.contains(id) && !entries[i].completed.contains(id) {
        entries[i].completed.append(id)
      }
    }
  }
  mutating func prune(before day: String) { entries.removeAll { $0.date < day } }
  /// Session → plans issued on `date`.
  func issued(on date: String) -> [String: Set<UUID>] {
    entries.filter { $0.date == date }.reduce(into: [:]) { $0[$1.sessionID, default: []].formUnion($1.planIDs) }
  }
  var completedPlanIDs: Set<UUID> { Set(entries.flatMap(\.completed)) }
  /// Every plan issued for a session on any retained day.
  func planIDs(session: String) -> Set<UUID> { Set(entries.filter { $0.sessionID == session }.flatMap(\.planIDs)) }
}
