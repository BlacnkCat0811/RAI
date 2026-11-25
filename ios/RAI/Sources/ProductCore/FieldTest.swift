import Foundation
import SyncCore

// Running-ability field tests (API 1.20.0). Every value is computed by the
// server; this file decodes, formats and keeps the local test intent only.

public enum FieldTestProtocol {
  public static let tt30 = "rai.tt30/1"
  public static let speed6 = "rai.speed6/1"
  public static let all = [tt30, speed6]
  /// Kept for callers of the 30-minute protocol.
  public static let mainSegmentSeconds = 1800.0
  public static func mainSeconds(_ id: String) -> Double { id == speed6 ? 360 : 1800 }
  public static func effortKind(_ id: String) -> String { id == speed6 ? "speed_test" : "maximal_time_trial" }
  public static func of(effortKind kind: String) -> String? {
    switch kind {
    case "maximal_time_trial": tt30
    case "speed_test": speed6
    default: nil
    }
  }
  /// Shortest record (seconds) that can hold warm-up, main segment and some cool-down.
  public static func minimumRecordSeconds(_ id: String) -> Double { id == speed6 ? 1500 : 2400 }
  public static func name(_ id: String) -> String { id == speed6 ? "6 分钟速度测试" : "30 分钟计时跑" }
}

public struct FieldTestCheck: Codable, Equatable, Sendable, Identifiable {
  public var id: String { code }
  public var code: String
  /// invalid | limited | advice (segment) or advice (guide)
  public var level: String
}

public struct FieldTestPacing: Codable, Equatable, Sendable {
  /// state | recent_performance | perceived_effort_only
  public var basis: String
  public var startSpeedMPS: Double?
  public var targetSpeedMPS: Double?
  public var targetSpeedRange: FitnessRange?
  public var reasonCodes: [String]
}

public struct FieldTestProtocolInfo: Codable, Equatable, Sendable {
  public var id: String, effortKind: String
  public var mainSegmentSeconds: Double, warmupSeconds: Double, cooldownSeconds: Double
}

public struct WatchGoal: Codable, Equatable, Sendable {
  /// time | distance | open
  public var type: String
  public var seconds: Double?, meters: Double?
}

public struct WatchStep: Codable, Equatable, Sendable {
  /// warmup | work | recovery | cooldown
  public var kind: String
  public var goal: WatchGoal
  public var speedRange: FitnessRange?
  public var speedMetric: String?
  /// Step title (training sessions; iOS 18 WorkoutStep.displayName).
  public var displayName: String?
  /// bpm; only when the step has no speedRange (training sessions).
  public var heartRateRange: FitnessRange?
}

/// Running on the session day that counts as done when the run was not
/// started from the scheduled watch workout. The server derives it; the App
/// only compares against it. Absent for user-added sessions.
public struct WatchCompletion: Codable, Equatable, Sendable {
  public var minRunS: Double?, minRunM: Double?
  public init(minRunS: Double? = nil, minRunM: Double? = nil) {
    self.minRunS = minRunS
    self.minRunM = minRunM
  }
  /// True once the day's running reaches the threshold.
  public func reached(seconds: Double, meters: Double) -> Bool {
    if let s = minRunS, s > 0 { return seconds >= s }
    if let m = minRunM, m > 0 { return meters >= m }
    return false
  }
}

public struct WatchBlock: Codable, Equatable, Sendable {
  public var iterations: Int
  public var steps: [WatchStep]
}

/// Neutral guided-workout structure from the server. Training sessions carry
/// their deterministic `planID` and `completion`; for a field-test guide both
/// are absent and the App's Watch layer assigns the plan ID.
public struct WatchWorkout: Codable, Equatable, Sendable {
  public var planID: UUID?
  public var displayName: String, activity: String, location: String
  public var warmup: WatchStep?
  public var blocks: [WatchBlock]
  public var cooldown: WatchStep?
  public var completion: WatchCompletion?
  public var totalSeconds: Double {
    let steps = [warmup, cooldown].compactMap { $0 } + blocks.flatMap { b in Array(repeating: b.steps, count: max(b.iterations, 0)).flatMap { $0 } }
    return steps.reduce(0) { $0 + ($1.goal.seconds ?? 0) }
  }
}

public struct FieldTestGuide: Codable, Equatable, Sendable {
  public var schemaVersion: String
  public var `protocol`: FieldTestProtocolInfo
  public var checks: [FieldTestCheck]
  public var pacing: FieldTestPacing
  /// never | not_due | due | overdue
  public var due: String
  public var lastTestDay: String?
  public var daysSinceLast: Int?
  public var watchWorkout: WatchWorkout
}

public struct FieldTestSegment: Codable, Equatable, Sendable {
  public var `protocol`: String
  public var startOffsetSeconds: Double, durationSeconds: Double
  public var coverage: Double
  public var meanSpeedMPS: Double?, distanceM: Double?, halfSplitRatio: Double?
  public var recordedMain: Bool?
  /// supported | limited | not_counted
  public var expectedStatus: String
  public var checks: [FieldTestCheck]
  public var invalid: Bool { checks.contains { $0.level == "invalid" } }
}

public struct FieldTestSuggestion: Codable, Equatable, Sendable {
  public var schemaVersion: String, workoutID: String
  public var fits: Bool
  public var segment: FieldTestSegment
}

public struct FieldTestSnapshot: Codable, Equatable, Sendable {
  public var date: String
  public var thresholdSpeedMPS: Double?, thresholdPaceSecondsPerKm: Double?
  public var thresholdStatus: String
  public var thresholdPaceBasis: String?
  public var thresholdHeartRate: Double?
  public var thresholdHeartRateMethod: String?
  /// collecting | preliminary | supported | conflict
  public var thresholdHeartRateBasis: String?
  /// No clean publication of that day; the state was replayed at its end.
  public var replayed: Bool?
  /// Speed dimension (v6, Z5), what the six-minute test calibrates.
  public var speedMPS: Double?, speedPaceSecondsPerKm: Double?
  public var speedStatus: String?
  public var predictions: [FitnessPrediction]
  public var z4: FitnessZone?
  public var z5: FitnessZone?
  public func prediction(_ distance: String) -> FitnessPrediction? { predictions.first { $0.distance == distance } }
}

public struct FieldTestEntry: Codable, Equatable, Sendable, Identifiable {
  public var id: String { workoutID }
  public var workoutID: String, day: String
  public var startUs: Int64, endUs: Int64
  public var effortID: String, `protocol`: String
  public var segment: FieldTestSegment
  /// counted | limited | not_counted
  public var status: String
  public var updating: Bool
  public var before: FieldTestSnapshot?, after: FieldTestSnapshot?
}

public struct FieldTestHistory: Codable, Equatable, Sendable {
  public var schemaVersion: String
  public var tests: [FieldTestEntry]
}

extension ProductAPI {
  public func fieldTestGuide(protocol id: String = FieldTestProtocol.tt30, recentDistanceM: Double? = nil, recentSeconds: Double? = nil) async throws -> FieldTestGuide {
    var query = ["protocol": id]
    if let d = recentDistanceM, let s = recentSeconds {
      query["recentDistanceM"] = String(format: "%.0f", d)
      query["recentSeconds"] = String(format: "%.0f", s)
    }
    let raw = try await get("/v2/analysis/running-fitness/test-guide", query: query)
    return try JSONDecoder().decode(FieldTestGuide.self, from: raw.data())
  }
  public func fieldTests(limit: Int = 20) async throws -> FieldTestHistory {
    let raw = try await get("/v2/analysis/running-fitness/tests", query: ["limit": String(limit)])
    return try JSONDecoder().decode(FieldTestHistory.self, from: raw.data())
  }
  /// Without `startOffsetSeconds` the server searches the best start; with it,
  /// that start is evaluated (the confirm screen's stepper).
  public func fieldTestSuggestion(workoutID: String, protocol id: String = FieldTestProtocol.tt30, startOffsetSeconds: Int? = nil) async throws -> FieldTestSuggestion {
    var query = ["protocol": id]
    if let startOffsetSeconds { query["startOffsetSeconds"] = String(startOffsetSeconds) }
    let raw = try await get("/v2/workouts/" + workoutID.lowercased() + "/test-suggestion", query: query)
    return try JSONDecoder().decode(FieldTestSuggestion.self, from: raw.data())
  }
}

/// The user's local intent to test on a day. Only a date and identifiers are
/// stored; no health values.
public struct FieldTestIntent: Codable, Equatable, Sendable {
  public struct TrainingSession: Codable, Equatable, Sendable {
    public let planID: String
    public let sessionID: String
    public init(planID: String, sessionID: String) {
      self.planID = planID
      self.sessionID = sessionID
    }
  }

  /// Local calendar day, YYYY-MM-DD.
  public var day: String
  public var createdAt: Date?
  /// WorkoutKit plan ID when the test was sent to Apple Watch.
  public var planID: UUID?
  public var trainingSession: TrainingSession?
  /// Workouts the user already confirmed or dismissed for this intent.
  public var handledWorkoutIDs: [String]
  /// Test protocol; intents stored before the speed test default to the time trial.
  public var `protocol`: String
  public init(day: String, createdAt: Date = Date(), planID: UUID? = nil, trainingSession: TrainingSession? = nil,
              handledWorkoutIDs: [String] = [], protocol id: String = FieldTestProtocol.tt30) {
    self.day = day
    self.createdAt = createdAt
    self.planID = planID
    self.trainingSession = trainingSession
    self.handledWorkoutIDs = handledWorkoutIDs
    self.protocol = id
  }
  enum CodingKeys: String, CodingKey { case day, createdAt, planID, trainingSession, handledWorkoutIDs, `protocol` }
  public init(from decoder: any Decoder) throws {
    let c = try decoder.container(keyedBy: CodingKeys.self)
    day = try c.decode(String.self, forKey: .day)
    createdAt = try c.decodeIfPresent(Date.self, forKey: .createdAt)
    planID = try c.decodeIfPresent(UUID.self, forKey: .planID)
    trainingSession = try c.decodeIfPresent(TrainingSession.self, forKey: .trainingSession)
    handledWorkoutIDs = try c.decodeIfPresent([String].self, forKey: .handledWorkoutIDs) ?? []
    self.protocol = try c.decodeIfPresent(String.self, forKey: .protocol) ?? FieldTestProtocol.tt30
  }
  /// Outdoor records started after the intent was created, on the intended day.
  public func fallbackCandidates(
    _ workouts: [(id: String, start: Date, seconds: Double, indoor: Bool?)], calendar: Calendar
  ) -> [String] {
    guard let createdAt else { return [] }
    return workouts
      .filter {
        $0.indoor == false && $0.start >= createdAt && FieldTestIntent.dayString($0.start, calendar: calendar) == day
          && $0.seconds >= FieldTestProtocol.minimumRecordSeconds(self.protocol)
          && !handledWorkoutIDs.contains($0.id.lowercased())
      }
      .sorted { $0.start > $1.start }
      .map { $0.id }
  }
  public static func dayString(_ date: Date, calendar: Calendar) -> String {
    let c = calendar.dateComponents([.year, .month, .day], from: date)
    return String(format: "%04d-%02d-%02d", c.year ?? 0, c.month ?? 0, c.day ?? 0)
  }
}

public enum FieldTestText {
  public static func check(_ code: String, protocol id: String = FieldTestProtocol.tt30) -> String {
    switch code {
    case "readiness_low": return "今天准备度偏低，建议改天测试"
    case "high_intensity_recovery_pending": return "距上次高强度训练恢复不足，建议恢复后再测"
    case "recent_test": return "距上次测试不足 6 周，变化可能不明显"
    case "indoor_not_counted": return "跑步机记录不计入成绩"
    case "segment_coverage_low": return "主段里平稳配速不足 75%（有停顿或大幅变速），这次不会计入"
    case "segment_coverage_limited": return "主段有少量停顿或变速，结果可信度降低"
    case "record_too_short": return "所选主段超出记录范围，无法作为" + FieldTestProtocol.name(id)
    case "test_main_incomplete": return "主段提前结束，按普通跑步分析"
    case "test_main_bounds_mismatch": return "所选时间与手表记录的主段不符"
    case "test_main_confirmation_required": return "请选择实际开始全力跑的时间，并确认连续完成了 30 分钟"
    case "distance_cross_check_missing": return "距离未能交叉核对，结果可信度降低"
    case "weather_downweighted": return "气温或湿度超出 5–25℃ 等理想条件，结果会降权"
    case "weather_no_upgrade": return "0℃ 以下或 30℃ 以上，不会抬高长期跑力"
    case "positive_split_large": return "后半程明显变慢，下次起跑可以再保守一点"
    case "hr_reference_estimated": return "最大心率为估计值，阈值心率可信度降低"
    case "hrmax_review_suggested": return "这次的峰值心率高于设定的最大心率，建议复核最大心率"
    case "hr_not_settled": return "后 20 分钟心率仍明显变化，阈值心率可信度降低"
    case "hr_reference_missing": return "尚无可用的心率参考，建议先确认最大心率与静息心率"
    case "features_unavailable": return "这次跑步的特征还没算好，稍后再看"
    case "speed_window_outside_segment": return "最快的连续 6 分钟不在主段内，请把主段对准全力的那 6 分钟"
    default: return code
    }
  }
  public static func level(_ level: String) -> String {
    switch level {
    case "invalid": return "不计入"
    case "limited": return "降低可信度"
    default: return "建议"
    }
  }
  public static func status(_ raw: String, updating: Bool) -> String {
    if updating { return "更新中" }
    switch raw {
    case "counted": return "已计入"
    case "limited": return "已计入（可信度降低）"
    default: return "未计入"
    }
  }
  public static func expected(_ raw: String, protocol id: String = FieldTestProtocol.tt30) -> String {
    let target = id == FieldTestProtocol.speed6 ? "速度能力与 Z5" : "阈值配速"
    switch raw {
    case "supported": return "会计入" + target
    case "limited": return "会计入，但可信度降低"
    default: return "不会计入" + target
    }
  }
  public static func due(_ raw: String, days: Int?, protocol id: String = FieldTestProtocol.tt30) -> String {
    switch raw {
    case "never": return "还没有做过能力测试"
    case "overdue":
      if id == FieldTestProtocol.speed6 { return "距上次速度测试已 \(days ?? 0) 天，建议尽快复测速度能力与 Z5" }
      let timing = (days ?? 0) > 90 ? "已失去" : "即将失去"
      return "距上次测试已 \(days ?? 0) 天，阈值配速" + timing + "现场校准依据，建议尽快复测"
    case "due": return "距上次测试已 \(days ?? 0) 天，该复测了"
    default:
      guard let days else { return "" }
      return days == 0 ? "今天做过能力测试" : "距上次测试 \(days) 天"
    }
  }
  public static func pacingBasis(_ raw: String) -> String {
    switch raw {
    case "state": return "按你当前的跑力计算"
    case "recent_performance": return "根据你输入的近期成绩估计"
    default: return "暂无可靠配速依据，按体感完成"
    }
  }
  public static func pace(speed: Double?) -> String {
    guard let v = speed, v > 0 else { return "--" }
    return RunningFitnessText.pace(1000 / v)
  }
  /// Fast–slow pace text of a speed range.
  public static func paceRange(_ r: FitnessRange?) -> String {
    guard let r, r.low > 0, r.high > 0 else { return "--" }
    return pace(speed: r.high) + " – " + pace(speed: r.low)
  }
  /// A conflicted threshold heart rate is not shown as a value.
  public static func thresholdHeartRate(_ s: FieldTestSnapshot?) -> String {
    guard let s else { return "--" }
    if s.thresholdHeartRateBasis == "conflict" { return "数据矛盾" }
    return s.thresholdHeartRate.map { "\(Int($0.rounded())) bpm" } ?? "--"
  }
  public static func intro(_ id: String) -> String {
    id == FieldTestProtocol.speed6
      ? "热身后全力、均匀地跑 6 分钟。以最快的连续 6 分钟计速度能力（v6），作为间歇配速目标与 5K 预测的直接依据。建议每 8–12 周做一次，恢复良好时进行。"
      : "热身后全力、均匀地跑满 30 分钟。主段校准阈值配速，后 20 分钟的平均心率作为阈值心率的现场估计。建议每 6–8 周做一次，恢复良好时进行。"
  }
  public static func minutes(_ seconds: Double) -> String { "\(Int((seconds / 60).rounded())) 分钟" }
}

/// The field test as a user-added training-plan session: a TEMPO day with
/// warm-up, main and cool-down steps. The v4 generator keeps generated quality
/// sessions away from it and counts its time against the week.
public enum FieldTestPlanSession {
  public static func manual(protocol id: String, date: String, sessionID: String) -> JSON {
    let main = Int(FieldTestProtocol.mainSeconds(id))
    let steps: [JSON] = [
      .object(["kind": .string("warmup"), "durationS": .int(900), "effort": .int(3)]),
      .object(["kind": .string("work"), "durationS": .int(Int64(main)), "effort": .int(9)]),
      .object(["kind": .string("cooldown"), "durationS": .int(600), "effort": .int(2)]),
    ]
    return .object([
      "sessionID": .string(sessionID), "date": .string(date), "type": .string("TEMPO"),
      "durationS": .number(Double(900 + main + 600)), "distanceM": .number(0), "effort": .int(9),
      "notes": .string("RAI 能力测试：" + FieldTestProtocol.name(id)), "steps": .array(steps),
    ])
  }
}
