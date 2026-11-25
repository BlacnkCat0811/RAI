import Foundation
import Testing
@testable import ProductCore

struct WorkoutDetailTests {
  @Test func decodesNativeDetailAndSeriesContracts() throws {
    let detailJSON = """
    {
      "workout": {
        "workoutID": "11111111-1111-1111-1111-111111111111",
        "startedAtUs": 1700000000000000, "endedAtUs": 1700003600000000,
        "durationS": 3600, "elapsedS": 3600, "distanceM": 10000, "activityType": 37,
        "activeEnergyKcal": 700, "averagePaceSPerKm": 360, "averageHeartRateBpm": 150,
        "averageCadenceSpm": 180, "averagePowerW": 250, "averageStrideLengthM": 1.1,
        "averageVerticalOscillationCm": 8.2, "averageGroundContactTimeMs": 240,
        "indoor": false, "sessionType": "TEMPO", "sourceCategory": "apple_watch",
        "analysisStatus": "published", "analysisAvailable": true,
        "modelVersion": "workout.features/v2+training_load.trimp/v1",
        "assessmentStatus": "published", "qualityScore": 0.82,
        "heartRateCoverage": 0.95, "heartRateSampleCount": 120, "routeQuality": 0.9,
        "routePointCount": 500, "sourceConfidence": 1, "stimulusConfidence": 0.7,
        "stimulusType": "lactate_threshold", "missingReasons": [], "explanationCodes": ["detail_series_sampled_600"]
      },
      "environment": {
        "weatherCondition": null, "temperatureC": 30, "humidityPercent": 80,
        "status": "applied", "policyVersion": "environment.correction/v1",
        "reasonCodes": ["heat_humidity_adjustment"],
        "correction": {"environment": 0.0375, "elevation": 0.0, "total": 0.0375},
        "adjusted": {"durationS": 3469.9, "paceSPerKm": 347.0}
      },
      "summary": {"averagePaceSPerKm": 360, "gradeAdjustedPaceSPerKm": 350, "coveredSplits": 10, "totalSplits": 10, "elevationGainM": 50, "routeQuality": 0.9},
      "trainingLoad": {"load": 120, "intensity": 2, "confidence": 1, "source": "training_load.trimp/v1", "stimulusType": "unclassified", "rpe": null, "missingReasons": []},
      "zoneSummary": {
        "zoneProfileID": "hrr:50:200", "stimulusType": "lactate_threshold", "secondaryStimulusTypes": ["aerobic_base"],
        "stimulusConfidence": 0.7, "heartRateCoverage": 0.95, "paceCoverage": 0,
        "heartRateExposure": [{"zone": "lactate_threshold", "durationSeconds": 600, "distanceMeters": 0, "fraction": 0.2}],
        "paceExposure": [], "stimulusScores": [{"stimulusType": "lactate_threshold", "qualifyingSeconds": 600, "targetSeconds": 1200, "score": 0.35, "confidence": 0.7}],
        "explanationCodes": ["hr_zones_from_parameter_set"], "paceZoneStatus": "threshold_pace_unavailable"
      },
      "route": {"points": [{"latitude": 31.2, "longitude": 121.4, "elevationM": 10, "speedMPS": 3, "timestampUs": 1700000000000000}], "kilometerMarkers": [], "pointCount": 1},
      "override": null
    }
    """
    var detail = try JSONDecoder().decode(WorkoutDetailResponse.self, from: Data(detailJSON.utf8))
    #expect(detail.workout.workoutID.hasPrefix("1111"))
    #expect(detail.workout.averagePaceSPerKm == 360)
    #expect(detail.environment?.status == "applied")
    #expect(detail.zoneSummary?.stimulusScores.first?.score == 0.35)
    #expect(detail.trainingLoad?.load == 120)
    #expect(detail.route.points.count == 1)
    #expect(detail.zoneCoverageSummaries.map(\.label) == ["心率区间", "个人配速区间"])
    #expect(detail.zoneCoverageSummaries.map(\.coverage) == [0.95, nil])

    // A review can classify the whole run while the legacy pre-run profile is
    // unavailable. Summary coverage must follow the personal review even
    // when absolute distribution is available but personal evidence is not.
    func paceSummary(_ coverage: Double, _ status: String) -> String {
      """
      {"zoneProfileID":"","stimulusType":"unclassified","secondaryStimulusTypes":[],
       "heartRateCoverage":0,"paceCoverage":\(coverage),"heartRateExposure":[],
       "paceExposure":[],"stimulusScores":[],"explanationCodes":[],"paceZoneStatus":"\(status)"}
      """
    }
    for (personalCoverage, personalStatus, absoluteCoverage, absoluteStatus, expected) in [
      (1.0, "available", 1.0, "available", [0.95, 1.0] as [Double?]),
      (0.0, "personal_evidence_insufficient", 1.0, "available", [0.95, nil]),
      (0.4, "available", 1.0, "available", [0.95, 0.4]),
      (0.0, "input_unavailable", 0.0, "speed_unavailable", [0.95, nil])
    ] {
      let reviewJSON = """
      {"schemaVersion":"rai.workout_pace_analysis/1","policyVersion":"pace-zones/3",
       "defaultView":"personal","reference":null,
       "personal":\(paceSummary(personalCoverage, personalStatus)),
       "absolute":\(paceSummary(absoluteCoverage, absoluteStatus))}
      """
      detail.paceAnalysis = try JSONDecoder().decode(WorkoutPaceAnalysis.self, from: Data(reviewJSON.utf8))
      #expect(detail.zoneCoverageSummaries.map(\.label) == ["心率区间", "个人配速区间"])
      #expect(detail.zoneCoverageSummaries.map(\.coverage) == expected)
      #expect(detail.zoneSummary?.paceCoverage == 0)
    }

    // Old servers with a valid personal profile retain their measured coverage.
    detail.paceAnalysis = nil
    let availableLegacyJSON = detailJSON
      .replacingOccurrences(of: "\"paceCoverage\": 0", with: "\"paceCoverage\": 0.7")
      .replacingOccurrences(of: "threshold_pace_unavailable", with: "available")
    let legacy = try JSONDecoder().decode(WorkoutDetailResponse.self, from: Data(availableLegacyJSON.utf8))
    #expect(legacy.zoneCoverageSummaries.map(\.coverage) == [0.95, 0.7])

    let seriesJSON = """
    {
      "workoutID": "11111111-1111-1111-1111-111111111111",
      "startedAtUs": 1700000000000000, "endedAtUs": 1700003600000000, "durationS": 3600,
      "splits": [{"index": 1, "distanceM": 1000, "durationS": 360, "averagePaceSPerKm": 360, "averageHeartRateBpm": 150, "averageCadenceSpm": 180,
        "grade": {"policyVersion": "grade_adjustment.minetti/v1", "elevationChangeMeters": 10, "gainMeters": 10, "lossMeters": 0, "gradePercent": 1, "gradeAdjustedPaceSPerKm": 356, "reasonCodes": []}}],
      "grade": {"policyVersion": "grade_adjustment.minetti/v1", "coveredSplits": 1, "totalSplits": 1, "gainMeters": 10, "lossMeters": 0, "gradeAdjustedPaceSPerKm": 356, "reasonCodes": []},
      "segments": [], "segmentPlan": null, "segmentNote": "", "hasMeasuredWorkoutSteps": false, "dynamics": null,
      "series": {
        "pace": {"unit": "s/km", "totalSamples": 1, "points": [{"offsetS": 0, "value": 360}]},
        "heartRate": {"unit": "count/min", "totalSamples": 1, "points": [{"offsetS": 0, "value": 150}]},
        "cadence": {"unit": "spm", "totalSamples": 0, "points": []},
        "strideLength": {"unit": "m", "totalSamples": 0, "points": []},
        "power": {"unit": "W", "totalSamples": 0, "points": []},
        "groundContactTime": {"unit": "ms", "totalSamples": 0, "points": []},
        "verticalOscillation": {"unit": "cm", "totalSamples": 0, "points": []},
        "elevation": {"unit": "m", "totalSamples": 1, "points": [{"offsetS": 0, "value": 10}]}
      }
    }
    """
    let series = try JSONDecoder().decode(WorkoutSeriesResponse.self, from: Data(seriesJSON.utf8))
    #expect(series.splits.count == 1)
    #expect(series.series.pace.points.first?.value == 360)
    #expect(WorkoutMetricKind.pace.series(series.series).totalSamples == 1)
  }

  @Test func decodesFreshnessStatesAndEmptyBundle() throws {
    let json = """
    {"workoutID":"11111111-1111-1111-1111-111111111111","facts":{"committedAt":"2026-10-31T00:00:00Z","lastBatchAt":"","batches":1},
     "analysis":{"status":"pending","available":false,"jobID":"","publishedAt":""},
     "series":[{"metric":"pace","samples":0,"state":"not_seen_yet","lastAvailableAt":""}],
     "completeness":"partial","deliveryState":"delivered","analysisState":"pending","stabilityState":"settling"}
    """
    let freshness = try JSONDecoder().decode(WorkoutFreshness.self, from: Data(json.utf8))
    #expect(freshness.seriesState("pace") == "not_seen_yet")
    #expect(WorkoutSeriesBundle.empty.pace.points.isEmpty)
  }
  @Test func hrMaxHintOnlyForAValidPeakAboveTheUsedMaximum() {
    #expect(WorkoutDetailResponse.hrMaxHint(peak: 194, usedMax: 190) == 194)
    #expect(WorkoutDetailResponse.hrMaxHint(peak: 194, usedMax: nil) == 194)
    // Rounding to the displayed value must not read "190, above 190".
    #expect(WorkoutDetailResponse.hrMaxHint(peak: 190, usedMax: 189.6) == nil)
    // 220 bpm cannot be saved, so it is never offered.
    #expect(WorkoutDetailResponse.hrMaxHint(peak: 220, usedMax: 190) == nil)
    #expect(WorkoutDetailResponse.hrMaxHint(peak: nil, usedMax: 190) == nil)
    #expect(WorkoutDetailResponse.hrMaxHint(peak: .nan, usedMax: 190) == nil)
  }
  @Test func modelQualificationExplainsWhyARunIsNotUsed() throws {
    // Older servers still send the retired runningAbility qualification; it is ignored.
    let json = #"{"runningAbility":{"status":"ineligible","reasonCodes":["effort_unconfirmed"]},"trainingLoad":{"status":"conditional","reasonCodes":[]}}"#
    let q = try JSONDecoder().decode(WorkoutModelQualification.self, from: Data(json.utf8))
    #expect(WorkoutQualificationText.trainingLoad(q.trainingLoad) == "负荷：估算")
    #expect(WorkoutQualificationText.trainingLoad(WorkoutQualification(status: "pending", reasonCodes: [])) == "负荷：计算中")
    // Reference reason codes become short labels; unknown codes are never shown raw.
    let estimated = WorkoutQualification(status: "conditional", reasonCodes: ["historical_assumption", "legacy_date_semantics", "rhr_manual_review_due", "hrmax_review_due", "future_code"])
    #expect(WorkoutQualificationText.trainingLoad(estimated) == "负荷：估算（历史设置、旧设置、参考待复核）")
  }

  @Test func decodesTrainingEffectCompletePartialAndUnknown() throws {
    let complete = """
    {"schemaVersion":"rai.training_effect/1","workoutID":"w","aerobic":{"value":3.7,"label":"improving","status":"complete","reasonCodes":[]},
     "anaerobic":{"value":null,"label":"","status":"unavailable","reasonCodes":["speed_reference_unavailable"]},
     "epocPeak":157.0,"epocPeakAtUs":1,"trainingLevel":6.2,"trainingLevelStatus":"observed","anaerobicWorkM":null,"anaerobicReserveM":null,"anaerobicPeakM":null,
     "highIntensitySeconds":0,"unsupportedSeconds":0,"bouts":0,"policy":"p","inputHash":"h","futureField":{"x":1}}
    """
    let e = try JSONDecoder().decode(WorkoutTrainingEffect.self, from: Data(complete.utf8))
    #expect(e.aerobic?.value == 3.7)
    #expect(TrainingEffectText.label(e.aerobic!) == "提升")
    #expect(e.anaerobic?.value == nil)
    #expect(TrainingEffectText.reasons(e.anaerobic!) == ["缺少这次跑步之前可用的速度能力基准"])
    #expect(e.bouts == 0 && e.trainingLevel == 6.2)

    // Missing fields and an unknown label still decode; the value decides the band.
    let partial = #"{"aerobic":{"value":5.0,"label":"something_new"},"anaerobic":{"value":1.2,"status":"estimated","reasonCodes":["short_sprint_uncorroborated","unknown_code"]}}"#
    let p = try JSONDecoder().decode(WorkoutTrainingEffect.self, from: Data(partial.utf8))
    #expect(TrainingEffectText.label(p.aerobic!) == "过量")
    #expect(TrainingEffectText.isOverreaching(p.aerobic!))
    #expect(p.anaerobic?.isEstimated == true)
    #expect(TrainingEffectText.label(p.anaerobic!) == "轻微")
    #expect(TrainingEffectText.reasons(p.anaerobic!) == ["短冲刺缺少功率或步频佐证，未计入"])
    #expect(p.epocPeak == nil && p.schemaVersion == nil)

    let missingHR = TrainingEffectScore(value: nil, label: "", status: "unavailable", reasonCodes: ["hr_reference_missing"])
    #expect(TrainingEffectText.label(missingHR) == "暂无")
    #expect(TrainingEffectText.reasons(missingHR) == ["缺少可用的最大／静息心率参考，请检查心率设置"])
    #expect(!TrainingEffectText.isOverreaching(missingHR))
    #expect(TrainingEffectText.levelStatus("default") == "默认")
  }

  @Test func decodesPaceZoneExposureAndOpenEndedBands() throws {
    let json = """
    {
      "zoneProfileID": "", "stimulusType": "unclassified", "secondaryStimulusTypes": [], "stimulusConfidence": null,
      "heartRateCoverage": 0, "paceCoverage": 0.83,
      "heartRateExposure": [],
      "paceExposure": [{"zone": "Z2", "durationSeconds": 200, "distanceMeters": 560, "fraction": 0.4}],
      "stimulusScores": [], "explanationCodes": ["pace_zones_from_pre_run_fitness"],
      "paceZoneStatus": "available", "paceZoneProfileDate": "2026-11-11",
      "paceZonePolicyVersion":"pace-zones/2", "paceClassifiedSeconds":500, "paceUnknownSeconds":100,
      "paceAnalyzableSeconds":600, "paceObservedSeconds":200, "paceReconstructedSeconds":300,
      "paceZonePublicationID":"synthetic-publication", "paceZoneContentHash":"synthetic-hash",
      "paceZones": [
        {"zone": "Z1", "label": "recovery", "fastPaceSecondsPerKm": 400, "slowPaceSecondsPerKm": null, "support": "supported"},
        {"zone": "Z2", "label": "aerobic_endurance", "fastPaceSecondsPerKm": 333.3, "slowPaceSecondsPerKm": 400, "support": "supported"},
        {"zone": "Z6", "label": "anaerobic_power", "fastPaceSecondsPerKm": null, "slowPaceSecondsPerKm": 222.2, "support": "insufficient_evidence"}
      ]
    }
    """
    let zones = try JSONDecoder().decode(WorkoutZoneSummary.self, from: Data(json.utf8))
    #expect(zones.paceZoneStatus == "available")
    #expect(zones.paceZonePolicyVersion == "pace-zones/2")
    #expect(zones.paceUnknownSeconds == 100)
    #expect(zones.paceReconstructedSeconds == 300)
    #expect(zones.paceZonePublicationID == "synthetic-publication")
    #expect(zones.paceBand("Z6")?.canClassify == false)
    #expect(zones.paceBand("Z2")?.canClassify == true)
    #expect(zones.paceZoneProfileDate == "2026-11-11")
    #expect(zones.paceExposure.first?.distanceMeters == 560)
    #expect(zones.paceBand("Z1")?.slowPaceSecondsPerKm == nil)
    #expect(zones.paceBand("Z6")?.fastPaceSecondsPerKm == nil)
    #expect(zones.paceBand("Z2")?.fastPaceSecondsPerKm == 333.3)
    #expect(RunningFitnessText.zoneName("Z2") == "有氧耐力")
  }

  @Test func localizesManualOverrideValues() {
    #expect(WorkoutOverrideText.eligibility("eligible") == "纳入")
    #expect(WorkoutOverrideText.eligibility("excluded") == "不纳入")
    #expect(WorkoutOverrideText.eligibility("conditional") == "有限纳入")
    #expect(WorkoutOverrideText.eligibility("unknown_future_flag") == "已自定义")

    #expect(WorkoutOverrideText.statisticsParticipation("included") == "计入统计")
    #expect(WorkoutOverrideText.statisticsParticipation("excluded") == "不计入统计")
    #expect(WorkoutOverrideText.statisticsParticipation("partial") == "部分计入")
    #expect(WorkoutOverrideText.statisticsParticipation("future_mode") == "已自定义")

    #expect(WorkoutOverrideText.performanceProtocol(FieldTestProtocol.tt30) == "30 分钟计时跑")
    #expect(WorkoutOverrideText.performanceProtocol(FieldTestProtocol.speed6) == "6 分钟速度测试")
    #expect(WorkoutOverrideText.performanceProtocol("rai.controlled25/1") == "25 分钟阈值稳定跑")
    #expect(WorkoutOverrideText.performanceProtocol("race") == "比赛")
    #expect(WorkoutOverrideText.performanceProtocol("rai.future/9") == "已标注测试")

    #expect(WorkoutOverrideText.conditionTag("hot") == "高温")
    #expect(WorkoutOverrideText.conditionTag("逆风") == "逆风")
  }
}

struct WorkoutPaceAnalysisContractTests {
  @Test func decodesReviewWithoutPersonalReference() throws {
    let summary = #"{"zoneProfileID":"","stimulusType":"unknown","secondaryStimulusTypes":[],"heartRateCoverage":0,"paceCoverage":0,"heartRateExposure":[],"paceExposure":[],"stimulusScores":[],"explanationCodes":[],"paceZoneStatus":"speed_unavailable"}"#
    let json = "{\"schemaVersion\":\"rai.workout_pace_analysis/1\",\"policyVersion\":\"pace-zones/3\",\"defaultView\":\"summary\",\"reference\":null,\"personal\":\(summary),\"absolute\":\(summary)}"
    let review = try JSONDecoder().decode(WorkoutPaceAnalysis.self, from: Data(json.utf8))
    #expect(review.reference == nil)
    #expect(review.absolute.paceExposure.isEmpty)
    #expect(review.defaultView == "summary")
  }
}

struct MapCoordinateTests {
  @Test func shiftsMainlandChinaToGCJ02() {
    // Representative mainland cities (synthetic reference points).
    let guangzhou = MapCoordinate.forMapDisplay(latitude: 23.1291, longitude: 113.2644)
    #expect(abs((guangzhou.latitude - 23.1291) - (-0.00265)) < 0.0005)
    #expect(abs((guangzhou.longitude - 113.2644) - 0.00535) < 0.0005)

    for (lat, lon) in [
      (39.9042, 116.4074), // Beijing
      (31.2304, 121.4737), // Shanghai
      (22.5431, 114.0579), // Shenzhen Futian
      (22.5480, 114.1150), // Shenzhen Luohu
      (22.2710, 113.5767), // Zhuhai
      (24.4798, 118.0894), // Xiamen
      (18.2528, 109.5120), // Sanya
      (45.8038, 126.5350), // Harbin
      (43.8256, 87.6168),  // Urumqi
      (29.6500, 91.1000),  // Lhasa
      (22.0000, 100.8000), // Xishuangbanna
    ] {
      let shifted = MapCoordinate.forMapDisplay(latitude: lat, longitude: lon)
      #expect(MapCoordinate.isInMainlandChina(latitude: lat, longitude: lon))
      #expect(shifted.latitude != lat || shifted.longitude != lon)
    }
  }

  @Test func leavesHongKongMacauTaiwanAndAbroadUnchanged() {
    for (lat, lon) in [
      (22.2819, 114.1583),  // Hong Kong Central
      (22.3814, 114.1877),  // Hong Kong Sha Tin
      (22.3080, 113.9185),  // Hong Kong Airport
      (22.1976, 113.5408),  // Macau
      (25.0330, 121.5654),  // Taipei
      (22.6273, 120.3014),  // Kaohsiung
      (37.5665, 126.9780),  // Seoul
      (35.6762, 139.6503),  // Tokyo
      (21.0285, 105.8542),  // Hanoi
      (20.8449, 106.6881),  // Haiphong
      (1.3521, 103.8198),   // Singapore
      (37.7749, -122.4194), // San Francisco
      (51.5074, -0.1278),   // London
    ] {
      let unchanged = MapCoordinate.forMapDisplay(latitude: lat, longitude: lon)
      #expect(!MapCoordinate.isInMainlandChina(latitude: lat, longitude: lon))
      #expect(unchanged.latitude == lat && unchanged.longitude == lon)
    }
  }

  /// Border cities on both sides of the HK, Macau, Taiwan-strait and
  /// Yalu/Tumen lines (synthetic reference points, a few hundred metres from
  /// the line where the two sides face each other).
  @Test func borderLandmarksLandOnTheirOwnSide() {
    let mainland: [(String, Double, Double)] = [
      ("Shekou Sea World", 22.4830, 113.9160), ("Chiwan", 22.4660, 113.8820),
      ("Shenzhen Bay Park", 22.5100, 113.9600), ("Futian mangroves", 22.5250, 114.0100),
      ("Huanggang port", 22.5240, 114.0760), ("Luohu port", 22.5330, 114.1130),
      ("Wenjindu", 22.5400, 114.1270), ("Liantang port", 22.5580, 114.1640),
      ("Yantian port", 22.5670, 114.2700), ("Dameisha", 22.5950, 114.3000),
      ("Nan'ao", 22.5350, 114.4800), ("Neilingding", 22.4100, 113.8000),
      ("Gongbei port", 22.2190, 113.5490), ("Wanzai", 22.1980, 113.5270),
      ("Hengqin port", 22.1400, 113.5460), ("Shizimen", 22.1700, 113.5350),
      ("HZMB Zhuhai port", 22.2140, 113.5860),
      ("Nanri Island", 25.2100, 119.4800), ("Pingtan", 25.5000, 119.7900), ("Tangyu", 25.3300, 119.7000),
      ("Dandong", 40.1300, 124.3900), ("Hushan Great Wall", 40.2250, 124.5200),
      ("Ji'an", 41.1250, 126.1800), ("Linjiang", 41.8100, 126.9100),
      ("Changbai", 41.4200, 128.1900), ("Tumen", 42.9650, 129.8400),
      ("Hunchun", 42.8700, 130.3600), ("Fangchuan", 42.4300, 130.6000),
    ]
    for (name, lat, lon) in mainland {
      #expect(MapCoordinate.isInMainlandChina(latitude: lat, longitude: lon), "\(name)")
    }
    let outside: [(String, Double, Double)] = [
      ("Lau Fau Shan", 22.4680, 113.9830), ("Tin Shui Wai", 22.4600, 114.0000),
      ("Mai Po", 22.4900, 114.0400), ("Lok Ma Chau", 22.5110, 114.0700),
      ("Lo Wu", 22.5260, 114.1120), ("Kwu Tung", 22.5000, 114.1000),
      ("Sheung Shui", 22.5000, 114.1300), ("Kat O", 22.5400, 114.3000),
      ("Tung Ping Chau", 22.5450, 114.4300), ("Tai O", 22.2500, 113.8600),
      ("Portas do Cerco", 22.2150, 113.5490), ("Macau Tower", 22.1796, 113.5367),
      ("A-Ma Temple", 22.1860, 113.5310), ("Taipa", 22.1570, 113.5550),
      ("Macau airport", 22.1500, 113.5900), ("Hac Sa", 22.1180, 113.5780),
      ("Penghu", 23.5700, 119.5800), ("Hualien", 23.9800, 121.6100),
      ("Kinmen", 24.4300, 118.3200), ("Lieyu", 24.4300, 118.2400),
      ("Matsu Nangan", 26.1550, 119.9400),
      ("Kanggye", 40.9700, 126.6000), ("Chongjin", 41.7900, 129.7800), ("Rason", 42.2500, 130.3000),
    ]
    for (name, lat, lon) in outside {
      #expect(!MapCoordinate.isInMainlandChina(latitude: lat, longitude: lon), "\(name)")
    }
  }

  @Test func handlesInvalidCoordinatesSafely() {
    #expect(!MapCoordinate.isInMainlandChina(latitude: .nan, longitude: 113.0))
    #expect(!MapCoordinate.isInMainlandChina(latitude: 95.0, longitude: 113.0))
    let p = MapCoordinate.forMapDisplay(latitude: 95.0, longitude: 113.0)
    #expect(p.latitude == 95.0 && p.longitude == 113.0)
  }
}
