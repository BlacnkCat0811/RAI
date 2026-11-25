import Charts
import MapKit
import ProductCore
import SyncCore
import SwiftUI

/// Native training detail. Facts are shown as soon as they are durable; derived
/// values appear only after an analysis publication. The page never renders a
/// placeholder zero as a score.
struct WorkoutDetail: View {
  @Bindable var model: ProductModel
  let workout: ProductWorkout
  @Environment(\.scenePhase) private var scenePhase
  @Environment(\.accessibilityReduceMotion) private var reducedMotion
  @Environment(\.dynamicTypeSize) private var typeSize
  @State private var summaryExpanded = false
  @State private var effortMessage: String?
  @State private var effortBusy = false
  @State private var confirmEffort = false
  @State private var segmentKind: String?
  @State private var segmentStartMinute = 10
  @AppStorage("developerOptions") private var developerOptions = false

  private var detail: WorkoutDetailResponse? {
    guard model.workoutDetail?.workout.workoutID == workout.id else { return nil }
    return model.workoutDetail
  }
  private var series: WorkoutSeriesResponse? {
    guard model.workoutSeries?.workoutID == workout.id else { return nil }
    return model.workoutSeries
  }
  private var freshness: WorkoutFreshness? {
    guard model.workoutFreshness?.workoutID == workout.id else { return nil }
    return model.workoutFreshness
  }
  private var taskKey: String {
    workout.id + "|" + (scenePhase == .active ? "active" : "inactive")
  }

  var body: some View {
    ScrollView {
      if let detail {
        LazyVStack(alignment: .leading, spacing: RAISpacing.cardGap) {
          if let banner = DetailFreshnessBanner.make(detail: detail, freshness: freshness) {
            bannerCard(banner)
          }
          routePanel(detail)
          summaryPanel(detail)
          trainingEffectPanel(detail)
          referencePanel(detail)
          ForEach(WorkoutMetricKind.allCases) { metric in
            VStack(alignment: .leading, spacing: 12) {
              WorkoutSeriesChart(
                metric: metric,
                series: metric.series(series?.series ?? .empty),
                average: metric.average(detail.workout),
                durationSeconds: detail.workout.elapsedS,
                emptyNote: emptyNote(metric)
              )
              if metric == .heartRate, let zones = detail.zoneSummary, !zones.heartRateExposure.isEmpty {
                Divider().overlay(RAIColors.divider)
                WorkoutZoneCard(title: "心率区间", coverage: zones.heartRateCoverage, exposure: zones.heartRateExposure, isHeartRate: true)
              }
              if metric == .pace {
                Divider().overlay(RAIColors.divider)
                if let analysis = detail.paceAnalysis {
                  WorkoutPaceAnalysisCard(analysis: analysis, stale: model.paceAnalysisStaleID == workout.id)
                } else if model.paceAnalysisLoadingID == workout.id {
                  HStack(spacing: 8) { ProgressView(); Text("正在计算个人配速区间…") }
                    .font(.caption).foregroundStyle(RAIColors.secondary)
                    .accessibilityIdentifier("workout.zones.pace.loading")
                } else if let zones = detail.zoneSummary {
                  WorkoutPaceZoneCard(zones: zones)
                } else {
                  Text("配速区间暂不可用，请刷新详情后重试")
                    .font(.caption).foregroundStyle(RAIColors.secondary)
                    .accessibilityIdentifier("workout.zones.pace")
                }
              }
            }
            .padding(RAISpacing.cardPadding)
            .frame(maxWidth: .infinity, alignment: .leading)
            .raiGlass()
            .accessibilityIdentifier("workout.metric.\(metric.rawValue)")
          }
          segmentsOrSplits(detail: detail, series: series)
          if let dynamics = series?.dynamics { dynamicsPanel(dynamics) }
          qualityPanel(detail)
          runFitnessPanel(detail.runFitness, detail: detail)
          effortPanel(detail.runFitness?.single.effortKind)
          if let override = detail.override { overridePanel(override) }
        }.raiPagePadding()
      } else if let error = model.workoutDetailError {
        VStack(spacing: RAISpacing.cardGap) {
          EmptyCard(title: "跑步详情暂不可用", detail: error)
          RAIPrimaryButton(title: "重新加载", icon: "arrow.clockwise") {
            Task { await model.loadWorkoutDetail(workout.id) }
          }
        }.raiPagePadding()
      } else {
        ProgressView("正在读取").padding(.top, 80)
      }
    }
    .navigationTitle("跑步详情")
    .navigationBarTitleDisplayMode(.inline)
    .toolbar(.visible, for: .navigationBar)
    .raiScreen(.workoutDetail)
    .task(id: taskKey) {
      guard scenePhase == .active else { return }
      await model.loadWorkoutDetail(workout.id)
      await pollFreshness()
    }
    .refreshable { await model.loadWorkoutDetail(workout.id) }
    .accessibilityIdentifier("screen.workout.detail")
  }

  /// This run's single-run fitness: score or range, analysed minutes, evidence
  /// type and conditions, compared with the same-policy baseline from before
  /// the run. Never presented as a marathon time this run could achieve.
  @ViewBuilder private func runFitnessPanel(_ fitness: WorkoutRunFitness?, detail: WorkoutDetailResponse) -> some View {
    VStack(alignment: .leading, spacing: 8) {
      CardHeading(title: "单次跑力", icon: "gauge.with.dots.needle.67percent")
      if let fitness {
        let single = fitness.single
        if let hr = single.hrNormalized {
          HStack(alignment: .firstTextBaseline, spacing: 6) {
            Text(num(hr.score, digits: 1)).font(.title2.weight(.bold)).monospacedDigit()
              .foregroundStyle(RAIColors.primary)
              .accessibilityIdentifier("workout.runFitness.score")
            Text("分").foregroundStyle(RAIColors.secondary)
            RAITag(text: RunningFitnessText.singleStatus(single.status), tone: .neutral)
            Spacer()
            if let delta = fitness.deltaToReference {
              Text((delta >= 0 ? "+" : "") + num(delta, digits: 1) + " 较训练前基准").font(.caption).monospacedDigit()
                .foregroundStyle(RAIColors.secondary)
            }
          }
          DisclosureGroup("计算依据") {
            VStack(alignment: .leading, spacing: 4) {
              LabeledContent("可能范围", value: "\(num(hr.scoreSensitivityRange.low, digits: 1))–\(num(hr.scoreSensitivityRange.high, digits: 1)) 分")
              LabeledContent("用于计算", value: "\(Int((hr.netSupportedSeconds / 60).rounded())) 分钟")
              if hr.gradeMode != "adjusted" {
                Text(hr.gradeMode == "indoor" ? "跑步机：速度没有路线核对，只作有限参考" : "坡度未知：按未校正配速估计")
              }
              if hr.conditionWeight < 1 { Text("天气条件不同，这次跑步在长期跑力里降权") }
            }.font(.caption.monospacedDigit()).padding(.top, 4)
          }.font(.caption).tint(RAIColors.graphite)
        }
        if let race = single.raceEquivalent {
          Text("\(RunningFitnessText.effortName(race.kind))成绩折算 \(num(race.score, digits: 1)) 分 · \(RunningFitnessText.raceTime(race.elapsedSeconds))")
            .font(.subheadline).foregroundStyle(RAIColors.primary)
        }
        if single.hrNormalized == nil && single.raceEquivalent == nil {
          Text("这次跑步没有单次跑力：" + RunningFitnessText.singleReason(single.reasonCodes))
            .font(.caption).foregroundStyle(RAIColors.secondary)
        }
        if let retention = single.retention {
          Text("长跑后段效率保持 \(num(retention.retention * 100, digits: 1))%").font(.caption2).foregroundStyle(RAIColors.secondary)
        }
        if let suggestion = detail.hrMaxHint {
          // The server compares the peak with the reference used for this run,
          // which may be lower than today's setting; the hint drops a peak
          // that rounds to that value or cannot be saved (>= 220 bpm).
          let used = detail.heartRateReference?.maxHR.value.map { "（\(Int($0.rounded())) bpm）" } ?? ""
          let start = detail.workout.startDate
          let recent = Date().timeIntervalSince(start) <= 365 * 86_400
          Text("这次跑步持续 15 秒以上心率达到 \(Int(suggestion.rounded())) bpm，高于这次计算使用的最大心率\(used)。"
            + (recent ? "可在心率设置中确认是否更新。" : "超过一年的记录不作为最大心率建议。"))
            .font(.caption2).foregroundStyle(RAIColors.graphite)
          if recent {
            NavigationLink("查看心率建议") {
              HeartRateSettingsView(model: model, entry: HRSuggestionEntry(value: suggestion, workoutID: detail.workout.workoutID, startedAt: start))
            }
            .buttonStyle(RAISecondaryButtonStyle())
            .accessibilityIdentifier("workout.hr-suggestions")
          }
        }
      } else {
        Text("这次跑步没有跑力结果。").font(.caption).foregroundStyle(RAIColors.secondary)
      }
    }.padding(RAISpacing.cardPadding).frame(maxWidth: .infinity, alignment: .leading).raiGlass()
      .accessibilityIdentifier("workout.runFitness")
  }

  /// Labels this run as a race or a structured test. Labels change only the
  /// model input; HealthKit data is never modified. Everyday runs need none.
  private func effortPanel(_ current: String?) -> some View {
    VStack(alignment: .leading, spacing: 8) {
      CardHeading(title: "这是比赛或测试吗？", icon: "flame")
      Text("比赛和全力测试会校准速度、阈值和长距离能力；日常训练不用标记。")
        .font(.caption).foregroundStyle(RAIColors.secondary)
      if let current {
        Text("当前标注：" + RunningFitnessText.effortName(current)).font(.caption)
          .foregroundStyle(RAIColors.primary)
      }
      if let effortMessage {
        Text(effortMessage).font(.caption).foregroundStyle(RAIColors.secondary)
          .accessibilityIdentifier("workout.effort.message")
      }
      Button(effortBusy ? "正在提交…" : "标记为比赛或测试") { confirmEffort = true }
        .buttonStyle(RAISecondaryButtonStyle())
        .disabled(effortBusy)
        .accessibilityIdentifier("workout.effort.mark")
      DisclosureGroup("其他标注") {
        Button(effortMenuName("controlled_threshold")) {
          segmentStartMinute = min(10, maxSegmentStart("controlled_threshold"))
          segmentKind = "controlled_threshold"
        }.buttonStyle(RAISecondaryButtonStyle()).disabled(effortBusy)
        Text("受控稳定跑不当作全力成绩，不校准能力参数。")
          .font(.caption).foregroundStyle(RAIColors.secondary)
      }.font(.subheadline).tint(RAIColors.graphite).accessibilityIdentifier("workout.effort.other")
    }.padding(RAISpacing.cardPadding).frame(maxWidth: .infinity, alignment: .leading).raiGlass()
      .confirmationDialog("这次跑步是？", isPresented: $confirmEffort, titleVisibility: .visible) {
        Button(RunningFitnessText.effortName("race")) { submitEffort("race") }
        // Tests count only through their main segment, so warm-up and
        // cool-down never enter the calibration.
        ForEach(["maximal_time_trial", "speed_test"], id: \.self) { kind in
          Button(effortMenuName(kind)) {
            segmentStartMinute = min(10, maxSegmentStart(kind))
            segmentKind = kind
            if kind == "speed_test" {
              // The server suggests the start the model would count.
              Task {
                if case .success(let s) = await model.fieldTestSuggestion(workout.id, protocol: FieldTestProtocol.speed6), s.fits, segmentKind == kind {
                  segmentStartMinute = min(Int(s.segment.startOffsetSeconds / 60), maxSegmentStart(kind))
                }
              }
            }
          }
        }
        Button(RunningFitnessText.effortName("sprint_test")) { submitEffort("sprint_test") }
      }
      .sheet(item: Binding(get: { segmentKind.map(EffortSegmentChoice.init) }, set: { segmentKind = $0?.kind })) { choice in
        if choice.kind == "maximal_time_trial" {
          NavigationStack {
            FieldTestConfirmView(model: model, workoutID: workout.id, protocolID: FieldTestProtocol.tt30)
          }.raiSheet()
        } else {
          segmentSheet(choice.kind).raiSheet()
        }
      }
  }

  private struct EffortSegmentChoice: Identifiable {
    let kind: String
    var id: String { kind }
  }

  private func segmentSeconds(_ kind: String) -> Int {
    switch kind {
    case "speed_test": 360
    default: 1500
    }
  }

  private func effortMenuName(_ kind: String) -> String {
    switch kind {
    case "speed_test": "6 分钟速度测试…"
    case "controlled_threshold": RunningFitnessText.effortName(kind) + "（不计成绩）…"
    default: RunningFitnessText.effortName(kind) + "…"
    }
  }

  private func segmentProtocol(_ kind: String) -> String {
    switch kind {
    case "speed_test": FieldTestProtocol.speed6
    default: "rai.controlled25/1"
    }
  }

  /// Segment offsets count from the start, so the detail's elapsed time is the
  /// bound. List items carry `durationS` (pauses excluded) but no `endUs`.
  private var workoutSeconds: Int {
    let seconds = detail?.workout.elapsedS ?? workout.raw.number("durationS") ?? 0
    return seconds.isFinite && seconds > 0 ? Int(seconds) : 0
  }

  private func maxSegmentStart(_ kind: String) -> Int {
    max(0, (workoutSeconds - segmentSeconds(kind)) / 60)
  }

  private func segmentSheet(_ kind: String) -> some View {
    let minutes = segmentSeconds(kind) / 60
    let fits = workoutSeconds >= segmentSeconds(kind)
    return NavigationStack {
      Form {
        Section {
          Text(kind == "speed_test"
              ? "热身后全力、均匀地跑 6 分钟。以主段内最快的连续 6 分钟计速度能力（v6、Z5）。"
              : "热身后按体感（吃力但可持续）均匀跑 25 分钟，不追配速。它只提供稳定心率，不当作全力成绩。")
            .font(.callout)
        }.raiFormRow()
        Section("主段") {
          if fits {
            Stepper("从第 \(segmentStartMinute) 分钟开始", value: $segmentStartMinute, in: 0...maxSegmentStart(kind))
            Text("主段：第 \(segmentStartMinute)–\(segmentStartMinute + minutes) 分钟").foregroundStyle(RAIColors.secondary)
          } else {
            Text("这次记录不足 \(minutes) 分钟，无法标记为\(RunningFitnessText.effortName(kind))。").foregroundStyle(RAIColors.secondary)
          }
        }.raiFormRow()
      }
      .scrollContentBackground(.hidden)
      .listRowSeparatorTint(RAIColors.divider)
      .raiScreen()
      .navigationTitle(kind == "speed_test" ? "6 分钟速度测试" : RunningFitnessText.effortName(kind))
      .navigationBarTitleDisplayMode(.inline)
      .toolbar {
        ToolbarItem(placement: .cancellationAction) { Button("关闭") { segmentKind = nil } }
        ToolbarItem(placement: .confirmationAction) {
          Button("确认") {
            let start = segmentStartMinute * 60
            segmentKind = nil
            submitEffort(kind, segment: ["startOffsetSeconds": .int(Int64(start)), "durationSeconds": .int(Int64(segmentSeconds(kind))),
              "protocol": .string(segmentProtocol(kind))])
          }.disabled(!fits)
        }
      }
    }.presentationDetents([.medium])
  }

  private func submitEffort(_ kind: String, segment: [String: JSON]? = nil) {
    effortBusy = true
    Task {
      var payload: [String: JSON] = ["workoutID": .string(workout.id.lowercased()), "mode": .string(kind), "userConfirmed": .bool(true)]
      if let segment { payload["segment"] = .object(segment) }
      let failure = await model.submitModelInput(kind: "workout_effort", payload: payload, effectiveFrom: Date())
      effortMessage = failure ?? "已标记为\(RunningFitnessText.effortName(kind))，跑力更新后生效。"
      effortBusy = false
    }
  }

  private func pollFreshness() async {
    guard freshness?.completeness != "complete", freshness?.analysisState != "outside_analysis_window" else { return }
    if freshness?.analysisState == "published",
       (freshness?.series ?? []).allSatisfy({ $0.state != "not_seen_yet" }) {
      return
    }
    for delay in [2, 5, 10, 15] {
      try? await Task.sleep(for: .seconds(delay))
      guard !Task.isCancelled, scenePhase == .active else { return }
      _ = await model.pollWorkoutFreshness(workout.id)
      if freshness?.completeness == "complete" { return }
    }
  }

  private func emptyNote(_ metric: WorkoutMetricKind) -> String {
    let key = metric.rawValue
    if freshness?.seriesState(key) == "not_seen_yet" {
      return "\(metric.title)数据还没有同步过来。"
    }
    return "这次跑步没有\(metric.title)数据"
  }

  private func bannerCard(_ banner: DetailFreshnessBanner.Banner) -> some View {
    HStack(alignment: .top, spacing: 10) {
      Image(systemName: banner.icon).font(.subheadline.weight(.semibold))
        .foregroundStyle(banner.emphasized ? RAIColors.primary : RAIColors.graphite)
        .accessibilityHidden(true)
      VStack(alignment: .leading, spacing: 4) {
        Text(banner.title).font(.subheadline.weight(.semibold)).foregroundStyle(RAIColors.primary)
        Text(banner.detail).font(.caption).foregroundStyle(RAIColors.secondary).fixedSize(horizontal: false, vertical: true)
      }
      Spacer(minLength: 0)
    }.padding(RAISpacing.cardPadding).frame(maxWidth: .infinity, alignment: .leading).raiGlass()
      .accessibilityIdentifier("workout.freshnessStatus")
  }

  @ViewBuilder private func routePanel(_ detail: WorkoutDetailResponse) -> some View {
    if detail.route.points.count > 1 {
      WorkoutRouteMap(route: detail.route)
        .accessibilityIdentifier("workout.route")
        .padding(RAISpacing.cardPadding)
        .frame(maxWidth: .infinity, alignment: .leading)
        .raiGlass()
    } else {
      Label(detail.workout.indoor == true ? "室内跑步，没有路线" : "这次跑步没有路线", systemImage: "map")
        .font(.footnote).foregroundStyle(RAIColors.secondary)
        .frame(maxWidth: .infinity, minHeight: 56)
        .raiInnerSurface(radius: RAIRadius.inner)
        .padding(RAISpacing.cardPadding)
        .frame(maxWidth: .infinity, alignment: .leading)
        .raiGlass()
        .accessibilityIdentifier("workout.route.empty")
    }
  }

  private func summaryPanel(_ detail: WorkoutDetailResponse) -> some View {
    let w = detail.workout
    return VStack(alignment: .leading, spacing: 10) {
      Button {
        withAnimation(reducedMotion ? nil : .easeInOut(duration: 0.2)) { summaryExpanded.toggle() }
      } label: {
        HStack(spacing: 8) {
          CardHeading(title: "概览", icon: "figure.run")
          Spacer(minLength: 8)
          Text(sessionName(w.sessionType)).font(.caption).foregroundStyle(RAIColors.secondary)
          if w.indoor == true { badge("室内") }
          HStack(spacing: 4) {
            Text(summaryExpanded ? "收起" : "更多")
            Image(systemName: summaryExpanded ? "chevron.up" : "chevron.down")
              .accessibilityHidden(true)
          }
          .font(.caption.weight(.semibold))
          .foregroundStyle(RAIColors.graphite)
        }
        .frame(maxWidth: .infinity, minHeight: 44, alignment: .leading)
        .contentShape(Rectangle())
      }
      .buttonStyle(.plain)
      .accessibilityValue(summaryExpanded ? "已展开" : "已收起")
      .accessibilityHint(summaryExpanded ? "轻点收起更多指标" : "轻点展开更多指标")
      .accessibilityIdentifier("workout.summary.toggle")
      Text(w.startDate.formatted(date: .abbreviated, time: .shortened))
        .font(.caption.monospacedDigit()).foregroundStyle(RAIColors.secondary)
      HStack(spacing: 22) {
        VStack(alignment: .leading, spacing: 5) {
          Text(ProductFormat.decimal(w.distanceKM, digits: 2))
            .font(RAITypography.pageTitle).monospacedDigit()
            .foregroundStyle(RAIColors.primary)
          Text("距离（公里）").font(.caption).foregroundStyle(RAIColors.secondary)
        }
        VStack(alignment: .leading, spacing: 5) {
          Text(ProductFormat.duration(w.durationS))
            .font(.system(.title2, design: .rounded, weight: .bold)).monospacedDigit()
            .foregroundStyle(RAIColors.primary)
          Text("运动时间").font(.caption).foregroundStyle(RAIColors.secondary)
        }
        Spacer(minLength: 0)
      }
      environmentRow(detail.environment)
      LazyVGrid(columns: [GridItem(.adaptive(minimum: 96), alignment: .leading)], alignment: .leading, spacing: 14) {
        summaryMetric("平均配速", paceValue(detail.summary.averagePaceSPerKm))
        summaryMetric("坡度修正配速", paceValue(detail.summary.gradeAdjustedPaceSPerKm))
        summaryMetric("平均心率", value(w.averageHeartRateBpm, digits: 0, unit: "bpm"))
        summaryMetric("累计上升", value(detail.summary.elevationGainM, digits: 0, unit: "m"))
        summaryMetric("能量消耗", value(w.activeEnergyKcal, digits: 0, unit: "kcal"))
        summaryMetric("训练负荷", num(detail.trainingLoad?.load, digits: 0))
      }
      if detail.summary.totalSplits > 0, detail.summary.coveredSplits < detail.summary.totalSplits {
        Text(detail.summary.coveredSplits > 0
             ? "坡度修正配速仅覆盖 \(detail.summary.coveredSplits)/\(detail.summary.totalSplits) 段"
             : "没有坡度数据，无法计算坡度修正配速")
          .font(.caption2).foregroundStyle(RAIColors.secondary)
      }
      if let total = detail.environment?.correction?.total, detail.environment?.status == "applied" {
        Text("已按天气修正 \(num(total * 100, digits: 1))%").font(.caption2.monospacedDigit()).foregroundStyle(RAIColors.secondary)
      }
      if summaryExpanded {
        Divider().overlay(RAIColors.divider)
        Text("更多指标").font(.subheadline.weight(.medium)).foregroundStyle(RAIColors.primary)
        LazyVGrid(columns: [GridItem(.adaptive(minimum: 96), alignment: .leading)], alignment: .leading, spacing: 14) {
          summaryMetric("经过时间", ProductFormat.duration(w.elapsedS))
          summaryMetric("平均步频", value(w.averageCadenceSpm, digits: 0, unit: "spm"))
          summaryMetric("平均功率", value(w.averagePowerW, digits: 0, unit: "W"))
          summaryMetric("平均步幅", value(w.averageStrideLengthM, digits: 2, unit: "m"))
          summaryMetric("垂直振幅", value(w.averageVerticalOscillationCm, digits: 1, unit: "cm"))
          summaryMetric("触地时间", value(w.averageGroundContactTimeMs, digits: 0, unit: "ms"))
        }.accessibilityIdentifier("workout.summary.metrics")
        if let adjusted = detail.environment?.adjusted {
          summaryMetric("环境等效用时", ProductFormat.duration(adjusted.durationS)).accessibilityIdentifier("workout.summary.adjustedDuration")
        }
        if let load = detail.trainingLoad {
          summaryMetric("训练强度", num(load.intensity, digits: 1))
          Text("主要刺激：\(stimulusName(load.stimulusType))").font(.caption).foregroundStyle(RAIColors.secondary)
        }
        DisclosureGroup("计算依据") {
        VStack(alignment: .leading, spacing: 6) {
        summaryMetric("数据质量", num(w.qualityScore, digits: 2))
        if let load = detail.trainingLoad {
          Text("负荷可信度 \(percent(load.confidence)) · \(loadSourceName(load.source))").font(.caption2).foregroundStyle(RAIColors.secondary)
        }
        if let env = detail.environment, env.status != "pending" { environmentSummary(env) }
        if let focus = detail.loadFocus {
          Text("负荷构成：低强度有氧 \(num(focus.buckets.lowAerobicAU, digits: 0)) · 高强度有氧 \(num(focus.buckets.highAerobicAU, digits: 0)) · 无氧 \(num(focus.buckets.anaerobicProxyAU, digits: 0)) · 未分类 \(num(focus.buckets.unclassifiedAU, digits: 0))")
            .font(.caption2).foregroundStyle(RAIColors.secondary)
        }
        if !detail.zoneCoverageSummaries.isEmpty {
          VStack(alignment: .leading, spacing: 2) {
            Text("区间覆盖")
            ForEach(detail.zoneCoverageSummaries, id: \.label) { row in
              Text("\(row.label)：\(row.coverage.map { percent($0) } ?? "暂不可用")")
            }
          }.font(.caption).foregroundStyle(RAIColors.secondary)
            .accessibilityIdentifier("workout.summary.zoneCoverage")
        }
        if let q = detail.modelQualification {
          VStack(alignment: .leading, spacing: 2) {
            Text(WorkoutQualificationText.trainingLoad(q.trainingLoad))
          }.font(.caption2).foregroundStyle(RAIColors.secondary).fixedSize(horizontal: false, vertical: true)
            .accessibilityIdentifier("workout.summary.modelQualification")
        }
        }.padding(.top, 4)
        }.font(.caption).tint(RAIColors.graphite)
      }
    }.padding(RAISpacing.cardPadding).frame(maxWidth: .infinity, alignment: .leading)
      .raiGlass(.prominent)
      .accessibilityElement(children: .contain)
      .accessibilityIdentifier("workout.summary")
  }

  @ViewBuilder private func environmentRow(_ env: WorkoutEnvironment?) -> some View {
    // Indoor runs and old records carry no weather: an all-empty row is noise.
    if env?.weatherCondition != nil || env?.temperatureC != nil || env?.humidityPercent != nil {
      weatherRow(env)
    }
  }
  private func weatherRow(_ env: WorkoutEnvironment?) -> some View {
    RAIFlowLayout(spacing: 12, lineSpacing: 4) {
      Label("天气 \(weatherName(env?.weatherCondition))", systemImage: "cloud.sun")
      Label("温度 \(value(env?.temperatureC, digits: 1, unit: "°C"))", systemImage: "thermometer.medium")
      Label("湿度 \(value(env?.humidityPercent, digits: 0, unit: "%"))", systemImage: "humidity")
    }.font(.caption.monospacedDigit()).foregroundStyle(RAIColors.secondary)
      .accessibilityIdentifier("workout.summary.weather")
  }

  @ViewBuilder private func environmentSummary(_ env: WorkoutEnvironment) -> some View {
    VStack(alignment: .leading, spacing: 4) {
      HStack {
        Text("环境修正").font(.caption).foregroundStyle(RAIColors.secondary)
        Spacer(minLength: 8)
        Text(environmentStatus(env.status)).font(.caption.weight(.medium))
          .foregroundStyle(env.status == "applied" ? RAIColors.primary : RAIColors.secondary)
      }
      if let total = env.correction?.total {
        Text("修正量 \(num(total * 100, digits: 1))%").font(.caption2.monospacedDigit()).foregroundStyle(RAIColors.secondary)
      }
      if !env.reasonCodes.isEmpty {
        Text(env.reasonCodes.map(environmentReason).joined(separator: " · "))
          .font(.caption2).foregroundStyle(RAIColors.secondary).fixedSize(horizontal: false, vertical: true)
      }
    }
    .accessibilityIdentifier("workout.summary.environment")
  }

  /// Heart-rate values and their sources used to analyse this run.
  @ViewBuilder private func referencePanel(_ detail: WorkoutDetailResponse) -> some View {
    if let reference = detail.heartRateReference {
      VStack(alignment: .leading, spacing: 8) {
        CardHeading(title: "本次心率参考", icon: "heart")
        ForEach([("最大心率", reference.maxHR), ("静息心率", reference.restingHR)], id: \.0) { title, component in
          HStack {
            Text(title).font(.subheadline).foregroundStyle(RAIColors.primary)
            Spacer()
            Text(component.value.map { "\(Int($0.rounded())) bpm" } ?? "—").font(.subheadline.monospacedDigit())
              .foregroundStyle(RAIColors.primary)
            Text(HeartRateReferenceText.source(component.source) + (component.status == "estimated" ? " · 估计" : ""))
              .font(.caption).foregroundStyle(RAIColors.secondary)
          }
        }
        DisclosureGroup("依据") {
          VStack(alignment: .leading, spacing: 4) {
            ForEach([("最大心率", reference.maxHR), ("静息心率", reference.restingHR)], id: \.0) { title, component in
              if let raw = component.effectiveFrom { Text(title + "适用起始：" + String(raw.prefix(10))) }
              if let raw = component.measuredAt { Text(title + "测量日期：" + String(raw.prefix(10))) }
              if let n = component.sampleDays, n > 0 { Text(title + "有效观测 \(n) 天") }
              ForEach(Array(Set((component.reasonCodes ?? []).compactMap(HeartRateReferenceText.reason))).sorted(), id: \.self) { Text($0) }
            }
          }.font(.caption).foregroundStyle(RAIColors.secondary).padding(.top, 4)
        }.font(.caption).tint(RAIColors.graphite)
        if reference.maxHR.status == "unavailable" || reference.restingHR.status == "unavailable" {
          Text("分析完成，缺少可用心率参考。").font(.footnote).foregroundStyle(RAIColors.secondary)
          NavigationLink("检查心率设置") { HeartRateSettingsView(model: model) }
            .buttonStyle(RAISecondaryButtonStyle())
        }
      }.padding(RAISpacing.cardPadding).frame(maxWidth: .infinity, alignment: .leading).raiGlass().accessibilityIdentifier("workout.heartRateReference")
    }
  }

  @ViewBuilder private func trainingEffectPanel(_ detail: WorkoutDetailResponse) -> some View {
    VStack(alignment: .leading, spacing: 12) {
      CardHeading(title: "训练效果", icon: "flame")
      if let effect = detail.trainingEffect {
        HStack(spacing: 12) {
          TrainingEffectGauge(title: "有氧", score: effect.aerobic)
            .accessibilityIdentifier("workout.trainingEffect.aerobic")
          TrainingEffectGauge(title: "无氧", score: effect.anaerobic)
            .accessibilityIdentifier("workout.trainingEffect.anaerobic")
        }
        if [effect.aerobic, effect.anaerobic].contains(where: { $0.map(TrainingEffectText.isOverreaching) ?? false }) {
          Label("刺激过量，注意恢复", systemImage: "exclamationmark.triangle")
            .font(.caption.weight(.semibold)).foregroundStyle(RAIColors.primary)
        }
        let notes = trainingEffectNotes(effect)
        ForEach(notes, id: \.self) { note in
          Text(note).font(.caption).foregroundStyle(RAIColors.secondary).fixedSize(horizontal: false, vertical: true)
        }
        if ([effect.aerobic, effect.anaerobic].compactMap { $0?.reasonCodes }.joined()).contains("hr_reference_missing") {
          NavigationLink {
            HeartRateSettingsView(model: model)
          } label: {
            Label("填写最大心率", systemImage: "heart")
          }.buttonStyle(RAISecondaryButtonStyle())
            .accessibilityIdentifier("workout.trainingEffect.hrSettings")
        }
        DisclosureGroup("计算依据") {
          VStack(alignment: .leading, spacing: 4) {
            LabeledContent("EPOC 峰值（代理值）", value: value(effect.epocPeak, digits: 0, unit: "ml/kg"))
            LabeledContent("训练等级", value: num(effect.trainingLevel, digits: 1) + " · " + TrainingEffectText.levelStatus(effect.trainingLevelStatus))
            LabeledContent("高强度段", value: "\(effect.bouts ?? 0) 段 · " + ProductFormat.duration(effect.highIntensitySeconds))
          }.font(.caption.monospacedDigit()).padding(.top, 4)
        }.font(.caption).tint(RAIColors.graphite)
      } else {
        Text("分析完成后显示训练效果。")
          .font(.footnote).foregroundStyle(RAIColors.secondary)
      }
    }.padding(RAISpacing.cardPadding).frame(maxWidth: .infinity, alignment: .leading).raiGlass()
      .accessibilityElement(children: .contain)
      .accessibilityIdentifier("workout.trainingEffect")
  }

  private func trainingEffectNotes(_ effect: WorkoutTrainingEffect) -> [String] {
    var seen = Set<String>()
    return [effect.aerobic, effect.anaerobic].compactMap { $0 }.flatMap(TrainingEffectText.reasons).filter { seen.insert($0).inserted }
  }

  @ViewBuilder private func segmentsOrSplits(detail: WorkoutDetailResponse, series: WorkoutSeriesResponse?) -> some View {
    if let series, !series.segments.isEmpty {
      VStack(alignment: .leading, spacing: 12) {
        HStack {
          CardHeading(title: segmentHeading(series), icon: "list.number")
          Spacer(); Text("\(series.segments.count) 段").font(.caption).foregroundStyle(RAIColors.secondary)
        }
        ForEach(series.segments) { segment in
          VStack(alignment: .leading, spacing: 8) {
            HStack(alignment: .firstTextBaseline, spacing: 10) {
              Text(String(format: "%02d", segment.index)).font(.caption.monospacedDigit().weight(.semibold)).foregroundStyle(segmentTint(segment.purpose))
              Text(segment.label).font(.headline).foregroundStyle(RAIColors.primary)
              Spacer(minLength: 0)
              Text(ProductFormat.duration(segment.durationSeconds)).font(.caption.monospacedDigit()).foregroundStyle(RAIColors.secondary)
            }
            if let alert = segmentAlert(segment) { Text(alert).font(.caption).foregroundStyle(segmentTint(segment.purpose)) }
            LazyVGrid(columns: [GridItem(.flexible(), alignment: .leading), GridItem(.flexible(), alignment: .leading)], alignment: .leading, spacing: 8) {
              segmentMetric("实际距离", segment.distanceMeters > 0 ? ProductFormat.decimal(segment.distanceMeters / 1000, digits: 2) + " 公里" : "--")
              segmentMetric("平均配速", paceValue(segment.averagePaceSPerKm))
              segmentMetric("平均心率", value(segment.averageHeartRateBpm, digits: 0, unit: "bpm"))
              segmentMetric("平均步频", value(segment.averageCadenceSpm, digits: 0, unit: "spm"))
            }
          }.padding(14).frame(maxWidth: .infinity, alignment: .leading)
            .raiInnerSurface(radius: RAIRadius.inner)
        }
        if let plan = series.segmentPlan {
          DisclosureGroup("分段来源") {
            Text("按 \(plan.localDate) 的训练计划（\(sessionName(plan.kind))）分段 · 匹配度 \(percent(plan.explainedFraction))")
              .font(.caption).foregroundStyle(RAIColors.secondary)
            if !series.segmentNote.isEmpty { Text(series.segmentNote).font(.caption).foregroundStyle(RAIColors.secondary) }
          }.font(.caption).tint(RAIColors.graphite)
        } else if !series.segmentNote.isEmpty {
          Text(series.segmentNote).font(.caption).foregroundStyle(RAIColors.secondary)
        }
      }.padding(RAISpacing.cardPadding).frame(maxWidth: .infinity, alignment: .leading).raiGlass().accessibilityIdentifier("workout.segments")
    } else {
      splitPanel(series)
    }
  }

  private func segmentHeading(_ series: WorkoutSeriesResponse) -> String {
    if series.segmentPlan != nil { return "按计划分段" }
    return series.hasMeasuredWorkoutSteps ? "手表训练分段" : "手表分段"
  }

  private func splitPanel(_ series: WorkoutSeriesResponse?) -> some View {
    let splits = series?.splits ?? []
    let maxPace = max(splits.map(\.averagePaceSPerKm).max() ?? 1, 1)
    return VStack(alignment: .leading, spacing: 4) {
      HStack {
        CardHeading(title: "每公里", icon: "flag.checkered")
        Spacer(); Text("\(splits.count) 段").font(.caption).foregroundStyle(RAIColors.secondary)
      }
      if let note = series?.segmentNote, !note.isEmpty {
        Text(note).font(.caption).foregroundStyle(RAIColors.secondary).fixedSize(horizontal: false, vertical: true)
      }
      if splits.isEmpty {
        Text("暂无分段：需要完整的配速和距离数据。")
          .font(.footnote).foregroundStyle(RAIColors.secondary).fixedSize(horizontal: false, vertical: true)
      } else {
        ForEach(splits) { split in
          let labelText = split.distanceM < 999.5 ? "尾段" : "\(split.index) km"
          let fraction = min(1, max(0, split.averagePaceSPerKm / maxPace))
          VStack(alignment: .leading, spacing: 4) {
            if typeSize.isAccessibilitySize {
              RAIFlowLayout(spacing: 10, lineSpacing: 2) {
                Text(labelText).font(.subheadline.weight(.semibold)).foregroundStyle(RAIColors.primary)
                Text(paceValue(split.averagePaceSPerKm)).font(.caption.weight(.bold).monospacedDigit())
                  .foregroundStyle(RAIColors.primary)
                Text(value(split.averageHeartRateBpm, digits: 0, unit: "bpm")).font(.caption.monospacedDigit())
                  .foregroundStyle(RAIColors.secondary)
              }
              GeometryReader { g in
                Capsule().fill(RAIChartStyle.track).frame(height: 6).overlay(alignment: .leading) {
                  Capsule().fill(RAIChartStyle.accentBarGradient)
                    .frame(width: min(g.size.width, max(4, g.size.width * fraction)), height: 6)
                }
              }.frame(height: 6).accessibilityHidden(true)
            } else {
              HStack(spacing: 8) {
                Text(labelText).font(.subheadline.weight(.semibold))
                  .foregroundStyle(RAIColors.primary).lineLimit(1).minimumScaleFactor(0.8)
                  .frame(minWidth: 46, alignment: .leading)
                GeometryReader { g in
                  Capsule().fill(RAIChartStyle.track).frame(height: 6).overlay(alignment: .leading) {
                    Capsule().fill(RAIChartStyle.accentBarGradient)
                      .frame(width: min(g.size.width, max(4, g.size.width * fraction)), height: 6)
                  }
                }.frame(height: 6).accessibilityHidden(true)
                Text(paceValue(split.averagePaceSPerKm)).font(.caption.weight(.bold).monospacedDigit())
                  .lineLimit(1).foregroundStyle(RAIColors.primary)
                Text(value(split.averageHeartRateBpm, digits: 0, unit: "bpm")).font(.caption.monospacedDigit())
                  .lineLimit(1).foregroundStyle(RAIColors.secondary)
              }
            }
            if let grade = split.grade?.gradePercent {
              Text("坡度 \(num(grade, digits: 1))%").font(.caption2.monospacedDigit()).foregroundStyle(RAIColors.secondary)
            }
          }.padding(.vertical, 7).overlay(alignment: .bottom) { Rectangle().fill(RAIColors.divider).frame(height: 1) }
        }
      }
    }.padding(RAISpacing.cardPadding).frame(maxWidth: .infinity, alignment: .leading).raiGlass().accessibilityIdentifier("workout.splits")
  }

  private func dynamicsPanel(_ dynamics: RunningDynamics) -> some View {
    VStack(alignment: .leading, spacing: 10) {
      HStack {
        CardHeading(title: "跑姿", icon: "waveform.path")
        Spacer()
      }
      Text("对比前后半程在相同配速下的跑姿变化，数据来自手表估计。")
        .font(.caption).foregroundStyle(RAIColors.secondary).fixedSize(horizontal: false, vertical: true)
      if !dynamics.analysable {
        Text(dynamics.note.isEmpty ? "这次跑步没有跑姿数据" : dynamics.note)
          .font(.footnote).foregroundStyle(RAIColors.secondary)
      } else {
        LazyVGrid(columns: [GridItem(.flexible(), alignment: .leading), GridItem(.flexible(), alignment: .leading)], alignment: .leading, spacing: 12) {
          ForEach(dynamics.metrics) { metric in
            VStack(alignment: .leading, spacing: 2) {
              Text(metric.label).font(.caption).foregroundStyle(RAIColors.secondary)
              Text(dynamicsAverage(metric)).font(.subheadline.weight(.semibold)).monospacedDigit()
                .foregroundStyle(RAIColors.primary)
              Text(dynamicsDrift(metric)).font(.caption2).foregroundStyle(RAIColors.secondary)
              Text("覆盖 \(percent(metric.coverage))").font(.caption2).foregroundStyle(RAIColors.secondary)
              if !metric.reasonCodes.isEmpty {
                Text(metric.reasonCodes.map(dynamicsReason).joined(separator: "；"))
                  .font(.caption2).foregroundStyle(RAIColors.graphite).fixedSize(horizontal: false, vertical: true)
              }
            }
          }
        }
        ForEach(dynamics.flags) { flag in
          Text(flag.detail)
            .font(.caption).foregroundStyle(RAIColors.primary).fixedSize(horizontal: false, vertical: true)
        }
        if !dynamics.note.isEmpty { Text(dynamics.note).font(.caption2).foregroundStyle(RAIColors.secondary) }
      }
    }.padding(RAISpacing.cardPadding).frame(maxWidth: .infinity, alignment: .leading).raiGlass().accessibilityIdentifier("workout.dynamics")
  }

  private func dynamicsAverage(_ metric: RunningDynamicsMetric) -> String {
    guard let average = metric.average else { return "--" }
    return "\(num(average, digits: metric.unit == "spm" ? 0 : 1)) \(metric.unit)"
  }
  private func dynamicsDrift(_ metric: RunningDynamicsMetric) -> String {
    guard let drift = metric.driftFraction else { return "无法对比前后半程" }
    let sign = drift > 0 ? "+" : ""
    return "后半程 \(sign)\(num(drift * 100, digits: 1))%"
  }

  private func qualityPanel(_ detail: WorkoutDetailResponse) -> some View {
    let pending = detail.workout.analysisStatus == "pending"
    let failed = detail.workout.analysisStatus == "failed"
    return VStack(alignment: .leading, spacing: 10) {
      HStack {
        CardHeading(title: "数据质量", icon: "checkmark.shield")
        Spacer()
        if failed { RAITag(text: "分析失败", tone: .attention, icon: "exclamationmark.triangle") }
        else if pending { RAITag(text: "分析中", tone: .neutral) }
        else if developerOptions { Text(detail.workout.modelVersion).font(.caption2).foregroundStyle(RAIColors.secondary) }
      }
      if pending || failed {
        Text(failed ? "本次分析未能完成，跑步记录已保存。" : "分析完成后显示。")
          .font(.footnote).foregroundStyle(RAIColors.secondary)
      } else {
        HStack(spacing: 8) {
          qualityTile("心率覆盖", percent(detail.workout.heartRateCoverage))
          qualityTile("数据可信度", percent(detail.workout.sourceConfidence))
          qualityTile("效果可信度", percent(detail.workout.stimulusConfidence))
        }
        HStack(spacing: 14) {
          captionMetric("分析状态", assessmentName(detail.workout.assessmentStatus))
          captionMetric("心率样本", "\(detail.workout.heartRateSampleCount)")
          captionMetric("路线质量", percent(detail.workout.routeQuality))
        }
        if !detail.workout.missingReasons.isEmpty {
          Text("部分数据缺失，以上结果的可信度会降低。")
            .font(.footnote).foregroundStyle(RAIColors.graphite)
        }
        if developerOptions {
          Text((detail.workout.missingReasons + detail.workout.explanationCodes).joined(separator: " · "))
            .font(.caption2).foregroundStyle(RAIColors.secondary)
        }
      }
    }.padding(RAISpacing.cardPadding).frame(maxWidth: .infinity, alignment: .leading).raiGlass().accessibilityIdentifier("workout.quality")
  }

  private func overridePanel(_ override: WorkoutOverride) -> some View {
    VStack(alignment: .leading, spacing: 7) {
      HStack {
        CardHeading(title: "手动标注", icon: "slider.horizontal.3")
        Spacer()
      }
      if let value = override.eligibilityOverride { Text("纳入状态：\(WorkoutOverrideText.eligibility(value))") }
      if let value = override.statisticsParticipation { Text("统计参与：\(WorkoutOverrideText.statisticsParticipation(value))") }
      if let value = override.sessionType { Text("训练类型：\(sessionName(value))") }
      if let value = override.performanceProtocol { Text("测试类型：\(WorkoutOverrideText.performanceProtocol(value))") }
      if let rpe = override.rpe { Text("训练感受：自感用力 \(Int(rpe))") }
      if !override.conditionTags.isEmpty { Text("状态标签：\(override.conditionTags.map(WorkoutOverrideText.conditionTag).joined(separator: "、"))") }
      if let note = override.note, !note.isEmpty { Text(note) }
    }.font(.footnote).foregroundStyle(RAIColors.secondary)
      .padding(RAISpacing.cardPadding).frame(maxWidth: .infinity, alignment: .leading).raiGlass().accessibilityIdentifier("workout.override")
  }

  private func summaryMetric(_ title: String, _ value: String) -> some View {
    VStack(alignment: .leading, spacing: 4) {
      Text(value).font(.subheadline.weight(.semibold).monospacedDigit()).foregroundStyle(RAIColors.primary).fixedSize(horizontal: false, vertical: true)
      Text(title).font(.caption2).foregroundStyle(RAIColors.secondary).fixedSize(horizontal: false, vertical: true)
    }.frame(maxWidth: .infinity, alignment: .leading)
  }
  private func qualityTile(_ title: String, _ value: String) -> some View {
    VStack(alignment: .leading, spacing: 4) {
      Text(value).font(.subheadline.weight(.semibold).monospacedDigit()).foregroundStyle(RAIColors.primary)
      Text(title).font(.caption2).foregroundStyle(RAIColors.secondary)
    }.frame(maxWidth: .infinity, alignment: .leading)
  }
  private func captionMetric(_ title: String, _ value: String) -> some View {
    VStack(alignment: .leading, spacing: 2) {
      Text(title).font(.caption2).foregroundStyle(RAIColors.secondary)
      Text(value).font(.caption.weight(.semibold).monospacedDigit()).foregroundStyle(RAIColors.primary)
    }
  }
  private func segmentMetric(_ title: String, _ value: String) -> some View {
    VStack(alignment: .leading, spacing: 3) {
      Text(title).font(.caption2).foregroundStyle(RAIColors.secondary)
      Text(value).font(.subheadline.weight(.semibold).monospacedDigit()).foregroundStyle(RAIColors.primary)
    }
  }
  private func badge(_ text: String) -> some View {
    RAITag(text: text, tone: .neutral)
  }
  private func segmentTint(_ purpose: String) -> Color {
    switch purpose {
    case "work": RAIColors.primary
    case "warmup": RAIColors.graphite
    case "recovery", "cooldown": RAIColors.secondary
    default: RAIColors.secondary
    }
  }
  private func segmentAlert(_ segment: WorkoutSegment) -> String? {
    guard let lower = segment.alertLower, let upper = segment.alertUpper else { return nil }
    if segment.alertKind == "pace" {
      return "配速提醒 \(paceValue(lower))–\(paceValue(upper))"
    }
    return "心率提醒 \(Int(lower))–\(Int(upper)) bpm"
  }
}

// MARK: - formatting

func paceValue(_ secondsPerKm: Double?) -> String {
  guard let n = secondsPerKm, n.isFinite, n > 0 else { return "--" }
  let s = Int(n.rounded())
  return String(format: "%d′%02d″/km", s / 60, s % 60)
}
func num(_ value: Double?, digits: Int) -> String { ProductFormat.decimal(value, digits: digits) }
func value(_ value: Double?, digits: Int, unit: String) -> String {
  guard let value, value.isFinite else { return "--" }
  return "\(ProductFormat.decimal(value, digits: digits)) \(unit)"
}
func percent(_ value: Double?) -> String {
  guard let value, value.isFinite else { return "--" }
  return ProductFormat.decimal(value * 100, digits: 0) + "%"
}
func sessionName(_ type: String) -> String {
  [
    "REST": "休息", "EASY": "基础跑", "LONG": "长距离", "TEMPO": "节奏跑", "INTERVAL": "间歇",
    "RECOVERY": "恢复跑", "RACE": "比赛", "RUN": "跑步", "published": "已完成", "pending": "分析中", "failed": "分析失败",
  ][type] ?? "跑步"
}
func assessmentName(_ status: String) -> String {
  [
    "published": "已完成", "pending": "分析中", "failed": "失败", "assessed": "已完成",
    "limited": "数据有限", "insufficient": "数据不足", "excluded": "未纳入",
  ][status] ?? (status.isEmpty ? "--" : "已完成")
}
func stimulusName(_ type: String) -> String {
  [
    "recovery": "恢复", "aerobic_base": "有氧基础", "aerobic_power": "有氧动力",
    "lactate_threshold": "乳酸阈值", "vo2max": "最大摄氧", "anaerobic": "无氧耐力",
    "anaerobic_endurance": "无氧耐力", "sprint": "冲刺", "unclassified": "未分类",
  ][type] ?? "未分类"
}
func weatherName(_ code: Int?) -> String {
  guard let code else { return "未记录" }
  switch code {
  case 1, 2: return "晴"; case 3, 4: return "多云"; case 5: return "阴"; case 6: return "雾"
  case 7: return "霾"; case 8, 9: return "大风"; case 12: return "雪"; case 21: return "小雨"
  case 22, 23: return "阵雨"; case 24: return "雷雨"; default: return "已记录"
  }
}
func environmentStatus(_ status: String) -> String {
  ["applied": "已应用", "not_needed": "无需修正", "unavailable": "不可用", "pending": "等待分析完成"][status] ?? "不可用"
}
func environmentReason(_ code: String) -> String {
  [
    "temperature_missing": "温度未记录", "humidity_missing": "湿度未记录",
    "elevation_missing": "缺少爬升数据", "reference_conditions": "接近标准条件", "analysis_pending": "等待分析完成",
    "heat_humidity_adjustment": "热湿修正", "elevation_adjustment": "爬升修正",
  ][code] ?? "其他因素"
}
func dynamicsReason(_ code: String) -> String {
  ["no_comparable_pace_samples": "前后半程没有相同配速的片段"][code] ?? "数据不足"
}
func loadSourceName(_ source: String) -> String {
  if source.hasPrefix("training_load.trimp") { return "按心率计算" }
  if source.hasPrefix("planned_effort_fallback") { return "按计划强度估算" }
  if source.hasPrefix("session_type_fallback") { return "按训练类型估算" }
  return "其他"
}

// MARK: - freshness

enum DetailFreshnessBanner {
  struct Banner {
    let title: String, detail: String, icon: String, emphasized: Bool
  }
  static func make(detail: WorkoutDetailResponse, freshness: WorkoutFreshness?) -> Banner? {
    if freshness?.analysisState == "failed" || detail.workout.analysisStatus == "failed" {
      return Banner(title: "分析失败", detail: "跑步记录已保存，本次分析未能完成。刷新可查看最新状态。", icon: "exclamationmark.circle", emphasized: true)
    }
    if detail.workout.analysisStatus == "outside_analysis_window" {
      return Banner(title: "超出计算范围", detail: "这次跑步早于近 365 天，不计算负荷和评分；记录、轨迹和心率照常显示。", icon: "calendar", emphasized: false)
    }
    if detail.workout.analysisStatus != "published" {
      return Banner(title: "分析中", detail: "记录已保存，分析完成后会自动补全评分和配速分析，通常需要 1–2 分钟。", icon: "hourglass", emphasized: false)
    }
    let missing = (freshness?.series ?? []).filter { $0.state == "not_seen_yet" }.map(\.metric)
    if !missing.isEmpty {
      return Banner(title: "数据仍在补齐", detail: "这些数据还没从手表传过来：\(missing.map(metricName).joined(separator: "、"))。稍后会自动补上。", icon: "clock.arrow.circlepath", emphasized: false)
    }
    return nil
  }
  private static func metricName(_ key: String) -> String {
    WorkoutMetricKind(rawValue: key)?.title ?? key
  }
}

// MARK: - route map

struct WorkoutRouteMap: View {
  let route: WorkoutRoute
  @Environment(\.accessibilityReduceTransparency) private var reduceTransparency
  @State private var interactive = false
  @State private var cameraPosition: MapCameraPosition

  /// Projected once per route: the body reads it for both polylines and the
  /// start/end markers.
  private let coordinates: [CLLocationCoordinate2D]

  init(route: WorkoutRoute) {
    self.route = route
    let coordinates = Self.displayCoordinates(for: route)
    self.coordinates = coordinates
    _cameraPosition = State(initialValue: .region(Self.region(for: coordinates)))
  }

  private static func displayCoordinate(latitude: Double, longitude: Double) -> CLLocationCoordinate2D {
    let projected = MapCoordinate.forMapDisplay(latitude: latitude, longitude: longitude)
    return CLLocationCoordinate2D(latitude: projected.latitude, longitude: projected.longitude)
  }

  private static func displayCoordinates(for route: WorkoutRoute) -> [CLLocationCoordinate2D] {
    route.points.map { displayCoordinate(latitude: $0.latitude, longitude: $0.longitude) }
      .filter { CLLocationCoordinate2DIsValid($0) }
  }

  private static func region(for coordinates: [CLLocationCoordinate2D]) -> MKCoordinateRegion {
    let lats = coordinates.map(\.latitude), lons = coordinates.map(\.longitude)
    guard let minLat = lats.min(), let maxLat = lats.max(), let minLon = lons.min(), let maxLon = lons.max() else {
      return MKCoordinateRegion(center: CLLocationCoordinate2D(latitude: 0, longitude: 0), span: MKCoordinateSpan(latitudeDelta: 1, longitudeDelta: 1))
    }
    let center = CLLocationCoordinate2D(latitude: (minLat + maxLat) / 2, longitude: (minLon + maxLon) / 2)
    return MKCoordinateRegion(center: center, span: MKCoordinateSpan(
      latitudeDelta: max((maxLat - minLat) * 1.18, 0.0009),
      longitudeDelta: max((maxLon - minLon) * 1.18, 0.0009)))
  }

  private var routeSignature: String {
    let first = route.points.first
    let last = route.points.last
    return "\(route.pointCount)|\(route.points.count)|\(first?.timestampUs ?? 0)|\(last?.timestampUs ?? 0)"
  }

  /// MapKit spreads a plain `Gradient` along the polyline from start to finish.
  private static let routeGradient = Gradient(colors: [RAIChartStyle.accentBlue, RAIChartStyle.accentLavender])

  private func routeStroke(_ width: CGFloat) -> StrokeStyle {
    StrokeStyle(lineWidth: width, lineCap: .round, lineJoin: .round)
  }

  private func endpoint(fill: Color, rim: Color, diameter: CGFloat) -> some View {
    Circle().fill(fill)
      .overlay {
        Circle().fill(RadialGradient(
          colors: [.white.opacity(0.8), .clear],
          center: UnitPoint(x: 0.3, y: 0.22), startRadius: 0, endRadius: diameter * 0.65
        ))
      }
      .overlay { Circle().strokeBorder(rim, lineWidth: 2) }
      .frame(width: diameter, height: diameter)
      .shadow(color: RAIChartStyle.accentDeep.opacity(0.22), radius: 2.5, y: 1)
  }

  @MapContentBuilder private var routeLayers: some MapContent {
    // Route sits above roads but below labels, so street and place names stay readable.
    MapPolyline(coordinates: coordinates)
      .stroke(Color.white.opacity(0.95), style: routeStroke(3.8))
      .mapOverlayLevel(level: .aboveRoads)
    MapPolyline(coordinates: coordinates)
      .stroke(Self.routeGradient, style: routeStroke(2.4))
      .mapOverlayLevel(level: .aboveRoads)
  }

  @MapContentBuilder private var markerLayers: some MapContent {
    if let first = coordinates.first {
      Annotation("起点", coordinate: first) {
        endpoint(fill: RAIColors.surface, rim: RAIChartStyle.accentBlue, diameter: 11)
      }.annotationTitles(.hidden)
    }
    if let last = coordinates.last {
      Annotation("终点", coordinate: last) {
        endpoint(fill: RAIChartStyle.accentLavender, rim: .white, diameter: 12)
      }.annotationTitles(.hidden)
    }
    ForEach(route.kilometerMarkers) { marker in
      Annotation("\(marker.kilometer) 公里", coordinate: Self.displayCoordinate(latitude: marker.latitude, longitude: marker.longitude)) {
        Text("\(marker.kilometer)").font(.system(size: 9, weight: .bold, design: .rounded)).monospacedDigit()
          .foregroundStyle(RAIColors.graphite)
          .frame(minWidth: 17, minHeight: 17)
          .background(.white.opacity(0.94), in: Circle())
          .overlay(Circle().strokeBorder(RAIChartStyle.accentBlue.opacity(0.35), lineWidth: 1))
          .shadow(color: RAIChartStyle.accentDeep.opacity(0.14), radius: 2, y: 1)
      }.annotationTitles(.hidden)
    }
  }

  var body: some View {
    let shape = RoundedRectangle(cornerRadius: RAIRadius.inner, style: .continuous)
    ZStack(alignment: .bottomTrailing) {
      Map(position: $cameraPosition, interactionModes: interactive ? .all : []) {
        routeLayers
        markerLayers
      }
      .onChange(of: routeSignature) {
        if !interactive {
          cameraPosition = .region(Self.region(for: coordinates))
        }
      }
      .mapStyle(.standard(elevation: .flat, pointsOfInterest: .all, showsTraffic: false))
      .mapControlVisibility(.hidden)
      .environment(\.colorScheme, .light)
      .opacity(reduceTransparency ? 1 : 0.6)
      .allowsHitTesting(interactive)
      if !interactive {
        Button { interactive = true } label: {
          ZStack(alignment: .bottomTrailing) {
            Color.clear.frame(maxWidth: .infinity, maxHeight: .infinity)
            Label("轻点缩放", systemImage: "hand.tap")
              .font(.caption.weight(.semibold))
              .padding(.horizontal, 12).padding(.vertical, 8)
              .foregroundStyle(RAIColors.primary)
              .raiInteractiveGlass(in: Capsule())
              .padding(8)
          }
          .contentShape(Rectangle())
        }
        .buttonStyle(.plain)
        .accessibilityLabel("地图已锁定，轻点解锁缩放与拖动")
      }
      if interactive {
        Button { interactive = false } label: {
          Label("锁定", systemImage: "lock.fill").font(.caption.weight(.semibold))
            .padding(.horizontal, 12).frame(minHeight: 44).foregroundStyle(RAIColors.primary)
            .raiInteractiveGlass(in: Capsule())
            .contentShape(Capsule())
        }.buttonStyle(RAIPressStyle()).padding(8).accessibilityLabel("锁定地图，恢复上下滑动翻页")
      }
    }
    .frame(height: 240)
    .clipShape(shape)
    .overlay {
      shape.strokeBorder(
        LinearGradient(
          colors: [Color.white.opacity(0.72), RAIColors.divider],
          startPoint: .topLeading,
          endPoint: .bottomTrailing
        ),
        lineWidth: 0.75
      )
    }
    .accessibilityValue("公里标记：\(route.kilometerMarkers.map { "\($0.kilometer) 公里" }.joined(separator: "、"))")
  }
}

// MARK: - charts

struct WorkoutSeriesChart: View {
  let metric: WorkoutMetricKind
  let series: WorkoutMetricSeries
  let average: Double?
  let durationSeconds: Double
  let emptyNote: String
  @State private var selected: Double?
  @ScaledMetric(relativeTo: .caption) private var height: CGFloat = 180

  private var selectedPoint: WorkoutMetricPoint? {
    guard let selected else { return nil }
    return series.points.min { abs($0.minutes - selected) < abs($1.minutes - selected) }
  }
  private var minimum: Double? { series.points.map(\.value).min() }
  private var maximum: Double? { series.points.map(\.value).max() }

  var body: some View {
    VStack(alignment: .leading, spacing: 8) {
      HStack {
        CardHeading(title: metric.title, icon: metric.icon)
        Spacer()
        Text(metric == .elevation ? metric.unit : "平均 \(display(average))").font(.caption).foregroundStyle(RAIColors.graphite)
      }
      if !series.points.isEmpty {
        HStack {
          Text("\(metric == .pace ? "最快" : "最低") \(display(minimum))")
          Spacer(minLength: 8)
          Text("\(metric == .pace ? "最慢" : "最高") \(display(maximum))")
        }.font(.caption.monospacedDigit()).foregroundStyle(RAIColors.secondary)
      }
      if series.points.isEmpty {
        Text(average == nil ? emptyNote : "只有平均值，没有变化曲线。")
          .font(.footnote).foregroundStyle(RAIColors.secondary)
          .frame(maxWidth: .infinity, minHeight: 64).fixedSize(horizontal: false, vertical: true)
      } else {
        Chart {
          ForEach(series.points) { point in
            LineMark(x: .value("分钟", point.minutes), y: .value(metric.title, point.value))
              .foregroundStyle(RAIChartStyle.accentDeep).interpolationMethod(.linear).lineStyle(StrokeStyle(lineWidth: 2))
            if series.points.count == 1 {
              PointMark(x: .value("分钟", point.minutes), y: .value(metric.title, point.value))
                .foregroundStyle(RAIChartStyle.accentDeep)
            }
          }
          if let selectedPoint {
            RuleMark(x: .value("分钟", selectedPoint.minutes)).foregroundStyle(RAIChartStyle.seriesSecondary).lineStyle(StrokeStyle(lineWidth: 1, dash: [4]))
            PointMark(x: .value("分钟", selectedPoint.minutes), y: .value(metric.title, selectedPoint.value)).foregroundStyle(RAIColors.primary).symbolSize(38)
          }
        }
        .chartXScale(domain: 0...max(1.0 / 60, durationSeconds.isFinite ? durationSeconds / 60 : 0, series.points.last?.minutes ?? 0))
        .chartYScale(domain: .automatic(includesZero: false, reversed: metric == .pace))
        .chartXAxis { AxisMarks(values: .automatic(desiredCount: 4)) { AxisValueLabel().foregroundStyle(RAIColors.secondary); AxisGridLine().foregroundStyle(RAIChartStyle.gridLine) } }
        .chartYAxis { AxisMarks(position: .leading, values: .automatic(desiredCount: 3)) { axis in
          AxisValueLabel { if let v = axis.as(Double.self) { Text(display(v)).foregroundStyle(RAIColors.secondary) } }
          AxisGridLine().foregroundStyle(RAIChartStyle.gridLine)
        } }
        .chartXAxisLabel("分钟").chartYAxisLabel(metric == .pace ? "分/km" : metric.unit)
        .frame(height: height)
        .chartOverlay { proxy in
          GeometryReader { geometry in
            let selectAt: (CGPoint) -> Void = { location in
              guard let frame = proxy.plotFrame else { return }
              let plot = geometry[frame]
              guard plot.contains(location) else { return }
              selected = proxy.value(atX: location.x - plot.minX, as: Double.self)
            }
            Color.clear.contentShape(Rectangle())
              .onTapGesture { selectAt($0) }
              .simultaneousGesture(
                DragGesture(minimumDistance: 10)
                  .onChanged { value in
                    guard abs(value.translation.width) > abs(value.translation.height) else { return }
                    selectAt(value.location)
                  }
              )
          }
        }
        .accessibilityElement(children: .ignore)
        .accessibilityLabel("\(metric.title)时序")
        .accessibilityValue(
          selectedPoint.map { "\(num($0.minutes, digits: 1)) 分钟，\(display($0.value))" }
            ?? (metric == .pace
                ? "最快 \(display(minimum))，最慢 \(display(maximum))"
                : "最低 \(display(minimum))，最高 \(display(maximum))")
        )
        .accessibilityAdjustableAction { direction in adjust(direction) }
      }
      if let selectedPoint {
        HStack(spacing: 8) {
          Label("\(num(selectedPoint.minutes, digits: 1)) 分钟 · \(display(selectedPoint.value))", systemImage: "scope")
            .font(.subheadline.monospacedDigit().weight(.medium))
            .foregroundStyle(RAIColors.primary)
          Button {
            selected = nil
          } label: {
            Image(systemName: "xmark.circle.fill")
              .font(.subheadline)
              .foregroundStyle(RAIColors.secondary)
              .frame(minWidth: 44, minHeight: 44)
              .contentShape(Rectangle())
          }
          .buttonStyle(.plain)
          .accessibilityLabel("清除选中点")
        }
        .padding(.leading, 12)
        .padding(.trailing, 2)
        .raiInnerSurface(radius: RAIRadius.control)
      }
    }.frame(maxWidth: .infinity, alignment: .leading)
      .accessibilityIdentifier("workout.series.\(metric.rawValue)")
  }

  private func display(_ value: Double?) -> String {
    guard let value, value.isFinite else { return "--" }
    return metric == .pace ? paceValue(value) : "\(num(value, digits: metric.digits)) \(metric.unit)"
  }
  private func adjust(_ direction: AccessibilityAdjustmentDirection) {
    guard !series.points.isEmpty else { return }
    let current = selectedPoint?.minutes ?? (direction == .increment ? series.points[0].minutes : series.points.last!.minutes)
    let next = series.points.min { abs($0.minutes - current) < abs($1.minutes - current) }?.minutes ?? current
    let candidates = series.points.map(\.minutes)
    selected = direction == .increment ? candidates.first { $0 > next } ?? next : candidates.last { $0 < next } ?? next
  }
}

struct WorkoutZoneCard: View {
  let title: String
  let coverage: Double
  let exposure: [ZoneExposure]
  let isHeartRate: Bool

  var body: some View {
    VStack(alignment: .leading, spacing: 6) {
      HStack {
        Text("\(title) · 有效覆盖 \(percent(coverage))").font(.caption).foregroundStyle(RAIColors.secondary)
        Spacer()
      }
      ForEach(exposure) { zone in
        if zone.durationSeconds > 0 {
          WorkoutStatLine(label: heartRateZoneName(zone.zone),
                          value: "\(percent(zone.fraction)) · \(ProductFormat.duration(zone.durationSeconds))",
                          fraction: zone.fraction)
        }
      }
    }.padding(.horizontal, 4).accessibilityIdentifier("workout.zones.\(isHeartRate ? "heartRate" : "pace")")
  }
  private func heartRateZoneName(_ zone: String) -> String {
    ["recovery": "恢复区", "aerobic_base": "有氧基础", "aerobic_power": "有氧动力", "lactate_threshold": "乳酸阈值", "anaerobic": "无氧"][zone] ?? "其他"
  }
}

/// Pace exposure against the running-fitness zones published before this run.
struct WorkoutPaceZoneCard: View {
  let zones: WorkoutZoneSummary
  /// pace-zones/4 reviews use five zone names and their own reference.
  var fiveZone = false

  var body: some View {
    VStack(alignment: .leading, spacing: 6) {
      Text(zones.paceZoneStatus == "available" ? "配速区间 · 有效覆盖 \(percent(zones.paceCoverage))" : "配速区间")
        .font(.caption).foregroundStyle(RAIColors.secondary)
      if zones.paceZoneStatus == "available" {
        ForEach(zones.paceExposure) { zone in
          let band = zones.paceBand(zone.zone)
          VStack(alignment: .leading, spacing: 4) {
            Text(label(zone.zone)).font(.caption).foregroundStyle(RAIColors.secondary)
              .fixedSize(horizontal: false, vertical: true)
            WorkoutStatLine(label: band?.isEstimated == true ? "估计" : "",
                            value: band?.canClassify == false ? "—" : "\(ProductFormat.duration(zone.durationSeconds)) · \(percent(zone.fraction))",
                            fraction: band?.canClassify == false ? nil : zone.fraction)
          }
        }
        if let footnote {
          Text(footnote).font(.caption2).foregroundStyle(RAIColors.secondary)
        }
      } else {
        Text(unavailableText).font(.caption2).foregroundStyle(RAIColors.secondary)
      }
    }.padding(.horizontal, 4).accessibilityIdentifier("workout.zones.pace")
  }

  private func label(_ zone: String) -> String {
    let band = zones.paceBand(zone)
    let name = fiveZone ? "\(zone) \(FiveZoneText.name(zone: zone, label: band?.label ?? ""))" : "\(zone) \(RunningFitnessText.zoneName(zone))"
    guard let band else { return name }
    if !band.canClassify { return name + " · 数据还不够" }
    switch (band.fastPaceSecondsPerKm, band.slowPaceSecondsPerKm) {
    case let (fast?, slow?): return "\(name) \(paceText(fast))–\(paceText(slow))"
    case let (fast?, nil): return "\(name) 慢于 \(paceText(fast))"
    case let (nil, slow?): return "\(name) 快于 \(paceText(slow))"
    default: return name
    }
  }

  private func paceText(_ seconds: Double) -> String {
    let s = Int(seconds.rounded())
    return String(format: "%d′%02d″", s / 60, s % 60)
  }

  private var footnote: String? {
    var parts: [String] = []
    if zones.explanationCodes.contains("pace_zone_evidence_insufficient") { parts.append("部分区间数据不够，未分类") }
    if zones.explanationCodes.contains("stationary_speed_excluded") { parts.append("停步不计入") }
    return parts.isEmpty ? nil : parts.joined(separator: " · ")
  }

  private var unavailableText: String {
    switch zones.paceZoneStatus {
    case "personal_evidence_insufficient": return fiveZone ? "阈值依据不足，暂无个人配速区间" : "个人区间依据不足，暂不划分"
    case "model_version_unsupported": return "当前服务模型不支持个人区间"
    case "zone_anchor_conflict": return "个人跑力配速区间依据互相矛盾，暂不划分"
    case "input_unavailable": return "速度分析输入暂不可用，请刷新详情后重试"
    case "timing_unavailable": return "暂停与运动时长记录存在冲突，暂不划分"
    case "profile_expired": return "训练前的个人配速区间已过期，暂不划分"
    case "zone_evidence_insufficient": return "这段速度所在区间数据不够，暂不划分"
    case "speed_unavailable": return "这次跑步没有可用的速度记录，无法划分配速区间"
    default: return "训练前还没有跑力配速区间，暂不划分"
    }
  }
}

struct WorkoutStatLine: View {
  let label: String, value: String
  var fraction: Double?
  var note: String?

  var body: some View {
    VStack(alignment: .leading, spacing: 4) {
      HStack {
        Text(label).font(.caption).foregroundStyle(RAIColors.secondary)
        Spacer()
        Text(value).font(.caption.monospacedDigit()).foregroundStyle(RAIColors.primary)
      }
      if let fraction {
        GeometryReader { g in
          Capsule().fill(RAIChartStyle.track).frame(height: 4).overlay(alignment: .leading) {
            Capsule().fill(RAIChartStyle.accentBarGradient)
              .frame(width: g.size.width * min(1, max(0, fraction)), height: 4)
          }
        }.frame(height: 4)
      }
      if let note { Text(note).font(.caption2).foregroundStyle(RAIColors.secondary) }
    }.padding(.vertical, 2)
  }
}

private struct WorkoutPaceAnalysisCard: View {
  let analysis: WorkoutPaceAnalysis
  var stale = false
  var body: some View {
    let selection = analysis.selection
    VStack(alignment: .leading, spacing: 8) {
      if stale {
        Text("刷新失败，显示上次结果").font(.caption2).foregroundStyle(RAIColors.secondary)
          .accessibilityIdentifier("workout.zones.pace.stale")
      }
      if let note = selection.referenceNote {
        Text(note).font(.caption)
      }
      switch selection {
      case .fiveZone(let summary, _):
        WorkoutPaceZoneCard(zones: summary, fiveZone: true)
      case .sixZone(let summary, _):
        WorkoutPaceZoneCard(zones: summary)
      case .unsupportedVersion:
        Text("这一版配速复盘暂不支持，请更新 App 后查看")
          .font(.caption2).foregroundStyle(RAIColors.secondary)
          .accessibilityIdentifier("workout.zones.pace")
      }
    }
  }
}

private extension WorkoutMetricKind {
  var icon: String {
    switch self {
    case .pace: "speedometer"
    case .heartRate: "heart.fill"
    case .cadence: "metronome.fill"
    case .strideLength: "ruler"
    case .power: "bolt.fill"
    case .groundContactTime: "timer"
    case .verticalOscillation: "arrow.up.and.down"
    case .elevation: "mountain.2.fill"
    }
  }
}
