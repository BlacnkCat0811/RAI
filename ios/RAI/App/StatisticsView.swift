import Charts
import ProductCore
import SwiftUI

struct StatisticsView: View {
  @Bindable var model: ProductModel
  @Environment(\.accessibilityReduceTransparency) private var reduceTransparency
  @State private var period: RunningStatisticsPeriod = .week
  @State private var selectedDate = Date()
  @State private var metric: StatisticsMetric = .distance

  private var controlFill: Color { reduceTransparency ? RAIColors.surface : RAIColors.translucentControlFill }

  private var window: RunningStatisticsWindow {
    RunningStatisticsWindow(period: period, containing: selectedDate, timezone: model.statisticsTimezone)
  }

  var body: some View {
    let window = window
    let requestID = "\(ObjectIdentifier(model)):\(model.statisticsRevision):\(RunningStatisticsCache.key(window))"
    ScrollView {
      VStack(alignment: .leading, spacing: 16) {
        RAIPageHeading(title: "统计").padding(.bottom, 4)
        Picker("统计周期", selection: $period) {
          ForEach(RunningStatisticsPeriod.allCases) { Text($0.title).tag($0) }
        }.pickerStyle(.segmented).background(controlFill, in: Capsule()).accessibilityIdentifier("statistics.period")

        periodNavigation(window)

        Picker("统计指标", selection: $metric) {
          ForEach(StatisticsMetric.allCases) { Text($0.title).tag($0) }
        }.pickerStyle(.segmented).background(controlFill, in: Capsule()).accessibilityIdentifier("statistics.metric")

        if let current = model.statistics, current.window == window {
          if model.statisticsLoading {
            loadIndicator("正在更新…")
          } else if model.statisticsError != nil {
            retry("更新失败，显示的是上次结果。重试", window: window)
          }
          StatisticsVolumeCard(statistics: current, metric: metric)
          StatisticsPaceCard(statistics: current)
        } else if model.statisticsLoading {
          loadIndicator("正在读取跑步统计…")
            .frame(maxWidth: .infinity, minHeight: 150)
        } else if let error = model.statisticsError {
          VStack(alignment: .leading, spacing: 12) {
            RAINotice(text: error)
            retry("重试", window: window)
          }.frame(maxWidth: .infinity, alignment: .leading).padding(RAISpacing.cardPadding).raiGlass(.light)
        }

        NavigationLink {
          AnalysisView(model: model)
        } label: {
          RAIRowLabel(title: "运动模型", icon: "waveform.path.ecg", detail: "准备度、跑力、训练负荷")
        }.buttonStyle(RAIPressStyle()).accessibilityIdentifier("statistics.analysis")
      }.raiPagePadding()
    }.raiTabScreen(.statistics).accessibilityIdentifier("screen.statistics")
      .task(id: requestID) { await model.loadStatistics(window) }
      .refreshable { await model.loadStatistics(window, force: true) }
  }

  private func periodNavigation(_ window: RunningStatisticsWindow) -> some View {
    let canAdvance = window.end <= Date()
    return VStack(spacing: 4) {
      HStack {
        periodButton("chevron.left", label: "上一\(period.title)", identifier: "statistics.previous") {
          selectedDate = window.shifted(-1).start
        }
        Text(StatisticsDates(window: window).periodTitle)
          .font(.subheadline.weight(.semibold)).monospacedDigit()
          .multilineTextAlignment(.center)
          .background {
            Capsule().fill(controlFill).padding(.horizontal, -10).padding(.vertical, -5)
          }
          .frame(maxWidth: .infinity)
          .accessibilityIdentifier("statistics.range")
        periodButton("chevron.right", label: "下一\(period.title)", identifier: "statistics.next") {
          selectedDate = window.shifted(1).start
        }.disabled(!canAdvance).opacity(canAdvance ? 1 : 0.38)
      }
      if canAdvance {
        Button("回到本\(period.title)") { selectedDate = Date() }
          .font(.subheadline.weight(.semibold))
          .padding(.horizontal, 12).frame(minHeight: 44)
          .raiInteractiveGlass(in: Capsule())
          .accessibilityIdentifier("statistics.current")
      }
    }.foregroundStyle(RAIColors.primary)
  }

  private func periodButton(_ icon: String, label: String, identifier: String, action: @escaping () -> Void) -> some View {
    Button(action: action) {
      Image(systemName: icon)
        .font(.subheadline.weight(.semibold))
        .frame(width: 36, height: 36)
        .raiInteractiveGlass(in: Circle())
        .frame(width: 44, height: 44)
        .contentShape(Rectangle())
    }.buttonStyle(RAIPressStyle()).accessibilityLabel(label).accessibilityIdentifier(identifier)
  }

  private func loadIndicator(_ title: String) -> some View {
    HStack(spacing: 8) { ProgressView().controlSize(.small); Text(title).font(.subheadline) }
      .foregroundStyle(RAIColors.secondary)
  }

  private func retry(_ title: String, window: RunningStatisticsWindow) -> some View {
    Button(title) { Task { await model.loadStatistics(window, force: true) } }
      .buttonStyle(RAISecondaryButtonStyle()).accessibilityIdentifier("statistics.retry")
  }
}

private enum StatisticsMetric: String, CaseIterable, Identifiable {
  case distance, duration, load
  var id: String { rawValue }

  var title: String {
    switch self {
    case .distance: "距离"
    case .duration: "时间"
    case .load: "负荷"
    }
  }

  var unit: String {
    switch self {
    case .distance: "km"
    case .duration: "分钟"
    case .load: "AU"
    }
  }

  func amount(_ bucket: RunningStatisticsBucket) -> Double? {
    switch self {
    case .distance: bucket.count == 0 ? 0 : bucket.distanceMeters.map { $0 / 1000 }
    case .duration: bucket.durationSeconds / 60
    case .load: bucket.count == 0 ? 0 : bucket.load
    }
  }

  func missing(_ bucket: RunningStatisticsBucket) -> Int {
    switch self {
    case .distance: bucket.missingDistanceCount
    case .duration: 0
    case .load: bucket.missingLoadCount
    }
  }

  func formatted(_ bucket: RunningStatisticsBucket) -> String {
    guard let value = amount(bucket) else { return "—" }
    if self == .duration {
      let minutes = Int(value.rounded())
      return minutes >= 60 ? "\(minutes / 60) 小时 \(minutes % 60) 分" : "\(minutes) 分钟"
    }
    return "\(value.formatted(.number.precision(.fractionLength(self == .distance ? 1 : 0)))) \(unit)"
  }
}

@MainActor
private struct StatisticsDates {
  let window: RunningStatisticsWindow
  private static var cache: [String: DateFormatter] = [:]

  var periodTitle: String {
    switch window.period {
    case .year: return formatted(window.start, "yyyy 年")
    case .month: return formatted(window.start, "yyyy 年 M 月")
    case .week:
      let last = window.calendar.date(byAdding: .day, value: -1, to: window.end) ?? window.start
      let sameYear = window.calendar.isDate(window.start, equalTo: last, toGranularity: .year)
      return formatted(window.start, "yyyy.M.d") + " – " + formatted(last, sameYear ? "M.d" : "yyyy.M.d")
    }
  }

  func chartLabel(_ date: Date) -> String {
    switch window.period {
    case .week: formatted(date, "EEEEE")
    case .month: formatted(date, "d")
    case .year: formatted(date, "M月")
    }
  }

  func accessibleLabel(_ date: Date) -> String {
    formatted(date, window.period == .year ? "M月" : "M月d日")
  }

  private func formatted(_ date: Date, _ format: String) -> String {
    let key = "\(format)|\(window.calendar.identifier)|\(window.calendar.timeZone.identifier)"
    let formatter: DateFormatter
    if let existing = Self.cache[key] {
      formatter = existing
    } else {
      let created = DateFormatter()
      created.locale = Locale(identifier: "zh_CN")
      created.calendar = window.calendar
      created.timeZone = window.calendar.timeZone
      created.dateFormat = format
      Self.cache[key] = created
      formatter = created
    }
    return formatter.string(from: date)
  }
}

private struct StatisticsVolumeCard: View {
  let statistics: RunningStatistics
  let metric: StatisticsMetric

  var body: some View {
    let total = statistics.total
    VStack(alignment: .leading, spacing: 16) {
      VStack(alignment: .leading, spacing: 5) {
        Text("总\(metric.title)")
          .font(.subheadline.weight(.semibold)).foregroundStyle(RAIColors.secondary)
        Text(metric.formatted(total))
          .font(RAITypography.pageTitle).monospacedDigit()
      }.accessibilityElement(children: .combine).accessibilityIdentifier("statistics.metricTotal")

      if total.count == 0 {
        Text("本期暂无跑步记录。")
          .font(.subheadline).foregroundStyle(RAIColors.secondary)
      } else if metric.amount(total) != nil {
        StatisticsBarChart(statistics: statistics, metric: metric)
      }
      let missing = metric.missing(total)
      if missing > 0 {
        Text(missing == total.count ? "本期没有可用的\(metric.title)记录。" : "\(missing) 次跑步缺少\(metric.title)，合计仅含已有记录。")
          .font(.caption).foregroundStyle(RAIColors.secondary)
      }

      Divider()
      let columns = [GridItem(.adaptive(minimum: 130), spacing: 12, alignment: .leading)]
      LazyVGrid(columns: columns, alignment: .leading, spacing: 14) {
        StatisticsValue(label: total.missingDistanceCount > 0 ? "已知距离" : "总距离", value: StatisticsMetric.distance.formatted(total))
        StatisticsValue(label: "总时间", value: StatisticsMetric.duration.formatted(total))
        StatisticsValue(label: total.missingLoadCount > 0 ? "已知负荷" : "总负荷", value: StatisticsMetric.load.formatted(total))
        StatisticsValue(label: "跑步次数", value: "\(total.count) 次")
      }
    }.foregroundStyle(RAIColors.primary)
      .padding(RAISpacing.cardPaddingLarge).frame(maxWidth: .infinity, alignment: .leading).raiGlass()
  }
}

private struct StatisticsBarChart: View {
  let statistics: RunningStatistics
  let metric: StatisticsMetric

  var body: some View {
    let buckets = statistics.buckets
    let dates = StatisticsDates(window: statistics.window)
    let now = Date()
    let maxValue = max(1, buckets.compactMap { metric.amount($0) }.max() ?? 0)
    let step = buckets.count > 12 ? 7 : buckets.count > 7 ? 2 : 1
    let ticks = Array(stride(from: 0, to: buckets.count, by: step))
    VStack(alignment: .trailing, spacing: 3) {
      Text(metric.unit).font(.caption2).foregroundStyle(RAIColors.secondary)
      if RAIRenderer.metalAvailable {
        let indexedBuckets = buckets.enumerated().map { (index: $0.offset, bucket: $0.element) }
        Chart(indexedBuckets, id: \.bucket.date) { entry in
          let index = entry.index
          let bucket = entry.bucket
          if bucket.date <= now {
            if let amount = metric.amount(bucket) {
              BarMark(x: .value("周期", Double(index)), y: .value(metric.title, amount))
                .foregroundStyle(RAIChartStyle.accentBarGradient)
                .cornerRadius(3)
                .accessibilityLabel(dates.accessibleLabel(bucket.date))
                .accessibilityValue(accessibilityValue(bucket))
            } else {
              PointMark(x: .value("周期", Double(index)), y: .value(metric.title, 0))
                .foregroundStyle(RAIColors.secondary).symbol(.diamond).symbolSize(14)
                .accessibilityLabel(dates.accessibleLabel(bucket.date))
                .accessibilityValue(accessibilityValue(bucket))
            }
          }
        }
        .chartXScale(domain: -0.5...Double(buckets.count) - 0.5)
        .chartYScale(domain: 0...maxValue * 1.12)
        .chartXAxis {
          AxisMarks(values: ticks.map(Double.init)) { axis in
            AxisValueLabel(centered: false, anchor: .top, offsetsMarks: false) {
              if let position = axis.as(Double.self), buckets.indices.contains(Int(position)) {
                let i = Int(position)
                Text(dates.chartLabel(buckets[i].date)).foregroundStyle(RAIColors.secondary)
              }
            }
          }
        }
        .chartYAxis {
          AxisMarks(position: .leading, values: .automatic(desiredCount: 4)) {
            AxisGridLine().foregroundStyle(RAIChartStyle.gridLine)
            AxisValueLabel().foregroundStyle(RAIColors.secondary)
          }
        }
        .frame(height: 164)
      } else {
        let indexedBuckets = buckets.enumerated().map { (index: $0.offset, bucket: $0.element) }
        HStack(alignment: .bottom, spacing: 2) {
          ForEach(indexedBuckets, id: \.bucket.date) { entry in
            let i = entry.index
            let bucket = entry.bucket
            VStack(spacing: 6) {
              let amount = metric.amount(bucket)
              if bucket.date <= now, let amount {
                RoundedRectangle(cornerRadius: 3)
                  .fill(RAIChartStyle.accentBarGradient)
                  .frame(maxWidth: 22)
                  .frame(height: 136 * amount / maxValue)
              } else if bucket.date <= now {
                Image(systemName: "diamond.fill").font(.system(size: 6))
              }
              Color.clear.frame(height: 14).overlay {
                if ticks.contains(i) {
                  Text(dates.chartLabel(bucket.date)).font(.caption2).lineLimit(1).fixedSize()
                }
              }
            }.frame(maxWidth: .infinity, maxHeight: .infinity, alignment: .bottom)
              .accessibilityElement(children: .ignore)
              .accessibilityLabel(dates.accessibleLabel(bucket.date))
              .accessibilityValue(bucket.date <= now ? accessibilityValue(bucket) : "未来")
          }
        }.frame(height: 164).foregroundStyle(RAIColors.secondary)
      }
    }.accessibilityIdentifier("statistics.volumeChart")
  }

  private func accessibilityValue(_ bucket: RunningStatisticsBucket) -> String {
    guard metric.amount(bucket) != nil else { return "\(metric.title)未知" }
    let missing = metric.missing(bucket)
    return metric.formatted(bucket) + (missing > 0 ? "，\(missing) 次缺少\(metric.title)" : "")
  }
}

private struct StatisticsPaceCard: View {
  let statistics: RunningStatistics

  var body: some View {
    let total = statistics.total.count
    let classified = statistics.classifiedMeters
    let dominant = statistics.dominantZone
    VStack(alignment: .leading, spacing: 16) {
      CardHeading(title: "个人配速五区", icon: "speedometer")
      let columns = [GridItem(.adaptive(minimum: 130), spacing: 12, alignment: .leading)]
      LazyVGrid(columns: columns, alignment: .leading, spacing: 12) {
        StatisticsValue(label: "主要运动区间", value: dominant.map { "\($0.id) \($0.title)" } ?? "—")
          .accessibilityIdentifier("statistics.dominantZone")
        StatisticsValue(label: "平均心率", value: statistics.averageHeartRate.map {
          "\($0.formatted(.number.precision(.fractionLength(0)))) bpm"
        } ?? "—")
        .accessibilityIdentifier("statistics.averageHeartRate")
      }
      if classified > 0 {
        Divider()
        ForEach(statistics.pace) { zone in
          zoneRow(zone, fraction: zone.distanceMeters / classified, highlighted: zone.id == dominant?.id)
        }
        Text("占比按已分区里程计算，覆盖 \(statistics.paceWorkoutCount)/\(total) 次跑步。")
          .font(.caption).foregroundStyle(RAIColors.secondary)
      } else if total > 0 {
        Text(statistics.includesReview ? "本期暂无可用的个人配速分区。" : "服务器更新后可查看个人配速分区和平均心率。")
          .font(.subheadline).foregroundStyle(RAIColors.secondary)
      }
      if statistics.includesReview && total > 0 {
        Text(statistics.heartRateWorkoutCount == 0 ? "本期暂无可用的心率记录。"
          : "心率按有记录的 \(statistics.heartRateWorkoutCount)/\(total) 次跑步时长加权。")
          .font(.caption).foregroundStyle(RAIColors.secondary)
      }
    }.foregroundStyle(RAIColors.primary)
      .padding(RAISpacing.cardPaddingLarge).frame(maxWidth: .infinity, alignment: .leading)
      .raiGlass().accessibilityIdentifier("statistics.distribution")
  }

  private func zoneRow(_ zone: RunningStatisticsZone, fraction: Double, highlighted: Bool) -> some View {
    VStack(spacing: 6) {
      HStack {
        Text("\(zone.id)  \(zone.title)").font(.subheadline.weight(highlighted ? .semibold : .regular))
        Spacer(minLength: 8)
        Text("\(ProductFormat.distance(zone.distanceMeters)) km").foregroundStyle(RAIColors.secondary)
        Text(fraction.formatted(.percent.precision(.fractionLength(0))))
          .fontWeight(highlighted ? .semibold : .regular)
          .frame(minWidth: 42, alignment: .trailing)
      }.font(.subheadline).monospacedDigit()
      GeometryReader { proxy in
        Capsule().fill(RAIChartStyle.track)
          .overlay(alignment: .leading) {
            Capsule().fill(highlighted ? RAIChartStyle.accentDeep : RAIChartStyle.accentBlue)
              .frame(width: proxy.size.width * fraction)
          }
      }.frame(height: 6).accessibilityHidden(true)
    }.accessibilityElement(children: .combine)
  }
}

private struct StatisticsValue: View {
  let label: String
  let value: String

  var body: some View {
    VStack(alignment: .leading, spacing: 3) {
      Text(label).font(.caption).foregroundStyle(RAIColors.secondary)
      Text(value).font(.headline).monospacedDigit()
    }.accessibilityElement(children: .combine)
  }
}
