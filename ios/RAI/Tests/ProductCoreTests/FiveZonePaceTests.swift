import Foundation
import Testing
@testable import ProductCore

private func summary(_ status: String, coverage: Double, version: String = "pace-zones/4") -> String {
  """
  {"zoneProfileID":"","stimulusType":"unclassified","secondaryStimulusTypes":[],
   "heartRateCoverage":0,"paceCoverage":\(coverage),"heartRateExposure":[],
   "paceExposure":[],"stimulusScores":[],"explanationCodes":[],"paceZoneStatus":"\(status)",
   "paceZonePolicyVersion":"\(version)"}
  """
}

private func review(five: String?) -> String {
  """
  {"schemaVersion":"rai.workout_pace_analysis/1","policyVersion":"pace-zones/3","defaultView":"personal",
   "reference":null,"personal":\(summary("available", coverage: 0.9, version: "pace-zones/2")),
   "absolute":\(summary("available", coverage: 1, version: "absolute-pace-support/1"))\(five.map { ",\"fiveZoneReview\":" + $0 } ?? "")}
  """
}

@Test func fiveZoneReviewSelectionSharedByCardAndCoverage() throws {
  // Absent: the legacy six-zone personal review.
  let legacy = try JSONDecoder().decode(WorkoutPaceAnalysis.self, from: Data(review(five: nil).utf8))
  #expect(!legacy.selection.isFiveZone)
  #expect(legacy.selection.coverage == 0.9)

  // Present and unavailable: the five-zone status wins, coverage is not a zero.
  let unavailable = try JSONDecoder().decode(WorkoutPaceAnalysis.self, from: Data(review(five: """
    {"policyVersion":"pace-zones/4","summary":\(summary("personal_evidence_insufficient", coverage: 0)),"reference":null}
    """).utf8))
  #expect(unavailable.selection.isFiveZone)
  #expect(unavailable.selection.summary?.paceZoneStatus == "personal_evidence_insufficient")
  #expect(unavailable.selection.coverage == nil)

  // Pre-run reference needs no extra header note above the card.
  let preRun = try JSONDecoder().decode(WorkoutPaceAnalysis.self, from: Data(review(five: """
    {"policyVersion":"pace-zones/4","summary":\(summary("available", coverage: 0.99)),
     "reference":{"source":"pre_run","evidenceCutoffAtUs":1,"latestEvidenceAtUs":1,"includesTargetWorkout":false,"purpose":"workout_review"}}
    """).utf8))
  #expect(preRun.selection.referenceNote == nil)

  // Post-run estimate wording depends on whether this run contributed.
  for (includes, note) in [(true, "含本次记录估计，仅供本次复盘"), (false, "按结束时已有记录估计，仅供本次复盘")] {
    let a = try JSONDecoder().decode(WorkoutPaceAnalysis.self, from: Data(review(five: """
      {"policyVersion":"pace-zones/4","summary":\(summary("available", coverage: 0.8)),
       "reference":{"source":"post_run_estimate","evidenceCutoffAtUs":1,"latestEvidenceAtUs":null,"includesTargetWorkout":\(includes),"purpose":"workout_review"}}
      """).utf8))
    #expect(a.selection.coverage == 0.8)
    #expect(a.selection.referenceNote == note)
  }

  // Unknown version: the rest of the review still decodes, nothing is shown as zero.
  let future = try JSONDecoder().decode(WorkoutPaceAnalysis.self, from: Data(review(five: """
    {"policyVersion":"pace-zones/9","summary":{"unexpected":true},"reference":null}
    """).utf8))
  if case .unsupportedVersion(let v) = future.selection { #expect(v == "pace-zones/9") } else { Issue.record("expected unsupported") }
  #expect(future.selection.coverage == nil)
  #expect(future.personal.paceZoneStatus == "available")
}

@Test func paceProfileDecodingAndOpenEnds() throws {
  let json = """
  {"policyVersion":"pace-zones/4","status":"available","validUntil":"2026-12-31","reasonCodes":[],
   "zones":[{"zone":"Z1","label":"recovery","fastPaceSecondsPerKm":335.5,"slowPaceSecondsPerKm":null,"support":"supported"},
            {"zone":"Z2","label":"easy","fastPaceSecondsPerKm":289.8,"slowPaceSecondsPerKm":335.5,"support":"supported"},
            {"zone":"Z3","label":"steady","fastPaceSecondsPerKm":268.4,"slowPaceSecondsPerKm":289.8,"support":"supported"},
            {"zone":"Z4","label":"threshold","fastPaceSecondsPerKm":247.6,"slowPaceSecondsPerKm":268.4,"support":"supported"},
            {"zone":"Z5","label":"suprathreshold","fastPaceSecondsPerKm":null,"slowPaceSecondsPerKm":247.6,"support":"supported"}]}
  """
  let p = try JSONDecoder().decode(FitnessPaceProfile.self, from: Data(json.utf8))
  #expect(p.isAvailable && !p.isEstimated)
  #expect(FitnessPaceProfileText.range(p.zones[0]) == "慢于 5′36″ /km")
  #expect(FitnessPaceProfileText.range(p.zones[2]) == "4′28″–4′50″ /km")
  #expect(FitnessPaceProfileText.range(p.zones[4]) == "4′08″ 或更快 /km")
  #expect(FiveZoneText.name(zone: "Z5", label: "suprathreshold") == "超阈")

  let missing = try JSONDecoder().decode(FitnessPaceProfile.self, from: Data("""
    {"policyVersion":"pace-zones/4","status":"profile_expired","reasonCodes":["daily_reference_expired"],"zones":[]}
    """.utf8))
  #expect(!missing.isAvailable)
  #expect(FitnessPaceProfileText.status(missing) == "跑力参考已过期，完成新的跑步后更新")
}

@Test func trainingPaceLabelsFollowFinalFocusAndSteps() {
  #expect(AdaptivePlanText.paceLabel(focus: "tempo", steps: ["warmup", "work", "cooldown"], modifiedByUser: false) == "主段参考")
  #expect(AdaptivePlanText.paceLabel(focus: "tempo", steps: [], modifiedByUser: false) == "目标配速")
  #expect(AdaptivePlanText.paceLabel(focus: "long_race_pace", steps: ["work"], modifiedByUser: false) == "轻松段参考")
  #expect(AdaptivePlanText.paceLabel(focus: "aerobic_base", steps: [], modifiedByUser: false) == "轻松配速参考")
  #expect(AdaptivePlanText.paceLabel(focus: "vo2max", steps: ["repeat"], modifiedByUser: true) == "目标配速")
  #expect(AdaptivePlanText.paceFallback(reasons: ["pace_target_unavailable"], hasHeartRate: true) == "暂无可靠配速目标，按目标心率执行")
  #expect(AdaptivePlanText.paceFallback(reasons: ["pace_target_unavailable"], hasHeartRate: false) == "暂无可靠配速目标，按步骤自感用力执行")
  #expect(AdaptivePlanText.paceFallback(reasons: ["pace_target_effort_based"], hasHeartRate: false) == "恢复课不设配速，按体感轻松完成")
  #expect(AdaptivePlanText.paceFallback(reasons: [], hasHeartRate: true) == nil)
}
