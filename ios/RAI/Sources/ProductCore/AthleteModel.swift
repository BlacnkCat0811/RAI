import Foundation
import SyncCore

// Raw server vocabulary is preserved, including future status/reason/unit
// values. Unknown vocabulary never participates in an unsafe numeric fallback.
public struct ProductCode: RawRepresentable, Codable, Hashable, Sendable {
  public var rawValue: String
  public init(rawValue: String) { self.rawValue = rawValue }
  public init(from decoder: Decoder) throws { rawValue = try decoder.singleValueContainer().decode(String.self) }
  public func encode(to encoder: Encoder) throws { var c = encoder.singleValueContainer(); try c.encode(rawValue) }
}
public struct ProductMetricState: RawRepresentable, Codable, Hashable, Sendable {
  public var rawValue: String
  public init(rawValue: String) { self.rawValue = rawValue }
  public init(from decoder: Decoder) throws { rawValue = try decoder.singleValueContainer().decode(String.self) }
  public func encode(to encoder: Encoder) throws { var c = encoder.singleValueContainer(); try c.encode(rawValue) }
  public var isKnown: Bool { ["available", "limited", "collecting", "unavailable", "stale"].contains(rawValue) }
}
public struct ProductUnit: RawRepresentable, Codable, Hashable, Sendable {
  public var rawValue: String
  public init(rawValue: String) { self.rawValue = rawValue }
  public init(from decoder: Decoder) throws { rawValue = try decoder.singleValueContainer().decode(String.self) }
  public func encode(to encoder: Encoder) throws { var c = encoder.singleValueContainer(); try c.encode(rawValue) }
}
public struct MetricLineageSummary: Codable, Equatable, Sendable { public var dataSources: [ProductCode] }
public struct MetricEnvelope: Codable, Equatable, Sendable {
  public var mode: String?, evidenceAt: Int64?, validBefore: Int64?
  public var id: String, metric: String, modelVersion: String, payloadVersion: String, mappingVersion: String
  public var state: ProductMetricState
  public var modelStatus: ProductCode, quality: ProductCode
  public var confidence: Double?
  public var evidenceSupport: ProductCode
  public var asOf: Int64?, evaluationAt: Int64
  public var freshness: ProductCode
  public var updatedAt: Int64?
  /// When the release carrying this value was published (µs); absent when missing.
  public var publishedAt: Int64?
  public var reasonCodes: [ProductCode], productReasonCodes: [ProductCode]
  /// Server-chosen reason to show (explicit priority); older servers omit it.
  public var primaryReason: ProductCode?
  public var lineageSummary: MetricLineageSummary
  public var technicalError: ProductCode?
  /// The reason a single-line presentation shows: the server's primary
  /// reason, else the first of the frozen lexicographic list.
  public var displayReason: ProductCode? {
    // A model version this build does not know is new server functionality.
    if !modelVersion.isEmpty && !modelVersionKnown { return ProductCode(rawValue: "model_update_required") }
    return primaryReason ?? productReasonCodes.first
  }
  public var modelVersionKnown: Bool { Self.knownVersions[metric]?.contains(modelVersion) == true }
  public var supportsPresentation: Bool {
    modelVersionKnown && state.isKnown
      && Self.mappings.contains(mappingVersion)
      && ["fresh", "current", "aging", "stale", "expired", "unknown"].contains(freshness.rawValue)
  }
  static let knownVersions: [String: [String]] = {
    ["trainingLoad": ["rai.training_load.hrr_integral/v1", "rai.training_load.hrr_integral/v2"],
      "runningFitness": ["rai.running_fitness/v1"],
      "externalVO2Max": ["rai.vo2max.external_projection/v1"],
      "physiologicalRecovery": ["rai.recovery.physiological/v1", "rai.recovery.physiological/v2", "rai.recovery.physiological/v3", "rai.recovery.physiological/v4"],
      "trainingReadiness": ["rai.readiness.training/v1", "rai.readiness.training/v2", "rai.readiness.training/v3", "rai.readiness.training/v4"],
      "sessionRecovery": ["rai.session_recovery/v1"], "loadFocus": ["rai.load_focus/v1"],
      "raiVO2Max": ["rai.vo2max.submax/v1"]]
  }()
  public var presentationValueAvailable: Bool {
    supportsPresentation && ["available", "limited"].contains(state.rawValue)
      && !["stale", "expired"].contains(freshness.rawValue) && technicalError == nil
  }
  public var presentationState: ProductMetricState {
    if modelVersion.isEmpty && state.isKnown && Self.mappings.contains(mappingVersion) { return state }
    return supportsPresentation ? state : ProductMetricState(rawValue: "limited")
  }
  static let mappings = ["rai.product_metric_mapping/1", "rai.product_metric_mapping/2", "rai.product_metric_mapping/3", "rai.product_metric_mapping/4"]
  public var stateLocalizationKey: String { "athlete_model.state." + presentationState.rawValue }
  // Confidence is evidence support; V1 exposes no probability/percentage label.
  public var evidenceLocalizationKey: String {
    let known = ["not_presented", "limited_evidence", "moderate_evidence", "stronger_evidence"]
    return "athlete_model.evidence." + (known.contains(evidenceSupport.rawValue) ? evidenceSupport.rawValue : "not_presented")
  }
  public func reasonLocalizationKey(_ reason: ProductCode) -> String {
    let known = ["not_enough_history", "insufficient_evidence", "data_sync_incomplete", "source_conflict", "source_selection_required", "data_stale",
      "missing_heart_rate", "recovery_data_incomplete", "training_load_unknown", "no_sample", "deleted", "not_product_activated",
      "model_result_pending", "model_update_required", "model_switching", "unsupported", "technical_failure"]
    return "athlete_model.reason." + (known.contains(reason.rawValue) ? reason.rawValue : "generic")
  }
}
public struct MetricFact: Codable, Equatable, Sendable { public var code: ProductCode; public var value: Double?; public var unit: ProductUnit }
public struct MetricExplanation: Codable, Equatable, Sendable { public var headline: ProductCode; public var supportingFacts: [MetricFact]; public var limitations: [ProductCode] }
public struct MetricTrend: Codable, Equatable, Sendable { public var kind: ProductCode; public var value: Double?; public var unit: ProductUnit; public var reasonCodes: [ProductCode] }
public struct AthleteMetric<Value: Codable & Equatable & Sendable>: Codable, Equatable, Sendable {
  public var envelope: MetricEnvelope
  public var value: Value?
  public var trend: MetricTrend
  public var explanation: MetricExplanation
  public private(set) var unsupportedPayload: JSON?
  private enum CodingKeys: String, CodingKey { case envelope, value, trend, explanation }
  public init(from decoder: Decoder) throws {
    let c = try decoder.container(keyedBy: CodingKeys.self)
    envelope = try c.decode(MetricEnvelope.self, forKey: .envelope)
    trend = try c.decode(MetricTrend.self, forKey: .trend)
    explanation = try c.decode(MetricExplanation.self, forKey: .explanation)
    if envelope.supportsPresentation {
      value = try c.decodeIfPresent(Value.self, forKey: .value)
      unsupportedPayload = nil
    } else {
      value = try? c.decodeIfPresent(Value.self, forKey: .value)
      unsupportedPayload = value == nil ? try c.decodeIfPresent(JSON.self, forKey: .value) : nil
    }
  }
  public func encode(to encoder: Encoder) throws {
    var c = encoder.container(keyedBy: CodingKeys.self)
    try c.encode(envelope, forKey: .envelope)
    try c.encode(trend, forKey: .trend)
    try c.encode(explanation, forKey: .explanation)
    if let unsupportedPayload { try c.encode(unsupportedPayload, forKey: .value) }
    else { try c.encode(value, forKey: .value) }
  }
  // An unknown model payload can still be decoded/round-tripped and inspected.
  // Existing UI must use presentationValue and the server state mapping.
  public var presentationValue: Value? {
    guard envelope.supportsPresentation, ["available", "limited"].contains(envelope.state.rawValue),
      !["stale", "expired"].contains(envelope.freshness.rawValue), envelope.technicalError == nil else { return nil }
    return value
  }
}
public struct TrainingLoadValue: Codable, Equatable, Sendable {
  public var latestWorkoutLoad: Double?, latestWorkoutAsOf: Int64?
  public var acute: Double?, chronic: Double?, balance: Double?, trend7: Double?
  public var knownness: ProductCode, unit: ProductUnit, stateUnit: ProductUnit, stateModelVersion: String
}
/// The retired running-ability slot: servers return it without a value and
/// the client never presents it. Running fitness replaced it.
public struct RunningAbilityValue: Codable, Equatable, Sendable {
  public var score: Double?
}
public struct RAIVO2Value: Codable, Equatable, Sendable {
  public var value: Double?
  public var unit: ProductUnit
  public var experimental: Bool
  public var evidenceMode: ProductCode
  public var stability: ProductCode
  public var independentWorkoutCount: Int
  public var sensitivityLow: Double?
  public var sensitivityHigh: Double?
  public var sensitivityRelativeWidth: Double?
  public var source: ProductCode
}
public struct ExternalVO2Value: Codable, Equatable, Sendable {
  public var value: Double?
  public var unit: ProductUnit
  public var provider: ProductCode
  public var origin: ProductCode?
  public var sampleDate: Int64?
  public var externalEstimate: Bool
}
public struct RecoveryComponentState: Codable, Equatable, Sendable { public var availability: ProductCode, relativeToBaseline: ProductCode }
public struct RecoveryValue: Codable, Equatable, Sendable {
  public var components: [String: RecoveryV3Component]?, missingComponents: [String]?
  public var baselineNights: Int?, trendNights: Int?, sleepRelativeToHabit: Bool?
  public var score: Double?, unit: ProductUnit, baselineState: ProductCode
  public var hrv: RecoveryComponentState, rhr: RecoveryComponentState, sleep: RecoveryComponentState
  /// normal / mild_deviation / marked_deviation; absent without a score.
  public var deviationLevel: String?
}
public struct ReadinessValue: Codable, Equatable, Sendable {
  public var range: ModelRange?, physiologicalCap: Double?, sessionCap: Double?, weeklyCap: Double?
  public var score: Double?, recoveryScore: Double?, loadMultiplier: Double?, recentRecordedLoad: Double?
  public var unit: ProductUnit, scope: ProductCode
}
public typealias TrainingLoadMetric = AthleteMetric<TrainingLoadValue>
public typealias RunningAbilityMetric = AthleteMetric<RunningAbilityValue>
public typealias ExternalVO2Metric = AthleteMetric<ExternalVO2Value>
public typealias RAIVO2Metric = AthleteMetric<RAIVO2Value>
public typealias RecoveryMetric = AthleteMetric<RecoveryValue>
public typealias ReadinessMetric = AthleteMetric<ReadinessValue>
public struct AthleteProductAssignment: Codable, Equatable, Sendable { public var channel: ProductCode, stackID: String, version: Int64 }
public struct AthleteModelSnapshot: Codable, Equatable, Sendable {
  public var runningFitness: RunningFitnessMetric?
  public var sessionRecovery: AthleteMetric<SessionRecoveryValue>?, loadFocus: AthleteMetric<LoadFocusValue>?
  public var schemaVersion: String, asOf: Int64, evaluationAt: Int64, datasetRevision: Int64
  public var timezone: String, calendarDate: String, assignment: AthleteProductAssignment, responseState: ProductCode
  public var presentationOrder: [ProductCode], notices: [ProductCode]
  public var trainingLoad: TrainingLoadMetric, runningAbility: RunningAbilityMetric, externalVO2Max: ExternalVO2Metric
  public var physiologicalRecovery: RecoveryMetric, trainingReadiness: ReadinessMetric
  public var raiVO2Max: RAIVO2Metric?
  /// The server serves today's previous complete release while a sync has it
  /// recomputed (absent on older servers).
  public var updating: Bool?
  /// When the shown release was published (µs): the newest publication time
  /// of its metrics, else the evaluation time on servers that omit it.
  public var releasePublishedAt: Int64 {
    let times = [trainingLoad.envelope.publishedAt, physiologicalRecovery.envelope.publishedAt, trainingReadiness.envelope.publishedAt,
      runningFitness?.envelope.publishedAt, sessionRecovery?.envelope.publishedAt].compactMap { $0 }
    return times.max() ?? evaluationAt
  }
  public var supportsPresentation: Bool { ["rai.athlete_model/1", "rai.athlete_model/2", "rai.athlete_model/3", "rai.athlete_model/4"].contains(schemaVersion) }
}


public struct AthleteHistoryPoint: Codable, Equatable, Sendable, Identifiable {
  public var date: String, metric: String, state: String, unit: String, modelVersion: String, payloadVersion: String
  public var value: Double?
  public var reasonCodes: [String]
  /// Other known scalars of the metric (trainingLoad: chronic, balance, dailyLoad).
  public var components: [String: Double]?
  public var id: String { date }
}
public struct AthleteHistoryPage: Codable, Equatable, Sendable {
  public var metric: String, view: String
  public var points: [AthleteHistoryPoint]
  public var nextCursor: String?
  public var assignment: AthleteProductAssignment
}

// Read-only product projection of research diagnostics. Values are display
// scalars only; evidence arrays and source epochs never leave the server.
public struct AthleteDiagnosticSupport: Codable, Equatable, Sendable {
  public var level: String, fraction: Double, count: Int
}
public struct AthleteDiagnosticDurability: Codable, Equatable, Sendable {
  public var workoutID: String
  public var durationSeconds: Double, analyzedSeconds: Double
  public var ef1: Double?, ef2: Double?, decoupling: Double?, paceDecay: Double?
}
public struct AthleteDiagnosticEfficiency: Codable, Equatable, Sendable {
  public var workoutID: String
  public var efficiencyMPerBeat: Double?, speedMPerMin: Double?, heartRateBPM: Double?
  public var validSeconds: Double
}
public struct AthleteDiagnosticCriticalSpeed: Codable, Equatable, Sendable {
  public var csMPS: Double?, dPrimeMeters: Double?, r2: Double?
  public var workoutCount: Int
}
public struct AthleteDiagnosticSettling: Codable, Equatable, Sendable {
  public var hours: Double?, bucket: String?
  // null on a day without measured load (OpenAPI: number or null).
  public var load: Double?
  public var baseline: Double, score: Double
}
public struct AthleteDiagnosticItem: Codable, Equatable, Sendable, Identifiable {
  public var key: String, model: String, version: String, schemaVersion: String
  public var experimental: Bool
  public var status: String
  public var reasonCodes: [String]
  public var support: AthleteDiagnosticSupport
  public var asOfUs: Int64, publishedAtUs: Int64
  public var day: String
  public var durability: AthleteDiagnosticDurability?
  public var efficiency: AthleteDiagnosticEfficiency?
  public var criticalSpeed: AthleteDiagnosticCriticalSpeed?
  public var loadSettling: AthleteDiagnosticSettling?
  public var id: String { key }
  public var isAvailable: Bool { ["available", "partial"].contains(status) }
}
public struct AthleteDiagnostics: Codable, Equatable, Sendable {
  public var schemaVersion: String
  public var asOfUs: Int64
  public var calendarDate: String
  public var assignment: AthleteProductAssignment
  public var experimental: Bool
  public var items: [AthleteDiagnosticItem]
  public var supportsPresentation: Bool { schemaVersion == "rai.athlete_diagnostics/1" }
  public func item(_ key: String) -> AthleteDiagnosticItem? { items.first { $0.key == key } }
}

public struct ModelRange: Codable, Equatable, Sendable { public var low: Double, high: Double }
public struct RecoveryV3Component: Codable, Equatable, Sendable {
  public var state: String, observed: Double?, used: Double?, trend: Double?
  public var trendNights: Int, baselineNights: Int, evidenceAt: Int64?, sourceEpoch: String
  public var inputBasis: String?, meanSamples: Int?
}

extension RecoveryValue {
  public var inputSourceDescriptions: [String] {
    ["hrv", "rhr", "sleep"].compactMap { key in
      guard let component = components?[key], let basis = component.inputBasis else { return nil }
      let name = ["hrv": "HRV", "rhr": "静息心率", "sleep": "睡眠"][key] ?? key
      switch basis {
      case "observed": return "\(name)：当晚实测"
      case "recent_mean": return "\(name)：最近 \(component.meanSamples ?? component.trendNights) 次有效观测均值"
      case "user_entered": return "\(name)：用户填写值"
      case "default_baseline": return "\(name)：默认基准估计"
      default: return "\(name)：估计"
      }
    }
  }
}
public struct SessionRecoveryValue: Codable, Equatable, Sendable {
  public var remainingHours: Double?
  public var range: ModelRange?
  public var readyAfter: Int64?
  public var overflow: Bool
  public var scope: String
  public var text: String {
    if overflow { return ">168 小时" }
    guard let range else { return "训练基线积累中" }
    return "约 \(Int(range.low.rounded(.down)))–\(Int(range.high.rounded(.up))) 小时"
  }
}
public struct LoadFocusBuckets: Codable, Equatable, Sendable {
  public var lowAerobicAU: Double, highAerobicAU: Double, anaerobicProxyAU: Double, unclassifiedAU: Double
}
public struct LoadFocusWindow: Codable, Equatable, Sendable {
  public var windowDays: Int, buckets: LoadFocusBuckets, unknownWorkouts: Int, classifiedCoverage: Double?, denominator: String, classificationMethod: String
}
public struct LoadFocusValue: Codable, Equatable, Sendable { public var windows: [LoadFocusWindow] }
public struct WorkoutLoadFocus: Codable, Equatable, Sendable {
  public var buckets: LoadFocusBuckets, classificationMethod: String
  public var knownAU: Double?, reasonCodes: [String]
}
