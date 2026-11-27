import Foundation
import ProductCore
import Synchronization
import SyncCore
import WorkoutKit
import XCTest
@testable import RAI

/// In-memory watch schedule. Writes can be dropped to model the system
/// scheduler's silent failures.
final class MockWatchWorkoutScheduler: WatchWorkoutScheduling, @unchecked Sendable {
  struct State {
    var entries: [ScheduledWorkoutPlan] = []
    var auth: WatchScheduleAuthorization = .notDetermined
    var grant: WatchScheduleAuthorization = .authorized
    var supported = true
    var dropWrites = false
    var writes = 0
  }
  let state = Mutex(State())
  /// While closed, `authorization()` suspends until it is opened.
  let gate = Gate()
  var isSupported: Bool { state.withLock { $0.supported } }
  var maxCount: Int { 15 }
  var entries: [ScheduledWorkoutPlan] { state.withLock { $0.entries } }
  var writes: Int { state.withLock { $0.writes } }
  func authorization() async -> WatchScheduleAuthorization {
    await gate.pass()
    return state.withLock { $0.auth }
  }
  func requestAuthorization() async -> WatchScheduleAuthorization {
    state.withLock {
      $0.auth = $0.grant
      return $0.auth
    }
  }
  func scheduledWorkouts() async -> [ScheduledWorkoutPlan] { entries }
  func schedule(_ plan: WorkoutPlan, at date: DateComponents) async {
    state.withLock {
      $0.writes += 1
      if !$0.dropWrites { $0.entries.append(ScheduledWorkoutPlan(plan, date: date)) }
    }
  }
  func remove(_ plan: WorkoutPlan, at date: DateComponents) async {
    state.withLock { s in
      s.writes += 1
      if s.dropWrites { return }
      if let i = s.entries.firstIndex(where: { $0.plan.id == plan.id && $0.date.year == date.year && $0.date.month == date.month && $0.date.day == date.day }) {
        s.entries.remove(at: i)
      }
    }
  }
  func removeAllWorkouts() async {
    state.withLock {
      $0.writes += 1
      if !$0.dropWrites { $0.entries = [] }
    }
  }
  func markComplete(_ id: UUID) {
    state.withLock { s in
      for i in s.entries.indices where s.entries[i].plan.id == id { s.entries[i].complete = true }
    }
  }
  func seed(_ id: UUID, year: Int, month: Int, day: Int) {
    let custom = CustomWorkout(activity: .running, location: .outdoor, displayName: "旧课",
      blocks: [IntervalBlock(steps: [IntervalStep(.work, goal: .time(1800, .seconds))], iterations: 1)])
    let date = DateComponents(calendar: Calendar(identifier: .gregorian), year: year, month: month, day: day)
    state.withLock { $0.entries.append(ScheduledWorkoutPlan(WorkoutPlan(.custom(custom), id: id), date: date)) }
  }
}

/// A test gate: `pass()` returns at once while open and waits while closed.
final class Gate: @unchecked Sendable {
  private struct S {
    var closed = false
    var waiting: [CheckedContinuation<Void, Never>] = []
  }
  private let s = Mutex(S())
  var waiters: Int { s.withLock { $0.waiting.count } }
  func close() { s.withLock { $0.closed = true } }
  func open() {
    let resumed = s.withLock { st -> [CheckedContinuation<Void, Never>] in
      st.closed = false
      defer { st.waiting = [] }
      return st.waiting
    }
    resumed.forEach { $0.resume() }
  }
  func pass() async {
    await withCheckedContinuation { c in
      let wait = s.withLock { st -> Bool in
        if st.closed { st.waiting.append(c) }
        return st.closed
      }
      if !wait { c.resume() }
    }
  }
}

@MainActor final class WatchScheduleTests: XCTestCase {
  static let today = UUID(uuidString: "11111111-1111-5111-8111-111111111111")!
  static let repriced = UUID(uuidString: "22222222-2222-5222-8222-222222222222")!
  static let tomorrow = UUID(uuidString: "44444444-4444-5444-8444-444444444444")!

  static func watch(_ id: UUID) -> String {
    #"""
    {"planID":"\#(id.uuidString.lowercased())","displayName":"RAI 轻松跑 · 45分钟","activity":"running","location":"outdoor",
     "blocks":[{"iterations":1,"steps":[{"kind":"work","displayName":"轻松跑","goal":{"type":"time","seconds":2700},
     "heartRateRange":{"low":135,"high":151}}]}],"completion":{"minRunS":1350}}
    """#
  }
  static func plan(today todayID: UUID?, tomorrowRest: Bool = false) -> JSON {
    func s(_ id: String, _ date: String, _ type: String, _ w: UUID?) -> String {
      let projection = w.map { #","watchWorkout":\#(Self.watch($0))"# } ?? ""
      let d = type == "REST" ? 0 : 2700
      return #"{"sessionID":"\#(id)","slot":0,"date":"\#(date)","type":"\#(type)","origin":"generated","status":"scheduled","modifiedByUser":false,"durationS":\#(d),"distanceM":0,"effort":3,"notes":"","reasonCodes":[]\#(projection)}"#
    }
    let sessions = [
      s("y", "2026-11-24", "EASY", nil),
      todayID.map { s("t", "2026-11-25", "EASY", $0) } ?? s("t", "2026-11-25", "REST", nil),
      tomorrowRest ? s("n", "2026-11-26", "REST", nil) : s("n", "2026-11-26", "LONG", tomorrow),
    ]
    return try! JSON.decode(Data(#"""
      {"planID":"p","active":true,"timezone":"Asia/Shanghai",
       "effective":{"planID":"p","timezone":"Asia/Shanghai","asOf":"2026-11-25","effectiveVersionID":"e","sessions":[\#(sessions.joined(separator: ","))]}}
      """#.utf8))
  }

  /// Shared, mutable test inputs the service reads through its closures.
  final class World: @unchecked Sendable {
    let plan = Mutex<JSON?>(nil)
    /// nil: HealthKit unreadable (locked device).
    let runs = Mutex<[WatchRunSummary]?>([])
    let now = Mutex(ISO8601DateFormatter().date(from: "2026-11-25T00:00:00Z")!)  // 08:00 Shanghai
    func at(_ iso: String) { now.withLock { $0 = ISO8601DateFormatter().date(from: iso)! } }
  }

  var suite = ""
  var directory: URL!
  override func setUp() async throws {
    suite = "watch-schedule-tests-" + UUID().uuidString
    directory = FileManager.default.temporaryDirectory.appendingPathComponent(suite)
  }
  override func tearDown() async throws {
    UserDefaults().removePersistentDomain(forName: suite)
    try? FileManager.default.removeItem(at: directory)
  }

  func service(_ mock: MockWatchWorkoutScheduler, _ world: World) -> WatchScheduleService {
    WatchScheduleService(
      scheduler: mock, defaults: UserDefaults(suiteName: suite)!, directory: directory,
      runs: { _ in world.runs.withLock { $0 } }, fetchPlan: { world.plan.withLock { $0 } },
      clock: { world.now.withLock { $0 } }, backgroundTasks: false)
  }

  /// An enabled service on a fresh session; plan read from the server path
  /// (no product model involved, as on a background wake).
  func enabled(_ mock: MockWatchWorkoutScheduler, _ world: World) async -> WatchScheduleService {
    let s = service(mock, world)
    s.bind(namespace: "ns")
    let ok = await s.enable()
    XCTAssertTrue(ok)
    return s
  }

  /// A service whose server fetch answers with the plan as it was when the
  /// request went out, released by the gate.
  func gatedService(_ mock: MockWatchWorkoutScheduler, _ world: World, _ fetchGate: Gate) -> WatchScheduleService {
    WatchScheduleService(
      scheduler: mock, defaults: UserDefaults(suiteName: suite)!, directory: directory,
      runs: { _ in world.runs.withLock { $0 } },
      fetchPlan: {
        let answer = world.plan.withLock { $0 }
        await fetchGate.pass()
        return answer
      },
      clock: { world.now.withLock { $0 } }, backgroundTasks: false)
  }

  /// A day change that arrives while a pass runs must still read the
  /// server's plan, although the pass in flight leaves the plan fresh.
  func testDayChangeDuringAPassRereadsThePlan() async {
    let mock = MockWatchWorkoutScheduler(), world = World(), fetchGate = Gate()
    world.plan.withLock { $0 = Self.plan(today: Self.today) }
    let s = gatedService(mock, world, fetchGate)
    s.bind(namespace: "ns")
    let enabledOK = await s.enable()
    XCTAssertTrue(enabledOK)
    XCTAssertEqual(mock.entries.map(\.plan.id), [Self.today])
    fetchGate.close()
    let wake = Task { await s.request(.dailyWake) }
    while fetchGate.waiters == 0 { await Task.yield() }
    // Midnight passes and the server replans today while that answer is
    // on its way.
    world.plan.withLock { $0 = Self.plan(today: Self.repriced) }
    let dayChange = Task { await s.request(.dayChanged) }
    for _ in 0..<5 { await Task.yield() }
    fetchGate.open()
    await wake.value
    await dayChange.value
    XCTAssertEqual(mock.entries.map(\.plan.id), [Self.repriced], "the rerun skipped the day change's plan read")
  }

  /// A plan saved in the App while a pass is fetching the server's plan is
  /// newer than that fetch's answer and is what reaches the watch.
  func testPlanSavedDuringAFetchIsNotOverwritten() async {
    let mock = MockWatchWorkoutScheduler(), world = World(), fetchGate = Gate()
    world.plan.withLock { $0 = Self.plan(today: Self.today) }
    let s = gatedService(mock, world, fetchGate)
    s.bind(namespace: "ns")
    let enabledOK = await s.enable()
    XCTAssertTrue(enabledOK)
    XCTAssertEqual(mock.entries.map(\.plan.id), [Self.today])
    fetchGate.close()
    let wake = Task { await s.request(.dailyWake) }
    while fetchGate.waiters == 0 { await Task.yield() }
    // The user's edit lands; the server answer in flight predates it.
    s.update(plan: Self.plan(today: Self.repriced), workouts: [], finishedSessionIDs: [], namespace: "ns")
    fetchGate.open()
    await wake.value
    for _ in 0..<5 { await Task.yield() }
    await s.request(.foreground)
    XCTAssertEqual(mock.entries.map(\.plan.id), [Self.repriced], "an older fetch replaced the saved plan")
  }

  func testSchedulesTodayOnceAndThenStaysQuiet() async {
    let mock = MockWatchWorkoutScheduler(), world = World()
    world.plan.withLock { $0 = Self.plan(today: Self.today) }
    let s = await enabled(mock, world)
    XCTAssertEqual(mock.entries.map(\.plan.id), [Self.today])
    XCTAssertEqual(mock.entries.first?.date.day, 25)
    XCTAssertEqual(s.status, .synced)
    XCTAssertEqual(s.desired?.sessionID, "t")
    let writes = mock.writes
    await s.request(.foreground)
    await s.request(.workoutSynced)
    XCTAssertEqual(mock.writes, writes, "an unchanged watch must not be written")
    XCTAssertEqual(s.planIDs(session: "t"), [Self.today])
  }

  func testPlanChangeReplacesTheWorkout() async {
    let mock = MockWatchWorkoutScheduler(), world = World()
    world.plan.withLock { $0 = Self.plan(today: Self.today) }
    let s = await enabled(mock, world)
    world.plan.withLock { $0 = Self.plan(today: Self.repriced) }
    await s.request(.dailyWake)
    XCTAssertEqual(mock.entries.map(\.plan.id), [Self.repriced])
    // Changed to a rest day: the watch empties.
    world.plan.withLock { $0 = Self.plan(today: nil) }
    await s.request(.dailyWake)
    XCTAssertTrue(mock.entries.isEmpty)
    XCTAssertEqual(s.status, .rest)
  }

  func testWorkoutCompletedOnTheWatchIsRemovedAndNeverRescheduled() async {
    let mock = MockWatchWorkoutScheduler(), world = World()
    world.plan.withLock { $0 = Self.plan(today: Self.today) }
    let s = await enabled(mock, world)
    mock.markComplete(Self.today)
    await s.request(.workoutSynced)
    XCTAssertTrue(mock.entries.isEmpty)
    XCTAssertEqual(s.status, .completed)
    XCTAssertEqual(s.statusText, "今日训练已完成，已从手表移除")
    XCTAssertTrue(s.isCompleted("t", on: "2026-11-25"))
    // The watch no longer reports it; the ledger still knows.
    await s.request(.foreground)
    await s.request(.dailyWake)
    XCTAssertTrue(mock.entries.isEmpty)
  }

  func testWarmupKeepsTheWorkoutAndTheThresholdRemovesIt() async {
    let mock = MockWatchWorkoutScheduler(), world = World()
    world.plan.withLock { $0 = Self.plan(today: Self.today) }
    let s = await enabled(mock, world)
    let start = ISO8601DateFormatter().date(from: "2026-11-24T23:30:00Z")!
    world.runs.withLock { $0 = [WatchRunSummary(id: "a", start: start, durationS: 180, distanceM: 500)] }
    await s.request(.workoutSynced)
    XCTAssertEqual(mock.entries.map(\.plan.id), [Self.today])
    world.runs.withLock { $0?.append(WatchRunSummary(id: "b", start: start.addingTimeInterval(600), durationS: 1200, distanceM: 3500)) }
    await s.request(.workoutSynced)
    XCTAssertTrue(mock.entries.isEmpty)
  }

  func testARunFromTheCardStaysDoneAfterTheServerReprices() async {
    let mock = MockWatchWorkoutScheduler(), world = World()
    world.plan.withLock { $0 = Self.plan(today: Self.today) }
    let s = await enabled(mock, world)
    // Five minutes from the card; the upload makes the server re-price today.
    world.runs.withLock { $0 = [WatchRunSummary(id: "w", planID: Self.today, start: world.now.withLock { $0 }, durationS: 300, distanceM: 900)] }
    world.plan.withLock { $0 = Self.plan(today: Self.repriced) }
    await s.request(.dailyWake)
    XCTAssertTrue(mock.entries.isEmpty, "the re-priced session must not come back")
  }

  func testSilentWriteFailureIsReportedAsUnconfirmed() async {
    let mock = MockWatchWorkoutScheduler(), world = World()
    mock.state.withLock { $0.dropWrites = true }
    world.plan.withLock { $0 = Self.plan(today: Self.today) }
    let s = await enabled(mock, world)
    XCTAssertEqual(s.status, .unconfirmed)
    XCTAssertNil(s.desired)
    XCTAssertEqual(s.statusText, "同步未确认，稍后自动重试")
    mock.state.withLock { $0.dropWrites = false }
    await s.request(.retry)
    XCTAssertEqual(s.status, .synced)
  }

  func testNextDaySweepsEveryStaleWorkout() async {
    let mock = MockWatchWorkoutScheduler(), world = World()
    world.plan.withLock { $0 = Self.plan(today: Self.today, tomorrowRest: true) }
    mock.seed(UUID(), year: 2026, month: 11, day: 22)
    mock.seed(UUID(), year: 2026, month: 11, day: 24)
    let s = await enabled(mock, world)
    XCTAssertEqual(mock.entries.map(\.plan.id), [Self.today], "old workouts swept, today's scheduled")
    world.at("2026-11-26T00:00:00Z")
    await s.request(.dayChanged)
    XCTAssertTrue(mock.entries.isEmpty, "rest day: the watch holds nothing")
  }

  func testOfflineDayChangeUsesTheWindowFile() async {
    let mock = MockWatchWorkoutScheduler(), world = World()
    world.plan.withLock { $0 = Self.plan(today: Self.today) }
    _ = await enabled(mock, world)
    // Relaunch offline the next morning: no server, no product model.
    world.plan.withLock { $0 = nil }
    world.at("2026-11-26T00:00:00Z")
    let relaunched = service(mock, world)
    relaunched.bind(namespace: "ns")
    XCTAssertTrue(relaunched.enabled)
    await relaunched.request(.dayChanged)
    XCTAssertEqual(mock.entries.map(\.plan.id), [Self.tomorrow])
    XCTAssertEqual(mock.entries.first?.date.day, 26)
  }

  func testUnsupportedOrDeniedNeverWrites() async {
    let unsupported = MockWatchWorkoutScheduler(), world = World()
    unsupported.state.withLock { $0.supported = false }
    world.plan.withLock { $0 = Self.plan(today: Self.today) }
    let a = service(unsupported, world)
    a.bind(namespace: "ns")
    let enabledA = await a.enable()
    XCTAssertFalse(enabledA)
    XCTAssertEqual(a.status, .unsupported)
    XCTAssertEqual(unsupported.writes, 0)

    let denied = MockWatchWorkoutScheduler()
    denied.state.withLock { $0.grant = .denied }
    let b = service(denied, world)
    b.bind(namespace: "ns2")
    let enabledB = await b.enable()
    XCTAssertFalse(enabledB)
    XCTAssertEqual(b.status, .denied)
    XCTAssertEqual(denied.writes, 0)
  }

  func testTurningOffOrLeavingTheSessionEmptiesTheWatch() async throws {
    let mock = MockWatchWorkoutScheduler(), world = World()
    world.plan.withLock { $0 = Self.plan(today: Self.today) }
    let s = await enabled(mock, world)
    XCTAssertEqual(mock.entries.count, 1)
    await s.disable()
    XCTAssertTrue(mock.entries.isEmpty)
    XCTAssertFalse(s.enabled)
    await s.request(.foreground)
    XCTAssertTrue(mock.entries.isEmpty, "sync off: nothing is scheduled")

    _ = await s.enable()
    XCTAssertEqual(mock.entries.count, 1)
    s.bind(namespace: "other")
    for _ in 0..<100 where !mock.entries.isEmpty { try await Task.sleep(for: .milliseconds(20)) }
    XCTAssertTrue(mock.entries.isEmpty)
    XCTAssertFalse(s.enabled, "the new session starts with sync off")
  }

  func windowFile(_ ns: String = "ns") -> WatchScheduleService.Window? {
    guard let data = try? Data(contentsOf: directory.appendingPathComponent(ns + ".json")) else { return nil }
    return try? JSONDecoder().decode(WatchScheduleService.Window.self, from: data)
  }

  func testColdStartWakeKeepsTheWindowFilesCompletions() async {
    let mock = MockWatchWorkoutScheduler(), world = World()
    world.plan.withLock { $0 = Self.plan(today: Self.today) }
    let s = await enabled(mock, world)
    XCTAssertEqual(mock.entries.count, 1)
    // Finished in the App: the product model hands it over and the window
    // file records it.
    s.update(plan: Self.plan(today: Self.today), workouts: [], finishedSessionIDs: ["t"], namespace: "ns")
    await s.request(.manual)
    XCTAssertTrue(mock.entries.isEmpty)
    XCTAssertEqual(windowFile()?.finished, ["t"])
    // Drop the ledger so only the window file can keep the session off, then
    // cold-start on a wake: the server answers, no product model exists.
    UserDefaults(suiteName: suite)!.removeObject(forKey: "rai.watchSchedule.ns.ledger")
    let cold = service(mock, world)
    cold.bind(namespace: "ns")
    await cold.request(.dailyWake)
    XCTAssertTrue(mock.entries.isEmpty, "a session finished in the App must not come back")
    XCTAssertEqual(windowFile()?.finished, ["t"], "the fetched plan must not overwrite the window's completions")
  }

  func testALockedWakeNeverReschedulesACompletedSession() async {
    let mock = MockWatchWorkoutScheduler(), world = World()
    world.plan.withLock { $0 = Self.plan(today: Self.today) }
    let s = await enabled(mock, world)
    // A free run reaches the threshold: the workout leaves the watch.
    let start = ISO8601DateFormatter().date(from: "2026-11-24T23:30:00Z")!
    world.runs.withLock { $0 = [WatchRunSummary(id: "a", start: start, durationS: 1400, distanceM: 4000)] }
    await s.request(.workoutSynced)
    XCTAssertTrue(mock.entries.isEmpty)
    XCTAssertEqual(s.status, .completed)
    // Later, locked and cold: HealthKit unreadable, no synced runs known.
    world.runs.withLock { $0 = nil }
    let cold = service(mock, world)
    cold.bind(namespace: "ns")
    XCTAssertTrue(cold.isCompleted("t", on: "2026-11-25"), "the ledger's completion is known before any pass")
    await cold.request(.dailyWake)
    XCTAssertTrue(mock.entries.isEmpty, "the ledger keeps the completed session off")
    XCTAssertEqual(cold.status, .completed)
  }

  func testTurningSyncBackOnWhileTurningOffKeepsTheNewState() async throws {
    let mock = MockWatchWorkoutScheduler(), world = World()
    world.plan.withLock { $0 = Self.plan(today: Self.today) }
    let s = await enabled(mock, world)
    mock.gate.close()
    let off = Task { await s.disable() }
    for _ in 0..<100 where mock.gate.waiters == 0 { try await Task.sleep(for: .milliseconds(10)) }
    XCTAssertEqual(mock.gate.waiters, 1, "the clear waits on authorization")
    XCTAssertFalse(s.enabled)
    let on = Task { await s.enable() }
    for _ in 0..<100 where !s.enabled { try await Task.sleep(for: .milliseconds(10)) }
    mock.gate.open()
    await off.value
    let ok = await on.value
    XCTAssertTrue(ok)
    XCTAssertTrue(s.enabled)
    XCTAssertEqual(mock.entries.map(\.plan.id), [Self.today])
    XCTAssertEqual(s.status, .synced)
    XCTAssertEqual(s.planIDs(session: "t"), [Self.today], "the ledger survives")
    XCTAssertNotNil(windowFile())
  }

  func testDisableCancelsSlowFetchAndSessionSwitchCleansUpInFlightDisable() async throws {
    let mock = MockWatchWorkoutScheduler(), world = World()
    world.plan.withLock { $0 = Self.plan(today: Self.today) }
    let fetchGate = Mutex(false)
    let s = WatchScheduleService(
      scheduler: mock, defaults: UserDefaults(suiteName: suite)!, directory: directory,
      runs: { _ in world.runs.withLock { $0 } },
      fetchPlan: {
        if fetchGate.withLock({ $0 }) {
          try? await Task.sleep(for: .seconds(30))
          if Task.isCancelled { return nil }
        }
        return world.plan.withLock { $0 }
      },
      clock: { world.now.withLock { $0 } }, backgroundTasks: false)
    s.bind(namespace: "ns")
    _ = await s.enable()
    XCTAssertEqual(mock.entries.map(\.plan.id), [Self.today])

    // A slow wake fetch is aborted as soon as sync is turned off.
    fetchGate.withLock { $0 = true }
    let wake = Task { await s.request(.dailyWake) }
    for _ in 0..<100 where !s.running { try await Task.sleep(for: .milliseconds(10)) }
    let start = ContinuousClock.now
    await s.disable()
    await wake.value
    XCTAssertLessThan(ContinuousClock.now - start, .seconds(2))
    XCTAssertTrue(mock.entries.isEmpty)
    XCTAssertNil(windowFile("ns"))
    fetchGate.withLock { $0 = false }

    // Leaving the session while `disable()` is waiting on authorization still
    // cleans the old session's files and reconciles an already-enabled target.
    s.bind(namespace: "other")
    world.plan.withLock { $0 = Self.plan(today: Self.repriced) }
    _ = await s.enable()
    s.bind(namespace: "ns")
    for _ in 0..<100 where s.running { try await Task.sleep(for: .milliseconds(10)) }
    world.plan.withLock { $0 = Self.plan(today: Self.today) }
    _ = await s.enable()
    XCTAssertNotNil(windowFile("ns"))
    mock.gate.close()
    let off = Task { await s.disable() }
    for _ in 0..<100 where mock.gate.waiters == 0 { try await Task.sleep(for: .milliseconds(10)) }
    world.plan.withLock { $0 = Self.plan(today: Self.repriced) }
    s.bind(namespace: "other")
    XCTAssertTrue(s.enabled)
    mock.gate.open()
    await off.value
    for _ in 0..<100 where s.running || mock.entries.map(\.plan.id) != [Self.repriced] {
      try await Task.sleep(for: .milliseconds(10))
    }
    XCTAssertNil(windowFile("ns"), "the left session's window file must be removed")
    XCTAssertEqual(mock.entries.map(\.plan.id), [Self.repriced])
  }

  func testLengtheningAThresholdCompletedSessionReschedulesWhenUnlocked() async {
    let mock = MockWatchWorkoutScheduler(), world = World()
    world.plan.withLock { $0 = Self.plan(today: Self.today) }
    let s = await enabled(mock, world)
    let start = ISO8601DateFormatter().date(from: "2026-11-24T23:30:00Z")!
    world.runs.withLock { $0 = [WatchRunSummary(id: "a", start: start, durationS: 1400, distanceM: 4000)] }
    await s.request(.workoutSynced)
    XCTAssertTrue(mock.entries.isEmpty)
    XCTAssertTrue(s.isCompleted("t", on: "2026-11-25"))
    // The user lengthens today's session so its threshold rises to 2700 s.
    let longer = try! JSON.decode(Data(#"""
      {"planID":"p","active":true,"timezone":"Asia/Shanghai",
       "effective":{"planID":"p","timezone":"Asia/Shanghai","asOf":"2026-11-25","effectiveVersionID":"e2",
       "sessions":[{"sessionID":"t","slot":0,"date":"2026-11-25","type":"EASY","origin":"generated","status":"scheduled",
       "modifiedByUser":true,"durationS":5400,"distanceM":0,"effort":3,"notes":"","reasonCodes":[],
       "watchWorkout":{"planID":"\#(Self.repriced.uuidString.lowercased())","displayName":"RAI 轻松跑 · 90分钟",
       "activity":"running","location":"outdoor","blocks":[{"iterations":1,"steps":[{"kind":"work","displayName":"轻松跑",
       "goal":{"type":"time","seconds":5400}}]}],"completion":{"minRunS":2700}}}]}}
      """#.utf8))
    s.update(plan: longer, workouts: [], finishedSessionIDs: [], namespace: "ns")
    await s.request(.manual)
    XCTAssertEqual(mock.entries.map(\.plan.id), [Self.repriced])
    XCTAssertFalse(s.isCompleted("t", on: "2026-11-25"))
  }

  func testAnotherSessionsModelIsIgnored() async {
    let mock = MockWatchWorkoutScheduler(), world = World()
    world.plan.withLock { $0 = Self.plan(today: Self.today) }
    let s = await enabled(mock, world)
    s.update(plan: Self.plan(today: Self.repriced), workouts: [], finishedSessionIDs: [], namespace: "old")
    await s.request(.manual)
    XCTAssertEqual(mock.entries.map(\.plan.id), [Self.today])
    s.update(plan: Self.plan(today: Self.repriced), workouts: [], finishedSessionIDs: [], namespace: "ns")
    await s.request(.manual)
    XCTAssertEqual(mock.entries.map(\.plan.id), [Self.repriced])
  }

  func testStatusSeparatesRestCompletedAndMissingProjection() async {
    let mock = MockWatchWorkoutScheduler(), world = World()
    // Today has a session but no watch structure (older server).
    let full = Self.plan(today: Self.today)
    var top = full.fields, eff = full["effective"].fields
    eff["sessions"] = .array(full["effective"]["sessions"].list.map { session in
      var f = session.fields
      f["watchWorkout"] = nil
      return .object(f)
    })
    top["effective"] = .object(eff)
    world.plan.withLock { $0 = .object(top) }
    let s = await enabled(mock, world)
    XCTAssertEqual(s.status, .noProjection)
    XCTAssertEqual(s.statusText, "服务器暂未提供今日手表训练（需更新服务器）")
    XCTAssertFalse(s.isCompleted("t", on: "2026-11-25"))
    world.plan.withLock { $0 = Self.plan(today: nil) }
    await s.request(.dailyWake)
    XCTAssertEqual(s.status, .rest)
    XCTAssertEqual(s.statusText, "今日休息，手表无待办课表")
  }

  func testLedgerAndWindow() {
    var ledger = WatchScheduleLedger()
    ledger.issue(Self.today, session: "t", date: "2026-11-25")
    ledger.issue(Self.repriced, session: "t", date: "2026-11-25")
    ledger.issue(Self.today, session: "t", date: "2026-11-25")
    ledger.issue(Self.tomorrow, session: "n", date: "2026-11-21")
    ledger.complete([Self.repriced, UUID()])
    XCTAssertEqual(ledger.issued(on: "2026-11-25"), ["t": [Self.today, Self.repriced]])
    XCTAssertEqual(ledger.completedPlanIDs, [Self.repriced])
    ledger.recordCompleted("t", date: "2026-11-25")
    ledger.recordCompleted("t", date: "2026-11-25")
    ledger.recordCompleted("n", date: "2026-11-21")
    XCTAssertEqual(ledger.completedSessions(on: "2026-11-25"), ["t"])
    XCTAssertEqual(ledger.completedSessions["2026-11-25"], ["t"])
    ledger.prune(before: "2026-11-22")
    XCTAssertEqual(ledger.planIDs(session: "n"), [])
    XCTAssertEqual(ledger.completedSessions(on: "2026-11-21"), [])
    // A ledger written before completions were recorded still decodes.
    let legacy = try! JSONDecoder().decode(WatchScheduleLedger.self, from: Data(#"{"entries":[]}"#.utf8))
    XCTAssertEqual(legacy, WatchScheduleLedger())
    let roundTrip = try! JSONDecoder().decode(WatchScheduleLedger.self, from: JSONEncoder().encode(ledger))
    XCTAssertEqual(roundTrip, ledger)
    XCTAssertEqual(ledger.planIDs(session: "t"), [Self.today, Self.repriced])

    let now = ISO8601DateFormatter().date(from: "2026-11-25T00:00:00Z")!
    let w = WatchScheduleService.window(plan: Self.plan(today: Self.today), serverRuns: [], finished: ["x"], now: now)
    XCTAssertEqual(w.plan["effective"]["sessions"].list.map { $0.string("date") }, ["2026-11-24", "2026-11-25", "2026-11-26"])
    XCTAssertEqual(w.plan.string("timezone"), "Asia/Shanghai")
    XCTAssertEqual(w.finished, ["x"])
  }
}
