import Foundation
import SyncCore
import Testing
@testable import ProductCore

@Suite struct RunningStatisticsTests {
  private let utc = TimeZone(secondsFromGMT: 0)!
  private func date(_ value: String) -> Date { ISO8601DateFormatter().date(from: value)! }

  private var window: RunningStatisticsWindow {
    RunningStatisticsWindow(period: .week, containing: date("2026-11-11T12:00:00Z"), timezone: utc)
  }

  private func workout(
    _ id: String, _ start: String = "2026-11-11T12:00:00Z", distance: Double? = 5000,
    duration: Double = 1800, load: Double? = nil, heart: Double? = nil, zones: [Double] = []
  ) -> RunningStatisticsWorkout {
    RunningStatisticsWorkout(workoutID: id, startUs: Int64(date(start).timeIntervalSince1970 * 1e6),
      durationS: duration, distanceM: distance, load: load, averageHeartRateBpm: heart,
      paceZones: zones.enumerated().map { WorkoutDistanceZone(zone: "Z\($0.offset + 1)", distanceMeters: $0.element) })
  }

  @Test func mondayWeeksAndCalendarMonthsUseDatasetTimezone() {
    let shanghai = TimeZone(identifier: "Asia/Shanghai")!
    let week = RunningStatisticsWindow(period: .week, containing: date("2026-11-08T17:00:00Z"), timezone: shanghai)
    #expect(week.start == date("2026-11-08T16:00:00Z"))
    #expect(week.chartIntervals.count == 7)
    #expect(week.contains(week.start))
    #expect(!week.contains(week.end))
    let february = RunningStatisticsWindow(period: .month, containing: date("2028-02-11T12:00:00Z"), timezone: shanghai)
    #expect(february.chartIntervals.count == 29)
    #expect(february.shifted(1).chartIntervals.count == 31)
    #expect(february.shifted(-1).shifted(1) == february)
    let dst = RunningStatisticsWindow(period: .week, containing: date("2026-03-08T12:00:00Z"), timezone: TimeZone(identifier: "America/New_York")!)
    #expect(dst.chartIntervals.count == 7)
    #expect(dst.end.timeIntervalSince(dst.start) == 167 * 3600)
  }

  @Test func yearlyReadUsesCalendarMonthsAndAggregatesAllMetrics() async throws {
    let shanghai = TimeZone(identifier: "Asia/Shanghai")!
    let year = RunningStatisticsWindow(period: .year, containing: date("2028-06-01T00:00:00Z"), timezone: shanghai)
    #expect(year.start == date("2027-12-31T16:00:00Z"))
    #expect(year.end == date("2028-12-31T16:00:00Z"))
    #expect(year.chartIntervals.count == 12)
    #expect(year.shifted(-1).shifted(1) == year)
    #expect(year.chartIntervals[1].duration == 29 * 86400)

    let samples = [
      workout("a", "2028-02-29T15:59:59Z", duration: 1200, load: 25, heart: 150, zones: [0, 3000, 0, 1000, 0]),
      workout("b", "2028-02-29T16:00:00Z", distance: 8000, duration: 2400, load: 0, heart: 165, zones: [500, 3500, 500, 0, 0]),
      workout("c", "2028-03-01T08:00:00Z", distance: nil, duration: 3600, zones: [1000]),
      workout("d", "2028-12-31T16:00:00Z"),
    ]
    let recorder = StatisticsRecorder()
    let result = try await RunningStatisticsReader.read(window: year, batch: { interval in
      await recorder.record(interval)
      return samples.filter { $0.date >= interval.start && $0.date < interval.end }
    }, legacy: { throw SyncFailure.invalid("unexpected_legacy") })
    #expect(Set(await recorder.intervals) == Set(year.chartIntervals))
    #expect(result.total.count == 3)
    #expect(result.total.distanceMeters == 13000)
    #expect(result.total.durationSeconds == 7200)
    #expect(result.total.load == 25)
    #expect(result.total.missingDistanceCount == 1)
    #expect(result.total.missingLoadCount == 1)
    #expect(result.buckets[1].distanceMeters == 5000)
    #expect(result.buckets[2].distanceMeters == 8000)
    #expect(result.buckets[2].load == 0)
    #expect(result.buckets[3].load == nil)
    #expect(result.buckets[2].durationSeconds == 6000)
    #expect(result.heartRateWorkoutCount == 2)
    #expect(result.averageHeartRate == 160)
    #expect(result.paceWorkoutCount == 2)
    #expect(result.classifiedMeters == 8500)
    #expect(result.dominantZone?.id == "Z2")
  }

  @Test func missingPaceAndHeartRateStayUnknownAndIDsAreDeduplicated() async throws {
    let sample = workout("a", heart: 0, zones: [0, 0, 0, 0, 0])
    let result = try await RunningStatisticsReader.read(window: window, batch: { _ in [sample, sample] }, legacy: { [] })
    #expect(result.total.count == 1)
    #expect(result.total.load == nil)
    #expect(result.averageHeartRate == nil)
    #expect(result.dominantZone == nil)
  }

  @Test func obsoleteServerKeepsWorkoutTotalsAndTransientFailuresFailThePeriod() async throws {
    let sample = workout("a", load: 145)
    let old = try await RunningStatisticsReader.read(window: window, batch: { _ in
      throw UploadError(code: "invalid_product_query", status: 422)
    }, legacy: { [sample] })
    #expect(!old.includesReview)
    #expect(old.total.load == 145)
    #expect(old.total.count == 1)
    #expect(old.averageHeartRate == nil)
    #expect(old.dominantZone == nil)

    let year = RunningStatisticsWindow(period: .year, containing: window.start, timezone: utc)
    await #expect(throws: UploadError.self) {
      try await RunningStatisticsReader.read(window: year, batch: { interval in
        if interval.start != year.start { throw UploadError(code: "server_unavailable", status: 503) }
        return []
      }, legacy: { [] })
    }
  }

  @Test func statisticsCacheKeepsRecentWindowsWithTheirRevision() {
    var cache = RunningStatisticsCache(limit: 2)
    let week = window, previous = window.shifted(-1), older = window.shifted(-2)
    cache.store(RunningStatistics(window: week), revision: 1)
    cache.store(RunningStatistics(window: previous), revision: 2)
    #expect(cache.entry(for: week)?.revision == 1)
    // Reading `week` again moves it to the newest place.
    cache.store(RunningStatistics(window: week), revision: 3)
    cache.store(RunningStatistics(window: older), revision: 3)
    #expect(cache.entry(for: previous) == nil)
    #expect(cache.entry(for: week)?.revision == 3)
    let month = RunningStatisticsWindow(period: .month, containing: week.start, timezone: utc)
    #expect(cache.entry(for: month) == nil)
    cache.removeAll()
    #expect(cache.entry(for: week) == nil)
  }
  @Test func databaseTimeoutCodesTriggerStatisticsWindowSplit() async throws {
    for code in ["statistics_window_too_large", "request_timeout", "database_statement_timeout_or_cancel", "database_transaction_timeout"] {
      #expect(RunningStatisticsReader.shouldSplitWindow(UploadError(code: code, status: 503)))
    }
    for code in ["database_lock_timeout", "temporarily_unavailable", "invalid_statistics_window"] {
      #expect(!RunningStatisticsReader.shouldSplitWindow(UploadError(code: code, status: 503)))
    }

    let day: TimeInterval = 86_400
    let timeout = UploadError(code: "database_statement_timeout_or_cancel", status: 503)
    #expect(RunningStatisticsReader.canSplit(timeout, duration: 2 * day))
    #expect(!RunningStatisticsReader.canSplit(timeout, duration: day))
    #expect(!RunningStatisticsReader.canSplit(UploadError(code: "request_timeout", status: 504), duration: day / 2))
    #expect(RunningStatisticsReader.canSplit(UploadError(code: "statistics_window_too_large", status: 422), duration: day / 2))
    #expect(!RunningStatisticsReader.canSplit(UploadError(code: "database_lock_timeout", status: 503), duration: 2 * day))

    let config = URLSessionConfiguration.ephemeral
    config.protocolClasses = [StatisticsSplitURLProtocol.self]
    let session = URLSession(configuration: config)
    defer {
      session.invalidateAndCancel()
      StatisticsSplitURLProtocol.reset()
    }
    StatisticsSplitURLProtocol.failWholeWindow(start: window.start, end: window.end, code: "database_statement_timeout_or_cancel")
    let client = RAIAPIClient(baseURL: URL(string: "https://synthetic.invalid")!, token: "synthetic", session: session)
    let result = try await ProductAPI(client: client).runningStatistics(window: window)
    #expect(result.total.count == 2)
    #expect(result.total.distanceMeters == 12000)
    #expect(StatisticsSplitURLProtocol.requestCount == 3)
  }

  @Test func stalePeriodAndSessionResponsesCannotPublish() {
    var requests = RunningStatisticsRequests()
    let week = requests.begin()
    let month = requests.begin()
    #expect(!requests.accepts(week))
    #expect(requests.accepts(month))
    requests.invalidate()
    #expect(!requests.accepts(month))
    let newSession = requests.begin()
    #expect(!requests.accepts(week))
    #expect(!requests.accepts(month))
    #expect(requests.accepts(newSession))
  }
}

private actor StatisticsRecorder {
  var intervals: [DateInterval] = []
  func record(_ interval: DateInterval) { intervals.append(interval) }
}

private final class StatisticsSplitURLProtocol: URLProtocol, @unchecked Sendable {
  private static let lock = NSLock()
  nonisolated(unsafe) private static var failFromUs: Int64 = 0
  nonisolated(unsafe) private static var failToUs: Int64 = 0
  nonisolated(unsafe) private static var failCode = ""
  nonisolated(unsafe) private static var calls = 0

  static var requestCount: Int { lock.withLock { calls } }

  static func reset() {
    lock.withLock {
      failFromUs = 0; failToUs = 0; failCode = ""; calls = 0
    }
  }

  static func failWholeWindow(start: Date, end: Date, code: String) {
    lock.withLock {
      failFromUs = Int64((start.timeIntervalSince1970 * 1e6).rounded())
      failToUs = Int64((end.timeIntervalSince1970 * 1e6).rounded())
      failCode = code
      calls = 0
    }
  }

  override class func canInit(with request: URLRequest) -> Bool { true }
  override class func canonicalRequest(for request: URLRequest) -> URLRequest { request }

  override func startLoading() {
    let url = request.url!
    let components = URLComponents(url: url, resolvingAgainstBaseURL: false)
    let fromUs = Int64(components?.queryItems?.first(where: { $0.name == "fromUs" })?.value ?? "") ?? 0
    let toUs = Int64(components?.queryItems?.first(where: { $0.name == "toUs" })?.value ?? "") ?? 0

    let (shouldFail, code) = Self.lock.withLock { () -> (Bool, String) in
      Self.calls += 1
      return (fromUs == Self.failFromUs && toUs == Self.failToUs && !Self.failCode.isEmpty, Self.failCode)
    }

    let status: Int
    let body: String
    if shouldFail {
      status = 503
      body = "{\"code\":\"\(code)\"}"
    } else {
      status = 200
      let mid = fromUs + (toUs - fromUs) / 2
      let id = fromUs == Self.lock.withLock({ Self.failFromUs }) ? "00000000-0000-4000-8000-000000000001" : "00000000-0000-4000-8000-000000000002"
      body = "{\"items\":[{\"workoutID\":\"\(id)\",\"startUs\":\(mid),\"durationS\":1800,\"distanceM\":6000,\"paceZones\":[]}]}"
    }
    client?.urlProtocol(
      self,
      didReceive: HTTPURLResponse(url: url, statusCode: status, httpVersion: nil, headerFields: ["Content-Type": "application/json"])!,
      cacheStoragePolicy: .notAllowed
    )
    client?.urlProtocol(self, didLoad: Data(body.utf8))
    client?.urlProtocolDidFinishLoading(self)
  }

  override func stopLoading() {}
}
