import Foundation
import Testing
@testable import ProductCore

/// Shapes follow the Go JSON tags of athletemodel/fieldtest.go and
/// runfitness/test.go.
@Suite struct FieldTestTests {
  private func decode<T: Decodable>(_ type: T.Type, _ json: String) throws -> T {
    try JSONDecoder().decode(T.self, from: Data(json.utf8))
  }

  private let guideJSON = """
  {"schemaVersion":"rai.field_test_guide/1",
   "protocol":{"id":"rai.tt30/1","effortKind":"maximal_time_trial","mainSegmentSeconds":1800,"warmupSeconds":900,"cooldownSeconds":600},
   "checks":[{"code":"recent_test","level":"advice"}],
   "pacing":{"basis":"state","startSpeedMPS":3.5,"targetSpeedMPS":3.56,"targetSpeedRange":{"low":3.45,"high":3.66},"reasonCodes":[]},
   "due":"not_due","lastTestDay":"2026-11-16","daysSinceLast":2,
   "watchWorkout":{"displayName":"RAI 30 分钟计时测试","activity":"running","location":"outdoor",
     "warmup":{"kind":"warmup","goal":{"type":"time","seconds":900}},
     "blocks":[{"iterations":1,"steps":[{"kind":"work","goal":{"type":"time","seconds":1800},"speedRange":{"low":3.45,"high":3.66},"speedMetric":"average"}]}],
     "cooldown":{"kind":"cooldown","goal":{"type":"time","seconds":600}}}}
  """

  @Test func decodesGuideAndWatchStructure() throws {
    let g = try decode(FieldTestGuide.self, guideJSON)
    #expect(g.protocol.mainSegmentSeconds == 1800 && g.due == "not_due" && g.daysSinceLast == 2)
    #expect(g.pacing.basis == "state" && g.pacing.targetSpeedRange?.high == 3.66)
    #expect(g.watchWorkout.totalSeconds == 3300)
    #expect(g.watchWorkout.blocks.first?.steps.first?.speedMetric == "average")
    // Pace ranges read fast-to-slow.
    #expect(FieldTestText.paceRange(g.pacing.targetSpeedRange) == RunningFitnessText.pace(1000 / 3.66) + " – " + RunningFitnessText.pace(1000 / 3.45))
  }

  @Test func decodesEffortOnlyGuideWithoutRange() throws {
    let json = guideJSON
      .replacingOccurrences(of: #""pacing":{"basis":"state","startSpeedMPS":3.5,"targetSpeedMPS":3.56,"targetSpeedRange":{"low":3.45,"high":3.66},"reasonCodes":[]}"#,
        with: #""pacing":{"basis":"perceived_effort_only","startSpeedMPS":null,"targetSpeedMPS":null,"targetSpeedRange":null,"reasonCodes":["threshold_evidence_missing"]}"#)
      .replacingOccurrences(of: #","speedRange":{"low":3.45,"high":3.66},"speedMetric":"average""#, with: "")
      .replacingOccurrences(of: #""due":"not_due","lastTestDay":"2026-11-16","daysSinceLast":2"#, with: #""due":"never","daysSinceLast":null"#)
    let g = try decode(FieldTestGuide.self, json)
    #expect(g.pacing.targetSpeedMPS == nil && g.lastTestDay == nil && g.daysSinceLast == nil)
    #expect(g.watchWorkout.blocks[0].steps[0].speedRange == nil)
    #expect(FieldTestText.due(g.due, days: g.daysSinceLast) == "还没有做过能力测试")
    #expect(FieldTestText.paceRange(nil) == "--")
  }

  @Test func decodesSuggestionAndHistory() throws {
    let s = try decode(FieldTestSuggestion.self, """
    {"schemaVersion":"rai.field_test_suggestion/1","workoutID":"6a1f3c2e-1d4b-4f6a-9b1e-2c3d4e5f6a71","fits":true,
     "segment":{"protocol":"rai.tt30/1","startOffsetSeconds":900,"durationSeconds":1800,"coverage":0.9,"meanSpeedMPS":3.6,"distanceM":6480,
       "halfSplitRatio":0.93,"expectedStatus":"limited","checks":[{"code":"distance_cross_check_missing","level":"limited"},{"code":"positive_split_large","level":"advice"}]}}
    """)
    #expect(s.fits && s.segment.startOffsetSeconds == 900 && !s.segment.invalid && s.segment.checks.count == 2)
    let h = try decode(FieldTestHistory.self, """
    {"schemaVersion":"rai.field_tests/1","tests":[{"workoutID":"6a1f3c2e-1d4b-4f6a-9b1e-2c3d4e5f6a71","day":"2026-11-16","startUs":1,"endUs":2,
      "effortID":"e","protocol":"rai.tt30/1",
      "segment":{"protocol":"rai.tt30/1","startOffsetSeconds":900,"durationSeconds":1800,"coverage":0.5,"meanSpeedMPS":null,"distanceM":null,"halfSplitRatio":null,
        "expectedStatus":"not_counted","checks":[{"code":"segment_coverage_low","level":"invalid"}]},
      "status":"not_counted","updating":false,
      "before":{"date":"2026-11-15","thresholdSpeedMPS":3.4,"thresholdPaceSecondsPerKm":294.1,"thresholdStatus":"prior_based","thresholdHeartRate":null,"predictions":[]},
      "after":{"date":"2026-11-16","thresholdSpeedMPS":3.5,"thresholdPaceSecondsPerKm":285.7,"thresholdStatus":"supported","thresholdPaceBasis":"field_calibrated",
        "thresholdHeartRate":165,"thresholdHeartRateMethod":"field_time_trial","thresholdHeartRateBasis":"conflict",
        "predictions":[{"distance":"5k","distanceM":5000,"seconds":1260,"range":{"low":1240,"high":1290},"predictionSupport":"calibrated","status":"available",
          "targetEligible":true,"conditions":"flat_course_mild_weather_even_pacing_fuelled","reasonCodes":[]}],
        "z4":{"name":"Z4","label":"阈值","fastPaceSecondsPerKm":280,"slowPaceSecondsPerKm":295,"fastSpeedMPS":3.57,"slowSpeedMPS":3.39,"basis":"vT","support":"supported","schedulable":true,"reasonCodes":[]}}}]}
    """)
    let e = try #require(h.tests.first)
    #expect(e.segment.invalid && e.before?.thresholdHeartRate == nil && e.after?.prediction("5k")?.seconds == 1260 && e.after?.z4?.name == "Z4")
    #expect(FieldTestText.status(e.status, updating: false) == "未计入" && FieldTestText.status("counted", updating: true) == "更新中")
    // A conflicted threshold heart rate is not shown as a value.
    #expect(FieldTestText.thresholdHeartRate(e.after) == "数据矛盾" && FieldTestText.thresholdHeartRate(e.before) == "--")
    #expect(FieldTestText.due("not_due", days: 0) == "今天做过能力测试" && FieldTestText.due("not_due", days: 3) == "距上次测试 3 天")
  }

  @Test func fallbackCandidatesRequireOutdoorRunAfterTheIntent() {
    var cal = Calendar(identifier: .gregorian)
    cal.timeZone = TimeZone(identifier: "Asia/Shanghai")!
    func at(_ iso: String) -> Date { ISO8601DateFormatter().date(from: iso)! }
    var intent = FieldTestIntent(day: "2026-11-18", createdAt: at("2026-11-18T06:00:00Z"))
    let runs: [(id: String, start: Date, seconds: Double, indoor: Bool?)] = [
      ("A", at("2026-11-18T00:30:00Z"), 3300, false), // before the intent
      ("B", at("2026-11-18T10:00:00Z"), 1800, false), // too short
      ("C", at("2026-11-19T00:30:00Z"), 3300, false), // different day
      ("D", at("2026-11-18T12:00:00Z"), 2700, false),
      ("E", at("2026-11-18T13:00:00Z"), 3300, true), // indoor
      ("F", at("2026-11-18T14:00:00Z"), 3300, nil), // unknown
      ("G", at("2026-11-18T11:00:00Z"), 3300, false),
    ]
    #expect(intent.fallbackCandidates(runs, calendar: cal) == ["D", "G"])
    intent.handledWorkoutIDs = ["d"]
    #expect(intent.fallbackCandidates(runs, calendar: cal) == ["G"])
    intent.planID = UUID()
    intent.trainingSession = .init(planID: "plan", sessionID: "test")
    let round = try! JSONDecoder().decode(FieldTestIntent.self, from: JSONEncoder().encode(intent))
    #expect(round == intent)
  }

  @Test func decodesIncompleteRecordedMain() throws {
    let s = try decode(FieldTestSuggestion.self, """
    {"schemaVersion":"rai.field_test_suggestion/1","workoutID":"w","fits":false,
     "segment":{"protocol":"rai.tt30/1","startOffsetSeconds":900,"durationSeconds":472.8,"coverage":0,
     "recordedMain":true,"expectedStatus":"not_counted","checks":[{"code":"test_main_incomplete","level":"invalid"}]}}
    """)
    #expect(!s.fits && s.segment.recordedMain == true && s.segment.invalid && s.segment.durationSeconds == 472.8)
  }

  @Test func everyServerCheckCodeHasText() {
    for code in ["readiness_low", "high_intensity_recovery_pending", "recent_test", "indoor_not_counted", "segment_coverage_low", "segment_coverage_limited",
                 "record_too_short", "distance_cross_check_missing", "weather_downweighted", "weather_no_upgrade", "positive_split_large",
                 "hr_reference_estimated", "hrmax_review_suggested", "features_unavailable",
                 "test_main_incomplete", "test_main_bounds_mismatch", "test_main_confirmation_required"] {
      #expect(FieldTestText.check(code) != code, "missing text for \(code)")
    }
  }

  @Test func speedProtocolIntentAndPlanSession() throws {
    // Intents stored before the speed test decode as the time trial.
    let old = try decode(FieldTestIntent.self, #"{"day":"2026-11-18","handledWorkoutIDs":[]}"#)
    #expect(old.protocol == FieldTestProtocol.tt30)
    var cal = Calendar(identifier: .gregorian)
    cal.timeZone = TimeZone(identifier: "Asia/Shanghai")!
    let at = ISO8601DateFormatter().date(from: "2026-11-18T00:30:00Z")!
    let runs: [(id: String, start: Date, seconds: Double, indoor: Bool?)] = [("S", at, 1860, false)]
    #expect(FieldTestIntent(day: "2026-11-18", createdAt: at, protocol: FieldTestProtocol.speed6).fallbackCandidates(runs, calendar: cal) == ["S"])
    #expect(FieldTestIntent(day: "2026-11-18", createdAt: at).fallbackCandidates(runs, calendar: cal).isEmpty)
    #expect(old.fallbackCandidates(runs, calendar: cal).isEmpty)
    #expect(FieldTestProtocol.of(effortKind: "speed_test") == FieldTestProtocol.speed6 && FieldTestProtocol.mainSeconds(FieldTestProtocol.speed6) == 360)
    // The plan session satisfies the server's step rule: steps sum to the duration.
    let s = FieldTestPlanSession.manual(protocol: FieldTestProtocol.speed6, date: "2026-11-20", sessionID: "x")
    let total = s["steps"].list.reduce(0.0) { $0 + ($1.number("durationS") ?? 0) }
    #expect(s.string("type") == "TEMPO" && s.number("durationS") == total && total == 1860 && s.string("date") == "2026-11-20")
    #expect(FieldTestText.check("speed_window_outside_segment") != "speed_window_outside_segment")
    #expect(FieldTestText.expected("supported", protocol: FieldTestProtocol.speed6).contains("Z5"))
    #expect(!FieldTestText.check("record_too_short", protocol: FieldTestProtocol.speed6).contains("30 分钟"))
    #expect(!FieldTestText.due("overdue", days: 84, protocol: FieldTestProtocol.speed6).contains("阈值"))
    #expect(FieldTestText.due("overdue", days: 91).contains("已失去"))
    #expect(FieldTestText.check("hr_not_settled") != "hr_not_settled")
  }
}
