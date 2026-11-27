import Foundation
import SyncCore

public enum RunningStatisticsPeriod: String, CaseIterable, Identifiable, Sendable {
  case week, month, year
  public var id: String { rawValue }
  public var title: String {
    switch self {
    case .week: "周"
    case .month: "月"
    case .year: "年"
    }
  }

  fileprivate var component: Calendar.Component {
    switch self {
    case .week: .weekOfYear
    case .month: .month
    case .year: .year
    }
  }

  fileprivate var bucketComponent: Calendar.Component { self == .year ? .month : .day }
}

/// All grouping uses the dataset's Gregorian calendar. Weeks start Monday.
public struct RunningStatisticsWindow: Equatable, Sendable {
  public let period: RunningStatisticsPeriod
  public let start: Date
  public let end: Date
  public let timezone: String
  public var calendar: Calendar { Self.calendar(in: TimeZone(identifier: timezone) ?? .current) }

  private static func calendar(in timezone: TimeZone) -> Calendar {
    var calendar = Calendar(identifier: .gregorian)
    calendar.timeZone = timezone
    calendar.firstWeekday = 2
    calendar.minimumDaysInFirstWeek = 4
    return calendar
  }

  public init(period: RunningStatisticsPeriod, containing date: Date, timezone: TimeZone) {
    self.period = period
    self.timezone = timezone.identifier
    let interval = Self.calendar(in: timezone).dateInterval(of: period.component, for: date)!
    start = interval.start
    end = interval.end
  }

  public func shifted(_ amount: Int) -> Self {
    let date = calendar.date(byAdding: period.component, value: amount, to: start)!
    return Self(period: period, containing: date, timezone: calendar.timeZone)
  }

  public func contains(_ date: Date) -> Bool { date >= start && date < end }

  public var chartIntervals: [DateInterval] {
    let calendar = calendar
    var result: [DateInterval] = []
    var date = start
    while date < end, let interval = calendar.dateInterval(of: period.bucketComponent, for: date) {
      result.append(interval)
      date = interval.end
    }
    return result
  }

  fileprivate var readIntervals: [DateInterval] {
    period == .year ? chartIntervals : [DateInterval(start: start, end: end)]
  }
}

public struct WorkoutDistanceZone: Codable, Sendable {
  public let zone: String
  public let distanceMeters: Double
}

/// Computed on unsampled observations by the server, never from whole-run averages.
public struct WorkoutDistanceDistribution: Codable, Sendable {
  public let policyVersion: String
  public let pace: [WorkoutDistanceZone]
  public let heartRate: [WorkoutDistanceZone]
  public let paceUnknownMeters: Double
  public let heartRateUnknownMeters: Double
  public let heartRateProfileID: String
  public let totalDistanceMeters: Double
}

public struct RunningStatisticsBucket: Identifiable, Sendable {
  public let date: Date
  public private(set) var distanceMeters: Double?
  public private(set) var durationSeconds: Double = 0
  public private(set) var load: Double?
  public private(set) var count = 0
  public private(set) var missingDistanceCount = 0
  public private(set) var missingLoadCount = 0
  public var id: Date { date }

  fileprivate mutating func add(_ workout: RunningStatisticsWorkout) {
    count += 1
    durationSeconds += workout.durationS
    if let meters = workout.distanceM {
      distanceMeters = (distanceMeters ?? 0) + meters
    } else {
      missingDistanceCount += 1
    }
    if let value = workout.load {
      load = (load ?? 0) + value
    } else {
      missingLoadCount += 1
    }
  }
}

public struct RunningStatisticsZone: Identifiable, Sendable {
  public let id: String
  public var title: String { FiveZoneText.name(zone: id, label: "") }
  public fileprivate(set) var distanceMeters: Double = 0
}

public struct RunningStatistics: Sendable {
  public let window: RunningStatisticsWindow
  public let includesReview: Bool
  public private(set) var total: RunningStatisticsBucket
  public private(set) var buckets: [RunningStatisticsBucket]
  public private(set) var pace = (1...5).map { RunningStatisticsZone(id: "Z\($0)") }
  public private(set) var paceWorkoutCount = 0
  public private(set) var heartRateWorkoutCount = 0
  private var weightedHeartRate: Double = 0
  private var heartRateDuration: Double = 0

  public var averageHeartRate: Double? { heartRateDuration > 0 ? weightedHeartRate / heartRateDuration : nil }
  public var classifiedMeters: Double { pace.reduce(0) { $0 + $1.distanceMeters } }
  public var dominantZone: RunningStatisticsZone? {
    pace.filter { $0.distanceMeters > 0 }.max { $0.distanceMeters < $1.distanceMeters }
  }

  public init(window: RunningStatisticsWindow, includesReview: Bool = true) {
    self.window = window
    self.includesReview = includesReview
    total = RunningStatisticsBucket(date: window.start)
    buckets = window.chartIntervals.map { RunningStatisticsBucket(date: $0.start) }
  }

  mutating func add(_ workout: RunningStatisticsWorkout) {
    let date = workout.date
    guard window.contains(date),
      let bucket = window.calendar.dateInterval(of: window.period.bucketComponent, for: date),
      let index = buckets.firstIndex(where: { $0.date == bucket.start })
    else { return }

    total.add(workout)
    buckets[index].add(workout)
    if let bpm = workout.averageHeartRateBpm, bpm.isFinite, bpm > 0, workout.durationS > 0 {
      weightedHeartRate += bpm * workout.durationS
      heartRateDuration += workout.durationS
      heartRateWorkoutCount += 1
    }

    guard Set(workout.paceZones.map(\.zone)) == Set(pace.map(\.id)),
      workout.paceZones.count == pace.count,
      workout.paceZones.allSatisfy({ $0.distanceMeters.isFinite && $0.distanceMeters >= 0 }),
      workout.paceZones.contains(where: { $0.distanceMeters > 0 })
    else { return }

    let distanceByZone = Dictionary(uniqueKeysWithValues: workout.paceZones.map { ($0.zone, $0.distanceMeters) })
    for i in pace.indices {
      pace[i].distanceMeters += distanceByZone[pace[i].id, default: 0]
    }
    paceWorkoutCount += 1
  }
}

struct RunningStatisticsWorkout: Decodable, Sendable {
  let workoutID: String
  let startUs: Int64
  let durationS: Double
  let distanceM: Double?
  let load: Double?
  let averageHeartRateBpm: Double?
  let paceZones: [WorkoutDistanceZone]

  var date: Date { Date(timeIntervalSince1970: Double(startUs) / 1_000_000) }
}

enum RunningStatisticsReader {
  /// Windows are small enough for the bounded server read. The year uses one
  /// window per month, with up to three reads in flight. A failed window
  /// fails the period so totals never silently omit it.
  static func read(
    window: RunningStatisticsWindow,
    batch: @escaping @Sendable (DateInterval) async throws -> [RunningStatisticsWorkout],
    legacy: @Sendable () async throws -> [RunningStatisticsWorkout]
  ) async throws -> RunningStatistics {
    do {
      let intervals = window.readIntervals
      var workouts = try await batch(intervals[0])
      for start in stride(from: 1, to: intervals.count, by: 3) {
        let next = try await withThrowingTaskGroup(of: [RunningStatisticsWorkout].self) { group in
          for interval in intervals[start..<min(start + 3, intervals.count)] {
            group.addTask { try await batch(interval) }
          }
          var next: [RunningStatisticsWorkout] = []
          for try await items in group { next += items }
          return next
        }
        workouts += next
      }
      return try summarize(workouts, in: window, includesReview: true)
    } catch let error as UploadError where error.status == 404 || error.status == 405
      || (error.status == 422 && error.code == "invalid_product_query")
    {
      return try summarize(await legacy(), in: window, includesReview: false)
    }
  }

  private static func summarize(
    _ workouts: [RunningStatisticsWorkout], in window: RunningStatisticsWindow, includesReview: Bool
  ) throws -> RunningStatistics {
    try Task.checkCancellation()
    var result = RunningStatistics(window: window, includesReview: includesReview)
    var ids: Set<String> = []
    for workout in workouts.sorted(by: { ($0.startUs, $0.workoutID) < ($1.startUs, $1.workoutID) }) {
      guard !workout.workoutID.isEmpty, workout.durationS.isFinite, workout.durationS >= 0,
        workout.distanceM.map({ $0.isFinite && $0 >= 0 }) ?? true,
        workout.load.map({ $0.isFinite && $0 >= 0 }) ?? true
      else { throw SyncFailure.invalid("statistics_workout_invalid") }
      if ids.insert(workout.workoutID.lowercased()).inserted { result.add(workout) }
    }
    return result
  }
  /// Server answers indicating a statistics window was too dense or slow to
  /// finish inside one request or database timeout budget, so splitting the
  /// interval into disjoint halves can succeed.
  public static func shouldSplitWindow(_ error: UploadError) -> Bool {
    [
      "statistics_window_too_large",
      "request_timeout",
      "database_statement_timeout_or_cancel",
      "database_transaction_timeout",
    ].contains(error.code)
  }
  /// Timeouts are split no finer than one day: one day holds few runs, so a
  /// timeout there means the server is slow, and halving further would only
  /// send about twenty sequential requests that each wait for the timeout.
  /// A window with too many runs keeps splitting to whole seconds.
  public static let minimumTimeoutSplit: TimeInterval = 86_400
  public static func canSplit(_ error: UploadError, duration: TimeInterval) -> Bool {
    guard shouldSplitWindow(error) else { return false }
    return duration > (error.code == "statistics_window_too_large" ? 1 : minimumTimeoutSplit)
  }
}

extension ProductAPI {
  public func runningStatistics(window: RunningStatisticsWindow) async throws -> RunningStatistics {
    try await RunningStatisticsReader.read(window: window, batch: { interval in
      try await self.runningStatisticsBatch(interval)
    }, legacy: {
      try await self.legacyStatisticsWorkouts(window)
    })
  }

  private func runningStatisticsBatch(_ interval: DateInterval) async throws -> [RunningStatisticsWorkout] {
    try Task.checkCancellation()
    var lockRetry = 0
    while true {
      do {
        let raw = try await get("/v2/workouts/running-statistics", query: [
          "fromUs": String(Int64((interval.start.timeIntervalSince1970 * 1e6).rounded())),
          "toUs": String(Int64((interval.end.timeIntervalSince1970 * 1e6).rounded())),
        ])
        struct Batch: Decodable { let items: [RunningStatisticsWorkout] }
        return try JSONDecoder().decode(Batch.self, from: raw.data()).items
      } catch let error as UploadError where error.status == 503 && error.code == "database_lock_timeout"
        && lockRetry < 2 && (error.retryAfter ?? 0) <= 10
      {
        try await Task.sleep(for: .seconds(max(Double(1 << lockRetry), error.retryAfter ?? 0)))
        lockRetry += 1
      } catch let error as UploadError
        where RunningStatisticsReader.canSplit(error, duration: interval.duration)
      {
        // A dense window or many replayed reviews can exceed the list,
        // request or database timeout budget. Split it into disjoint reads before failing.
        let middle = interval.start.addingTimeInterval(interval.duration / 2)
        let first = try await runningStatisticsBatch(DateInterval(start: interval.start, end: middle))
        let second = try await runningStatisticsBatch(DateInterval(start: middle, end: interval.end))
        return first + second
      }
    }
  }

  private func legacyStatisticsWorkouts(_ window: RunningStatisticsWindow) async throws -> [RunningStatisticsWorkout] {
    var workouts: [RunningStatisticsWorkout] = []
    var cursor = ""
    var cursors: Set<String> = []
    repeat {
      try Task.checkCancellation()
      guard cursors.insert(cursor).inserted else { throw SyncFailure.invalid("statistics_cursor_cycle") }
      var query = ["limit": "50"]
      if !cursor.isEmpty { query["before"] = cursor }
      let response = try await get("/v2/workouts", query: query)
      guard case .array(let items) = response["items"], case .string(let next) = response["next"] else {
        throw SyncFailure.invalid("statistics_page_invalid")
      }
      cursor = next
      for item in items {
        let workout = ProductWorkout(item)
        guard !workout.id.isEmpty, case .int(let startUs) = item["startUs"] else {
          throw SyncFailure.invalid("statistics_workout_invalid")
        }
        if workout.date < window.start { cursor = ""; break }
        if window.contains(workout.date), item.number("activityType") == 37 {
          workouts.append(RunningStatisticsWorkout(workoutID: workout.id, startUs: startUs,
            durationS: item.number("durationS") ?? 0, distanceM: item.number("distanceM"),
            load: workout.metric("workout_load"), averageHeartRateBpm: nil, paceZones: []))
        }
      }
    } while !cursor.isEmpty
    return workouts
  }
}

/// Main-actor owned request identity prevents late period/session results publishing.
public struct RunningStatisticsRequests: Sendable {
  private var active: UUID?
  public init() {}
  public mutating func begin() -> UUID {
    let value = UUID()
    active = value
    return value
  }
  public mutating func invalidate() { active = nil }
  public func accepts(_ value: UUID) -> Bool { active == value }
}

/// Recently viewed statistics windows, so switching back to a period paints at
/// once. Each entry records the home refresh revision it was read under: an
/// entry of an older revision is still shown, then revalidated.
public struct RunningStatisticsCache: Sendable {
  public struct Entry: Sendable {
    public let statistics: RunningStatistics
    public let revision: Int
  }
  public let limit: Int
  private var entries: [String: Entry] = [:]
  private var order: [String] = []
  public init(limit: Int = 12) { self.limit = max(1, limit) }
  public static func key(_ window: RunningStatisticsWindow) -> String {
    "\(window.period.rawValue)|\(window.start.timeIntervalSince1970)|\(window.end.timeIntervalSince1970)|\(window.timezone)"
  }
  public func entry(for window: RunningStatisticsWindow) -> Entry? {
    guard let entry = entries[Self.key(window)], entry.statistics.window == window else { return nil }
    return entry
  }
  public mutating func store(_ statistics: RunningStatistics, revision: Int) {
    let key = Self.key(statistics.window)
    order.removeAll { $0 == key }
    order.append(key)
    entries[key] = Entry(statistics: statistics, revision: revision)
    while order.count > limit { entries.removeValue(forKey: order.removeFirst()) }
  }
  public mutating func removeAll() {
    entries = [:]
    order = []
  }
}
