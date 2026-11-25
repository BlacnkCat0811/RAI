import Foundation
import ProductCore
import SyncCore
import Testing

@Suite struct WatchScheduleTests {
  static let todayPlanID = UUID(uuidString: "11111111-1111-5111-8111-111111111111")!
  static let oldPlanID = UUID(uuidString: "22222222-2222-5222-8222-222222222222")!
  static let manualPlanID = UUID(uuidString: "33333333-3333-5333-8333-333333333333")!
  static let tomorrowPlanID = UUID(uuidString: "44444444-4444-5444-8444-444444444444")!

  static func watch(_ id: UUID, minRunS: Double? = 1350, minRunM: Double? = nil) -> String {
    var completion = ""
    if let minRunS { completion = #","completion":{"minRunS":\#(minRunS)}"# }
    if let minRunM { completion = #","completion":{"minRunM":\#(minRunM)}"# }
    return #"""
      {"planID":"\#(id.uuidString.lowercased())","displayName":"RAI 轻松跑 · 45分钟","activity":"running","location":"outdoor",
       "blocks":[{"iterations":1,"steps":[{"kind":"work","displayName":"轻松跑","goal":{"type":"time","seconds":2700},
       "heartRateRange":{"low":135,"high":151}}]}]\#(completion)}
      """#
  }

  static func session(
    _ id: String, date: String, type: String = "EASY", origin: String = "generated", modified: Bool = false,
    status: String = "scheduled", outcome: String = "", slot: Int = 0, watch: String? = nil, duration: Double = 2700
  ) -> String {
    let w = watch.map { #","watchWorkout":\#($0)"# } ?? ""
    let o = outcome.isEmpty ? "" : #","outcome":"\#(outcome)""#
    let d = type == "REST" ? 0 : duration
    return #"""
      {"sessionID":"\#(id)","slot":\#(slot),"date":"\#(date)","type":"\#(type)","origin":"\#(origin)","status":"\#(status)",
       "modifiedByUser":\#(modified),"durationS":\#(d),"distanceM":0,"effort":3,"notes":"","reasonCodes":[]\#(o)\#(w)}
      """#
  }

  static func plan(_ sessions: [String], active: Bool = true) -> JSON {
    try! JSON.decode(Data(#"""
      {"planID":"p","active":\#(active),"timezone":"Asia/Shanghai",
       "effective":{"planID":"p","timezone":"Asia/Shanghai","asOf":"2026-11-25","sessions":[\#(sessions.joined(separator: ","))]}}
      """#.utf8))
  }

  /// 2026-11-25 08:00 in Shanghai.
  static let morning = ISO8601DateFormatter().date(from: "2026-11-25T00:00:00Z")!
  static func at(_ iso: String) -> Date { ISO8601DateFormatter().date(from: iso)! }

  static let standard = plan([
    session("y", date: "2026-11-24", slot: 1, watch: nil),
    session("t", date: "2026-11-25", slot: 2, watch: watch(todayPlanID)),
    session("n", date: "2026-11-26", type: "LONG", slot: 3, watch: watch(tomorrowPlanID)),
  ])

  @Test func decodesTrainingProjectionAndStaysCompatibleWithFieldTests() throws {
    let s = Self.standard["effective"]["sessions"].list.map(ProductSession.init)[1]
    let w = try #require(s.watchWorkout)
    #expect(w.planID == Self.todayPlanID && w.completion?.minRunS == 1350)
    #expect(w.blocks[0].steps[0].displayName == "轻松跑" && w.blocks[0].steps[0].heartRateRange?.low == 135)
    // A field-test guide's workout has neither planID nor completion.
    let guide = try JSONDecoder().decode(WatchWorkout.self, from: Data(#"""
      {"displayName":"RAI 30 分钟测试","activity":"running","location":"outdoor",
       "blocks":[{"iterations":1,"steps":[{"kind":"work","goal":{"type":"time","seconds":1800},"speedRange":{"low":3.5,"high":3.9},"speedMetric":"average"}]}]}
      """#.utf8))
    #expect(guide.planID == nil && guide.completion == nil && guide.blocks[0].steps[0].displayName == nil)
  }

  @Test func todayHasExactlyOneDesiredWorkout() throws {
    let d = try #require(WatchSchedulePlanner.desired(WatchScheduleInput(plan: Self.standard, now: Self.morning)))
    #expect(d.sessionID == "t" && d.planID == Self.todayPlanID && d.date == "2026-11-25")
    #expect(d.year == 2026 && d.month == 11 && d.day == 25)

    // A user-added session (field test) wins over the generated one; a
    // user-modified one wins over a generated one.
    let both = Self.plan([
      Self.session("g", date: "2026-11-25", slot: 1, watch: Self.watch(Self.todayPlanID)),
      Self.session("m", date: "2026-11-25", modified: true, slot: 2, watch: Self.watch(Self.oldPlanID)),
      Self.session("u", date: "2026-11-25", origin: "user_added", watch: Self.watch(Self.manualPlanID, minRunS: nil)),
    ])
    #expect(WatchSchedulePlanner.desired(WatchScheduleInput(plan: both, now: Self.morning))?.sessionID == "u")
    let twoGenerated = Self.plan([
      Self.session("g", date: "2026-11-25", slot: 1, watch: Self.watch(Self.todayPlanID)),
      Self.session("m", date: "2026-11-25", modified: true, slot: 2, watch: Self.watch(Self.oldPlanID)),
    ])
    #expect(WatchSchedulePlanner.desired(WatchScheduleInput(plan: twoGenerated, now: Self.morning))?.sessionID == "m")
    // Once the primary is done the second session of the day does not move up.
    let doneFirst = Self.plan([
      Self.session("u", date: "2026-11-25", origin: "user_added", outcome: "done"),
      Self.session("g", date: "2026-11-25", slot: 1, watch: Self.watch(Self.todayPlanID)),
    ])
    #expect(WatchSchedulePlanner.desired(WatchScheduleInput(plan: doneFirst, now: Self.morning)) == nil)
  }

  @Test func nothingWhenTheDayHasNoRunnableSession() {
    for p in [
      Self.plan([Self.session("r", date: "2026-11-25", type: "REST")]),
      Self.plan([Self.session("s", date: "2026-11-25", status: "skipped", watch: Self.watch(Self.todayPlanID))]),
      Self.plan([Self.session("c", date: "2026-11-25", status: "cancelled", watch: Self.watch(Self.todayPlanID))]),
      Self.plan([Self.session("d", date: "2026-11-25", outcome: "done")]),
      Self.plan([Self.session("x", date: "2026-11-25")]),  // no projection (older server)
      Self.plan([Self.session("t", date: "2026-11-25", watch: Self.watch(Self.todayPlanID))], active: false),
      JSON.null,
    ] {
      #expect(WatchSchedulePlanner.desired(WatchScheduleInput(plan: p, now: Self.morning)) == nil)
    }
    #expect(WatchSchedulePlanner.desired(WatchScheduleInput(plan: Self.standard, now: Self.morning, enabled: false)) == nil)
    #expect(WatchSchedulePlanner.desired(WatchScheduleInput(plan: Self.standard, finishedSessionIDs: ["t"], now: Self.morning)) == nil)
  }

  @Test func runningTheWatchCardRemovesItWhateverTheDuration() {
    // The watch reports the plan complete: no reschedule after removal.
    #expect(WatchSchedulePlanner.desired(WatchScheduleInput(plan: Self.standard, completedPlanIDs: [Self.todayPlanID], now: Self.morning)) == nil)
    // A two-minute run started from the card.
    let short = WatchRunSummary(id: "w", planID: Self.todayPlanID, start: Self.at("2026-11-25T00:30:00Z"), durationS: 120, distanceM: 300)
    #expect(WatchSchedulePlanner.desired(WatchScheduleInput(plan: Self.standard, localRuns: [short], now: Self.morning)) == nil)
    // An unrelated plan on the watch does not count.
    let other = WatchRunSummary(id: "w", planID: Self.manualPlanID, start: short.start, durationS: 120, distanceM: 300)
    #expect(WatchSchedulePlanner.desired(WatchScheduleInput(plan: Self.standard, localRuns: [other], now: Self.morning)) != nil)
  }

  @Test func aRecomputedPlanIDStillBelongsToTheSession() {
    // The run carries the plan ID issued in the morning; the server has since
    // re-priced today's session, which now has a new plan ID.
    let run = WatchRunSummary(id: "w", planID: Self.oldPlanID, start: Self.at("2026-11-25T00:30:00Z"), durationS: 300, distanceM: 900)
    let input = WatchScheduleInput(plan: Self.standard, localRuns: [run], issuedPlanIDs: ["t": [Self.oldPlanID]], now: Self.morning)
    #expect(WatchSchedulePlanner.desired(input) == nil)
    var completed = input
    completed.localRuns = []
    completed.completedPlanIDs = [Self.oldPlanID]
    #expect(WatchSchedulePlanner.desired(completed) == nil)
    // Without the ledger entry the old plan is unrelated.
    var unrelated = input
    unrelated.issuedPlanIDs = [:]
    #expect(WatchSchedulePlanner.desired(unrelated) != nil)
  }

  @Test func aFreeRunCountsOnlyOnceItReachesTheServerThreshold() {
    let warmup = WatchRunSummary(id: "a", start: Self.at("2026-11-25T00:10:00Z"), durationS: 180, distanceM: 500)
    #expect(WatchSchedulePlanner.desired(WatchScheduleInput(plan: Self.standard, localRuns: [warmup], now: Self.morning)) != nil)
    // Partial outcome from the uploaded warm-up keeps the session too.
    let partial = Self.plan([Self.session("t", date: "2026-11-25", outcome: "partial", watch: Self.watch(Self.todayPlanID))])
    #expect(WatchSchedulePlanner.desired(WatchScheduleInput(plan: partial, localRuns: [warmup], now: Self.morning)) != nil)
    // Larger of device and server totals: 1000 s local vs 1400 s synced.
    let local = WatchRunSummary(id: "b", start: Self.at("2026-11-25T01:00:00Z"), durationS: 1000, distanceM: 3000)
    let synced = WatchRunSummary(id: "b", start: Self.at("2026-11-25T01:00:00Z"), durationS: 1400, distanceM: 4000)
    #expect(WatchSchedulePlanner.desired(WatchScheduleInput(plan: Self.standard, localRuns: [local], now: Self.morning)) != nil)
    #expect(WatchSchedulePlanner.desired(WatchScheduleInput(plan: Self.standard, localRuns: [local], serverRuns: [synced], now: Self.morning)) == nil)
    // Yesterday's run is not today's.
    let yesterday = WatchRunSummary(id: "c", start: Self.at("2026-11-24T01:00:00Z"), durationS: 4000, distanceM: 12000)
    #expect(WatchSchedulePlanner.desired(WatchScheduleInput(plan: Self.standard, localRuns: [yesterday], now: Self.morning)) != nil)
    // Distance-only threshold.
    let byDistance = Self.plan([Self.session("t", date: "2026-11-25", watch: Self.watch(Self.todayPlanID, minRunS: nil, minRunM: 5000))])
    #expect(WatchSchedulePlanner.desired(WatchScheduleInput(plan: byDistance, localRuns: [local], now: Self.morning)) != nil)
    #expect(WatchSchedulePlanner.desired(WatchScheduleInput(plan: byDistance, serverRuns: [synced, local], now: Self.morning)) == nil)
    // A user-added session (no completion) ignores free runs.
    let fieldTest = Self.plan([Self.session("u", date: "2026-11-25", origin: "user_added", watch: Self.watch(Self.manualPlanID, minRunS: nil))])
    #expect(WatchSchedulePlanner.desired(WatchScheduleInput(plan: fieldTest, serverRuns: [yesterday, synced], now: Self.morning))?.sessionID == "u")
  }

  @Test func theNextDaySwitchesFromTheCachedPlan() {
    // Same cached plan, the clock has moved to the 26th (08:00 Shanghai).
    let next = Self.at("2026-11-26T00:00:00Z")
    #expect(WatchSchedulePlanner.desired(WatchScheduleInput(plan: Self.standard, now: next))?.sessionID == "n")
    let restTomorrow = Self.plan([
      Self.session("t", date: "2026-11-25", watch: Self.watch(Self.todayPlanID)),
      Self.session("r", date: "2026-11-26", type: "REST"),
    ])
    #expect(WatchSchedulePlanner.desired(WatchScheduleInput(plan: restTomorrow, now: next)) == nil)
    // The day after the window: nothing.
    #expect(WatchSchedulePlanner.desired(WatchScheduleInput(plan: Self.standard, now: Self.at("2026-11-28T00:00:00Z"))) == nil)
  }

  @Test func theDayFollowsThePlanTimeZone() {
    // 2026-11-25 17:30 UTC is already the 26th in Shanghai.
    let late = Self.at("2026-11-25T17:30:00Z")
    #expect(WatchSchedulePlanner.desired(WatchScheduleInput(plan: Self.standard, now: late))?.sessionID == "n")
    #expect(WatchSchedulePlanner.desired(WatchScheduleInput(plan: Self.standard, now: late, timeZone: TimeZone(identifier: "UTC")))?.sessionID == "t")
    #expect(WatchSchedulePlanner.timeZone(plan: Self.standard).identifier == "Asia/Shanghai")
  }

  @Test func canStartFollowsOutcomeDateAndThreshold() {
    let sessions = Self.plan([
      Self.session("past", date: "2026-11-24", slot: 1),
      Self.session("done", date: "2026-11-25", outcome: "done"),
      Self.session("partial", date: "2026-11-25", outcome: "partial", watch: Self.watch(Self.todayPlanID)),
      Self.session("future", date: "2026-11-26", watch: Self.watch(Self.tomorrowPlanID)),
      Self.session("rest", date: "2026-11-26", type: "REST"),
      Self.session("skipped", date: "2026-11-25", status: "skipped"),
    ])["effective"]["sessions"].list.map(ProductSession.init)
    let by = Dictionary(uniqueKeysWithValues: sessions.map { ($0.id, $0) })
    let today = "2026-11-25"
    #expect(!by["past"]!.canStart(today: today))
    #expect(!by["done"]!.canStart(today: today))
    #expect(by["partial"]!.canStart(today: today, todayRunSeconds: 180))
    #expect(!by["partial"]!.canStart(today: today, todayRunSeconds: 1350))
    #expect(by["future"]!.canStart(today: today, todayRunSeconds: 5000))
    #expect(!by["rest"]!.canStart(today: today) && !by["skipped"]!.canStart(today: today))
    // runnable keeps meaning "scheduled running session" (field tests rely on it).
    #expect(by["done"]!.runnable && by["past"]!.runnable && !by["skipped"]!.runnable)
  }

  @Test func evaluateNamesWhyTodayStaysOffTheWatch() {
    typealias R = WatchScheduleDecision.Reason
    func reason(_ input: WatchScheduleInput) -> R? { WatchSchedulePlanner.evaluate(input).excluded?.reason }
    let base = WatchScheduleInput(plan: Self.standard, now: Self.morning)
    let decision = WatchSchedulePlanner.evaluate(base)
    #expect(decision.desired?.sessionID == "t" && decision.primarySessionID == "t" && decision.excluded == nil)
    let done = Self.plan([Self.session("t", date: "2026-11-25", outcome: "done")])
    #expect(reason(WatchScheduleInput(plan: done, now: Self.morning)) == .outcomeDone)
    let missed = Self.plan([Self.session("t", date: "2026-11-25", outcome: "missed", watch: Self.watch(Self.todayPlanID))])
    #expect(reason(WatchScheduleInput(plan: missed, now: Self.morning)) == .outcomeMissed)
    var i = base
    i.finishedSessionIDs = ["t"]
    #expect(reason(i) == .finishedInApp)
    i = base
    i.completedPlanIDs = [Self.todayPlanID]
    #expect(reason(i) == .watchCompleted)
    i = base
    i.localRuns = [WatchRunSummary(id: "w", planID: Self.todayPlanID, start: Self.at("2026-11-25T00:30:00Z"), durationS: 120, distanceM: 300)]
    #expect(reason(i) == .ranFromWatch)
    i = base
    i.serverRuns = [WatchRunSummary(id: "s", start: Self.at("2026-11-25T00:30:00Z"), durationS: 1400, distanceM: 4000)]
    #expect(reason(i) == .thresholdReached)
    let bare = Self.plan([Self.session("x", date: "2026-11-25")])
    let noProjection = WatchSchedulePlanner.evaluate(WatchScheduleInput(plan: bare, now: Self.morning))
    #expect(noProjection.excluded == .init(sessionID: "x", date: "2026-11-25", reason: .noProjection))
    let rest = WatchSchedulePlanner.evaluate(WatchScheduleInput(plan: Self.plan([Self.session("r", date: "2026-11-25", type: "REST")]), now: Self.morning))
    #expect(rest == WatchScheduleDecision())
    // Only conclusions reached this pass are recorded; a recorded one counts as completed.
    let recorded = [R.outcomeDone, .finishedInApp, .watchCompleted, .ranFromWatch, .thresholdReached].map { $0.records }
    let notRecorded = [R.recorded, .outcomeMissed, .noProjection].map { $0.records }
    #expect(!recorded.contains(false) && !notRecorded.contains(true))
    #expect(R.recorded.completed && !R.noProjection.completed && !R.outcomeMissed.completed)
  }

  @Test func aRecordedSessionNeverComesBackWhateverThePassCanRead() {
    // Locked device: no local runs, no synced runs, nothing on the watch. The
    // ledger alone keeps the session off.
    let locked = WatchScheduleInput(plan: Self.standard, localRuns: nil, completedSessionIDs: ["t"], now: Self.morning)
    let decision = WatchSchedulePlanner.evaluate(locked)
    #expect(decision.desired == nil && decision.excluded?.reason == .recorded)
    // Without the ledger entry an unreadable device decides like an empty one.
    var unread = locked
    unread.completedSessionIDs = []
    #expect(WatchSchedulePlanner.desired(unread)?.sessionID == "t")
    // A recorded session of another day does not affect today's.
    #expect(WatchSchedulePlanner.desired(WatchScheduleInput(plan: Self.standard, completedSessionIDs: ["n"], now: Self.morning))?.sessionID == "t")
    // A free-run threshold exclusion stays off while locked, and re-checks the
    // threshold once runs can be read (so lengthening the session works).
    let lockedThreshold = WatchScheduleInput(plan: Self.standard, localRuns: nil, thresholdSessionIDs: ["t"], now: Self.morning)
    #expect(WatchSchedulePlanner.evaluate(lockedThreshold).excluded?.reason == .recorded)
    let lengthened = Self.plan([Self.session("t", date: "2026-11-25", watch: Self.watch(Self.todayPlanID, minRunS: 2700), duration: 5400)])
    let run = WatchRunSummary(id: "a", start: Self.at("2026-11-25T00:30:00Z"), durationS: 1400, distanceM: 4000)
    let unlocked = WatchScheduleInput(plan: lengthened, localRuns: [run], thresholdSessionIDs: ["t"], now: Self.morning)
    #expect(WatchSchedulePlanner.desired(unlocked)?.sessionID == "t")
  }

  @Test func effectiveTodayFallsBackToThePlanClockOnlyWhenTheOverviewFailed() throws {
    var snapshot = ProductSnapshot()
    snapshot.plan = Self.standard
    snapshot.overview = .object(["today": .string("2026-11-25")])
    let nextMorning = Self.at("2026-11-26T00:00:00Z")  // 08:00 on the 26th in Shanghai
    #expect(snapshot.effectiveToday(now: nextMorning) == "2026-11-25", "a good overview is the server's word")
    snapshot.failures["overview"] = "connection_unavailable"
    #expect(snapshot.effectiveToday(now: nextMorning) == "2026-11-26")
    #expect(snapshot.effectiveToday(now: Self.morning) == "2026-11-25", "the clock never moves today backwards")
    let n = try #require(snapshot.sessions.first { $0.id == "n" })
    let t = try #require(snapshot.sessions.first { $0.id == "t" })
    #expect(snapshot.canStart(n, now: nextMorning) && !snapshot.canStart(t, now: nextMorning))
    snapshot.overview = .null
    snapshot.failures = [:]
    #expect(snapshot.effectiveToday(now: nextMorning) == "2026-11-26", "no overview at all")
    snapshot.plan = .null
    #expect(snapshot.effectiveToday(now: nextMorning) == "")
  }

  @Test func renderAccessorsReadTheProjectionWithoutDecoding() throws {
    let sessions = Self.standard["effective"]["sessions"].list.map(ProductSession.init)
    #expect(!sessions[0].hasWatchWorkout && sessions[0].watchCompletion == nil)
    #expect(sessions[1].hasWatchWorkout && sessions[1].watchCompletion == WatchCompletion(minRunS: 1350))
    #expect(sessions[1].watchCompletion == sessions[1].watchWorkout?.completion)
  }

  @Test func snapshotUsesTodaysSyncedRuns() throws {
    var snapshot = ProductSnapshot()
    snapshot.plan = Self.standard
    snapshot.overview = .object(["today": .string("2026-11-25")])
    let run = try JSON.decode(Data(#"{"workoutID":"w1","activityType":37,"startUs":1795568400000000,"durationS":1500,"distanceM":4200}"#.utf8))
    let walk = try JSON.decode(Data(#"{"workoutID":"w2","activityType":52,"startUs":1795568400000000,"durationS":3600,"distanceM":4000}"#.utf8))
    snapshot.workouts = [ProductWorkout(walk)]
    let t = try #require(snapshot.sessions.first { $0.id == "t" })
    #expect(snapshot.canStart(t))
    snapshot.workouts.append(ProductWorkout(run))
    #expect(snapshot.runTotals(on: "2026-11-25").seconds == 1500)
    #expect(!snapshot.canStart(t))
    #expect(WatchRunSummary.synced(snapshot.workouts).map(\.id) == ["w1"])
  }
}
