import Foundation
import SyncCore

public enum HRSettingDraft {
  /// Preserve untouched evidence. Typed values are calculation settings; saving
  /// must never invent a measurement date or refresh the other component. An
  /// adopted observed peak that is saved unchanged is a real wearable
  /// measurement at that Workout's start. `confirmLegacy*` re-saves an
  /// unchanged legacy (`hr_reference/2`) value as a dated-unknown setting.
  public static func simplePatch(maximum: Double, resting: Double?, originalMaximum: JSON?, originalResting: JSON?, originalMode: String,
    suggestedMaximum: Double? = nil, suggestedMaximumObservedAt: Date? = nil, suggestedResting: Double? = nil,
    confirmLegacyMaximum: Bool = false, confirmLegacyResting: Bool = false) -> [String: JSON] {
    func setting(_ n: Double, original: JSON?, suggestion: Double?, observedAt: Date?, confirm: Bool) -> JSON {
      if let original, original.number("value") == n {
        guard confirm else { return original }
        let method = original.string("method")
        return value(n, method: method.isEmpty ? "user_entered" : method, basis: "user_setting", measuredAt: nil)
      }
      if let suggestion, suggestion == n, let observedAt {
        return value(n, method: "wearable_estimate", basis: "measured", measuredAt: observedAt)
      }
      return value(n, method: suggestion == n ? "wearable_estimate" : "user_entered", basis: "user_setting", measuredAt: nil)
    }
    let confirmRest = confirmLegacyResting && resting != nil
    // An untouched automatic-mode backup value (API-written) stays a backup;
    // a typed or changed value is a fixed (manual) setting.
    let keepsBackup = originalMode == "automatic" && resting != nil && keepsAutomaticBackup(resting, originalResting: originalResting)
    return patch(maximum: setting(maximum, original: originalMaximum, suggestion: suggestedMaximum, observedAt: suggestedMaximumObservedAt, confirm: confirmLegacyMaximum),
      resting: resting.map { setting($0, original: originalResting, suggestion: suggestedResting, observedAt: nil, confirm: confirmRest) },
      mode: resting == nil || keepsBackup ? "automatic" : "manual", originalMaximum: originalMaximum, originalResting: originalResting, originalMode: originalMode,
      forceMaximum: confirmLegacyMaximum, forceResting: confirmRest)
  }

  /// Whether `resting` is the unchanged backup value saved with automatic mode.
  public static func keepsAutomaticBackup(_ resting: Double?, originalResting: JSON?) -> Bool {
    guard let resting, let original = originalResting?.number("value") else { return false }
    return original == resting
  }

  public static func maximumSuggestion(_ observed: JSON?, current: Double?) -> Double? {
    guard let value = observed?.number("value"), value.isFinite, value >= 30, value < 220,
      current.map({ value > $0 }) ?? true else { return nil }
    return value
  }

  /// A suggestion only for a fixed (manual) resting value that drifted at
  /// least 3 bpm from recent observations. Automatic mode never suggests a
  /// fixed value: it would replace the rolling baseline with an estimate.
  public static func restingSuggestion(_ observed: JSON?, current: Double?, maximum: Double?) -> Double? {
    guard let current, let value = observed?.number("value"), value.isFinite, value >= 30, value < 220,
      maximum.map({ value < $0 }) ?? true, abs(value - current) >= 3 else { return nil }
    return value
  }

  /// Start of today in the dataset's calendar, so a setting saved while
  /// travelling still begins at the dataset's local midnight.
  public static func effectiveFrom(now: Date, timeZone: TimeZone?) -> Date {
    var calendar = Calendar(identifier: .gregorian)
    calendar.timeZone = timeZone ?? .current
    return calendar.startOfDay(for: now)
  }

  /// Whether the effective component still comes from a legacy setting.
  public static func isLegacy(_ component: JSON) -> Bool {
    component["reasonCodes"].list.contains { $0.text == "legacy_date_semantics" }
  }

  /// What the settings page offers for HRmax. `entry` is the run the user came
  /// from (its 15 s peak); it only replaces the server suggestion when higher
  /// and within the last 365 days. Whether a suggestion exists is decided by
  /// the `saved` value; `adopted` tells an adopted suggestion (still to be
  /// saved) from the same number typed by hand (which keeps the adopt button
  /// available), and `draft` hides the suggestion once typed past.
  public static func maximumSuggestionState(_ observed: JSON?, entry: HRSuggestionEntry?, saved: Double?, draft: Double?, adopted: Double? = nil, now: Date, timeZone: TimeZone?) -> MaximumSuggestionState {
    func valid(_ v: Double) -> Bool { v.isFinite && v >= 30 && v < 220 }
    var candidate: (value: Double, observedAt: Date?, day: String?)?
    if let v = observed?.number("value"), valid(v) {
      candidate = (v, observed.flatMap { $0["observedAt"].text }.flatMap(date), observed?["date"].text)
    }
    let recentEntry = entry.flatMap { valid($0.value) && now.timeIntervalSince($0.startedAt) <= 365 * 86_400 ? $0 : nil }
    if let entry = recentEntry, entry.value.rounded() > (candidate?.value ?? 0) {
      var calendar = Calendar(identifier: .gregorian)
      calendar.timeZone = timeZone ?? .current
      let c = calendar.dateComponents([.year, .month, .day], from: entry.startedAt)
      candidate = (entry.value.rounded(), entry.startedAt, String(format: "%04d-%02d-%02d", c.year ?? 0, c.month ?? 0, c.day ?? 0))
    }
    if let candidate, saved.map({ candidate.value > $0 }) ?? true {
      if let draft, draft == candidate.value, adopted == candidate.value { return .adopted(value: candidate.value) }
      if let draft, draft > candidate.value { return .none }
      return .suggest(value: candidate.value, observedAt: candidate.observedAt, day: candidate.day)
    }
    if let entry = recentEntry, let saved, saved >= entry.value.rounded() { return .covered(peak: entry.value.rounded()) }
    return .none
  }

  public static func date(_ raw: String) -> Date? {
    let formatter = ISO8601DateFormatter()
    if let date = formatter.date(from: raw) { return date }
    formatter.formatOptions = [.withInternetDateTime, .withFractionalSeconds]
    return formatter.date(from: raw)
  }

  public static func value(_ value: Double, method: String, basis: String, measuredAt: Date?) -> JSON {
    var fields: [String: JSON] = ["value": .number(value), "method": .string(method), "basis": .string(basis), "unit": .string("bpm")]
    if let measuredAt { fields["measuredAt"] = .string(ISO8601DateFormatter().string(from: measuredAt)) }
    return .object(fields)
  }
  public static func patch(maximum: JSON, resting: JSON?, mode: String, originalMaximum: JSON?, originalResting: JSON?, originalMode: String,
    forceMaximum: Bool = false, forceResting: Bool = false) -> [String: JSON] {
    var patch: [String: JSON] = [:]
    // Compare numeric fields semantically: JSON may decode a whole number as Int.
    func same(_ a: JSON?, _ b: JSON?) -> Bool {
      guard let a, let b else { return a == nil && b == nil }
      var af = a.fields, bf = b.fields
      let av = af.removeValue(forKey: "value"), bv = bf.removeValue(forKey: "value")
      let ad = af.removeValue(forKey: "measuredAt"), bd = bf.removeValue(forKey: "measuredAt")
      // Date pickers display dates; retain an untouched original subsecond value.
      let datesMatch: Bool
      if let x = ad?.text.flatMap(date), let y = bd?.text.flatMap(date) { datesMatch = Int(x.timeIntervalSince1970) == Int(y.timeIntervalSince1970) }
      else { datesMatch = ad == bd }
      return af == bf && av?.numericValue == bv?.numericValue && datesMatch
    }
    if forceMaximum || !same(maximum, originalMaximum) { patch["maxHR"] = maximum }
    if forceResting || mode != originalMode || !same(resting, originalResting) {
      patch["restingHR"] = .object(["mode": .string(mode), "manualValue": resting ?? .null])
    }
    return patch
  }
}
/// The run a user came from to the HR settings page.
public struct HRSuggestionEntry: Sendable, Equatable {
  public let value: Double
  public let workoutID: String
  public let startedAt: Date
  public init(value: Double, workoutID: String, startedAt: Date) { self.value = value; self.workoutID = workoutID; self.startedAt = startedAt }
}
public enum MaximumSuggestionState: Sendable, Equatable {
  /// Offer `value`; `observedAt` is the source run's start, `day` its dataset-local day.
  case suggest(value: Double, observedAt: Date?, day: String?)
  /// The suggestion is filled into the form but not saved yet.
  case adopted(value: Double)
  /// The saved setting is not below the run's (recent) peak.
  case covered(peak: Double)
  case none
  /// Whether the page should remind that adopting only fills the form.
  public var awaitsSave: Bool {
    switch self {
    case .suggest, .adopted: true
    case .covered, .none: false
    }
  }
}
private extension JSON {
  var numericValue: Double? { switch self { case .number(let n): n; case .int(let n): Double(n); default: nil } }
}
public enum HeartRateReferenceText {
  public static func source(_ source: String) -> String {
    switch source {
    case "manual": "固定手填参考"
    case "manual_fallback": "自动数据不足，使用手填备用值"
    case "baseline_28d": "跑前 28 天自动基线"
    case "baseline_sparse": "按跑前稀疏数据估计"
    default: "暂无可用参考"
    }
  }
  /// One line under an empty resting field in automatic mode, from the
  /// active model's resolved resting component; nil when there is none.
  public static func automaticResting(_ component: JSON) -> String? {
    guard case .object = component else { return nil }
    let value = component.number("value").map { "\(Int($0.rounded())) bpm" }
    let days = component.number("sampleDays").map { Int($0) } ?? 0
    switch (component.string("source"), value) {
    case ("baseline_28d", let v?): return "当前自动参考健康数据：近 28 天基线 \(v)（\(days) 天记录）"
    case ("baseline_sparse", let v?): return "当前自动参考健康数据：近期稀疏估计 \(v)（\(days) 天记录，继续佩戴手表可提升准确度）"
    case ("manual_fallback", let v?): return "自动数据不足，正在使用备用值 \(v)"
    default: return "近期健康数据不足 3 天，请同步「健康」数据，或填写一个固定的日常静息心率"
    }
  }
  public static func reason(_ code: String) -> String? {
    switch code {
    case "rhr_manual_review_due", "hrmax_review_due": "参考较旧，建议复核；仍用于本次计算。"
    case "rhr_measurement_date_unknown": "手填参考的测量日期未知，结果为估计。"
    case "legacy_date_semantics": "旧设置的测量日期可能与生效日期混用，按估计参考处理。"
    case "historical_assumption": "这次训练早于该设置的保存或观测时间，按估计处理。"
    case "hrmax_first_reference_backfilled": "这次跑步早于第一条最大心率设置，按该设置估计。"
    case "rhr_sparse_baseline": "静息数据较稀疏，参考为估计。"
    case "rhr_manual_fallback": "静息数据不足，使用手填备用值。"
    case "rhr_observations_insufficient", "rhr_not_configured": "缺少静息参考，可同步健康数据或设置备用值。"
    case "hrmax_missing": "缺少最大心率参考，请在心率设置中填写。"
    case "reference_conflict": "心率参考存在冲突，请检查设置。"
    default: nil
    }
  }
}
public struct WorkoutHeartRateReference: Codable, Sendable {
  public let schemaVersion: String?
  public let policyVersion: String?
  public let stackID: String?
  public let maxHR: HeartRateReferenceComponent
  public let restingHR: HeartRateReferenceComponent
}
public struct HeartRateReferenceComponent: Codable, Sendable {
  public let value: Double?
  public let source: String
  public let basis: String?
  public let status: String
  public let measuredAt: String?
  public let effectiveFrom: String?
  public let sampleDays: Int?
  public let latestSampleAt: String?
  public let reviewRecommended: Bool?
  public let reasonCodes: [String]?
}
