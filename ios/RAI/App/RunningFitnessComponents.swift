import ProductCore
import SwiftUI

/// A visual scale only: scores and training bounds come from the publication.
struct FitnessScoreGauge: View {
  let score: Double?
  @ScaledMetric(relativeTo: .largeTitle) private var scoreSize: CGFloat = 54

  var body: some View {
    VStack(spacing: 0) {
      GeometryReader { geometry in
        let radius = min(geometry.size.width / 2 - 12, geometry.size.height - 16)
        let center = CGPoint(x: geometry.size.width / 2, y: geometry.size.height - 12)
        let progress = max(0, min(1, (score ?? 0) / 100))
        ZStack(alignment: .bottom) {
          FitnessScoreArc(progress: 1).stroke(RAIChartStyle.track, style: StrokeStyle(lineWidth: 12, lineCap: .round))
          if let score, score.isFinite {
            FitnessScoreArc(progress: progress)
              .stroke(RAIChartStyle.arcGradient, style: StrokeStyle(lineWidth: 12, lineCap: .round))
            RAIGaugeMarker(size: 12, strokeWidth: 2.5)
              .position(x: center.x + radius * cos(.pi * (1 + progress)),
                        y: center.y + radius * sin(.pi * (1 + progress)))
          }
          VStack(spacing: 0) {
            Text(ProductFormat.decimal(score, digits: 1))
              .font(.system(size: min(scoreSize, 72), weight: .bold, design: .rounded)).monospacedDigit()
              .lineLimit(1).minimumScaleFactor(0.55)
              .foregroundStyle(RAIColors.primary)
              .contentTransition(.numericText())
              .accessibilityIdentifier("runningFitness.score")
            Text("当前跑力").font(.caption).foregroundStyle(RAIColors.secondary)
          }.padding(.bottom, 4)
        }
      }.frame(height: 166)
      HStack {
        Text("0")
        Spacer()
        Text("100")
      }.font(.caption2.monospacedDigit()).foregroundStyle(RAIColors.secondary).padding(.horizontal, 8)
        .accessibilityHidden(true)
    }.frame(maxWidth: 320).frame(maxWidth: .infinity)
      .accessibilityElement(children: .ignore)
      .accessibilityLabel("当前跑力")
      .accessibilityValue(ProductFormat.decimal(score, digits: 1) + " 分，满分 100 分")
      .accessibilityIdentifier("runningFitness.score")
  }
}

private struct FitnessScoreArc: Shape {
  var progress: Double

  func path(in rect: CGRect) -> Path {
    let radius = min(rect.width / 2 - 12, rect.height - 16)
    var path = Path()
    path.addArc(center: CGPoint(x: rect.midX, y: rect.maxY - 12), radius: radius,
                startAngle: .degrees(180), endAngle: .degrees(180 + 180 * progress), clockwise: false)
    return path
  }
}

/// 0-5 training-effect arc. An unavailable score renders "—", never a 0.
struct TrainingEffectGauge: View {
  let title: String
  let score: TrainingEffectScore?

  var body: some View {
    let value = score?.value.flatMap { $0.isFinite ? $0 : nil }
    let over = score.map(TrainingEffectText.isOverreaching) ?? false
    VStack(spacing: 4) {
      ZStack(alignment: .bottom) {
        FitnessScoreArc(progress: 1).stroke(RAIChartStyle.track, style: StrokeStyle(lineWidth: 9, lineCap: .round))
        if let value {
          FitnessScoreArc(progress: max(0, min(1, value / 5)))
            .stroke(
              over ? AnyShapeStyle(RAIColors.primary) : AnyShapeStyle(RAIChartStyle.arcGradient),
              style: StrokeStyle(lineWidth: 9, lineCap: .round)
            )
        }
        Text(value.map { ProductFormat.decimal($0, digits: 1) } ?? "—")
          .font(.system(.title, design: .rounded, weight: .bold)).monospacedDigit()
          .lineLimit(1).minimumScaleFactor(0.55)
          .foregroundStyle(RAIColors.primary)
          .padding(.bottom, 4)
      }.frame(height: 86)
      HStack(spacing: 4) {
        Text(title).font(.subheadline.weight(.semibold)).foregroundStyle(RAIColors.primary)
        if score?.isEstimated == true {
          RAITag(text: "估算", tone: .neutral)
        }
      }
      Text(value == nil ? "暂无" : score.map(TrainingEffectText.label) ?? "暂无")
        .font(.caption.weight(over ? .bold : .medium))
        .foregroundStyle(value == nil ? RAIColors.secondary : (over ? RAIColors.primary : RAIColors.graphite))
    }.frame(maxWidth: .infinity)
      .accessibilityElement(children: .ignore)
      .accessibilityLabel(title + "训练效果")
      .accessibilityValue(value.map { ProductFormat.decimal($0, digits: 1) + "，" + (score.map(TrainingEffectText.label) ?? "") + (score?.isEstimated == true ? "，估算" : "") } ?? "暂无")
  }
}

struct FitnessAbilityRow: View {
  let key: String
  let dimension: FitnessDimension
  let zone: FitnessZone?
  /// With a pace-zones/4 profile the row reads its five-zone band instead of
  /// the legacy six-zone mapping; sprint has no band and shows v90s.
  var profile: FitnessPaceProfile? = nil

  var body: some View {
    if let profile { fiveZoneBody(profile) } else { legacyBody }
  }

  private static let fiveZoneOf = ["endurance": "Z2", "threshold": "Z4", "speed": "Z5"]

  @ViewBuilder private func fiveZoneBody(_ profile: FitnessPaceProfile) -> some View {
    let d = dimension.presentation(for: key)
    let band = Self.fiveZoneOf[key].flatMap { z in profile.isAvailable ? profile.zones.first { $0.zone == z } : nil }
    let primary: String? = {
      if let band { return FitnessPaceProfileText.range(band) }
      if key == "sprint", d.hasRating, let anchor = d.paceSecondsPerKm { return "90 秒速度 " + RunningFitnessText.pace(anchor) + "/km" }
      return nil
    }()
    VStack(alignment: .leading, spacing: 8) {
      HStack(alignment: .firstTextBaseline) {
        Text(RunningFitnessText.dimensionName(key)).font(.subheadline.weight(.semibold))
          .foregroundStyle(RAIColors.primary)
        Spacer(minLength: 8)
        Text(d.hasRating ? ProductFormat.decimal(d.rating, digits: 1) : "待补充")
          .font(.system(.title3, design: .rounded, weight: .bold)).monospacedDigit()
          .foregroundStyle(d.hasRating ? RAIColors.primary : RAIColors.secondary)
      }
      Text(primary ?? (key == "sprint" ? "冲刺不设配速区间，完成冲刺测试后给出 90 秒速度" : "暂无"))
        .font(.subheadline.monospacedDigit())
        .foregroundStyle(primary == nil ? RAIColors.secondary : RAIColors.graphite)
        .fixedSize(horizontal: false, vertical: true)
        .accessibilityIdentifier("runningFitness.pace." + key)
      FitnessAbilityBar(rating: d.hasRating ? d.rating : nil).accessibilityHidden(true)
      if let band {
        Text(band.zone + " " + FiveZoneText.name(zone: band.zone, label: band.label) + (band.support == "supported" ? "" : " · 估计"))
          .font(.caption2).foregroundStyle(RAIColors.secondary)
      } else if key == "sprint" {
        Text(RunningFitnessText.dimensionStatus(d.status)).font(.caption2).foregroundStyle(RAIColors.secondary)
      } else {
        Text(RunningFitnessText.evidenceHint(key)).font(.caption2).foregroundStyle(RAIColors.secondary)
          .fixedSize(horizontal: false, vertical: true)
      }
      if key != "sprint", d.hasRating, let anchor = d.paceSecondsPerKm {
        Text(RunningFitnessText.dimensionAnchor(key) + " " + RunningFitnessText.pace(anchor) + "/km")
          .font(.caption2).foregroundStyle(RAIColors.secondary)
          .fixedSize(horizontal: false, vertical: true)
      }
    }
    .accessibilityElement(children: .combine)
    .accessibilityIdentifier("runningFitness.dimension." + key)
  }

  @ViewBuilder private var legacyBody: some View {
    let d = dimension.presentation(for: key)
    let zone = key == "sprint" && d.status == "lower_bound_only" ? nil : zone
    let pace = RunningFitnessText.zonePace(zone)
    VStack(alignment: .leading, spacing: 8) {
      HStack(alignment: .firstTextBaseline) {
        Text(RunningFitnessText.dimensionName(key)).font(.subheadline.weight(.semibold))
          .foregroundStyle(RAIColors.primary)
        Spacer(minLength: 8)
        Text(d.hasRating ? ProductFormat.decimal(d.rating, digits: 1) : "待补充")
          .font(.system(.title3, design: .rounded, weight: .bold)).monospacedDigit()
          .foregroundStyle(d.hasRating ? RAIColors.primary : RAIColors.secondary)
      }
      Text(pace ?? "配速区间待补充").font(.subheadline.monospacedDigit())
        .foregroundStyle(pace == nil ? RAIColors.secondary : RAIColors.graphite)
        .fixedSize(horizontal: false, vertical: true)
        .accessibilityIdentifier("runningFitness.pace." + key)
      FitnessAbilityBar(rating: d.hasRating ? d.rating : nil).accessibilityHidden(true)
      if let zone, pace != nil {
        Text(zone.name + " · " + RunningFitnessText.zoneSupport(zone))
          .font(.caption2).foregroundStyle(RAIColors.secondary)
          .fixedSize(horizontal: false, vertical: true)
      } else {
        Text(RunningFitnessText.evidenceHint(key)).font(.caption2).foregroundStyle(RAIColors.secondary)
          .fixedSize(horizontal: false, vertical: true)
      }
      if d.hasRating, let anchor = d.paceSecondsPerKm {
        Text(RunningFitnessText.dimensionAnchor(key) + " " + RunningFitnessText.pace(anchor) + "/km")
          .font(.caption2).foregroundStyle(RAIColors.secondary)
          .fixedSize(horizontal: false, vertical: true)
      } else if let lower = d.lowerBoundMPS {
        Text("日常跑已展示 " + RunningFitnessText.pace(lower.isFinite && lower > 0 ? 1000 / lower : nil) + "/km，尚非冲刺测试")
          .font(.caption2).foregroundStyle(RAIColors.secondary)
          .fixedSize(horizontal: false, vertical: true)
      }
      if key == "endurance", let retention = d.retention {
        Text("长跑效率保持 \(ProductFormat.decimal(retention * 100, digits: 1))%")
          .font(.caption2).foregroundStyle(RAIColors.secondary)
      }
    }.accessibilityElement(children: .combine)
      .accessibilityIdentifier("runningFitness.dimension." + key)
  }
}

private struct FitnessAbilityBar: View {
  let rating: Double?

  var body: some View {
    GeometryReader { geometry in
      ZStack(alignment: .leading) {
        Capsule()
          .fill(RAIChartStyle.track)
          .overlay {
            Capsule().strokeBorder(RAIColors.divider, lineWidth: 0.5)
          }
        if let rating, rating.isFinite {
          Capsule().fill(RAIChartStyle.accentBarGradient)
            .frame(width: geometry.size.width * max(0, min(1, rating / 100)))
        }
        HStack(spacing: 0) {
          ForEach(0..<5) { _ in
            Spacer(minLength: 0)
            Rectangle().fill(Color.white.opacity(0.62)).frame(width: 1.5)
          }
        }.padding(.trailing, geometry.size.width / 6)
      }
      .clipShape(Capsule())
    }.frame(height: 7)
  }
}

struct FitnessBasicMetricsCard: View {
  let metrics: [FitnessBasicMetric]
  @Environment(\.dynamicTypeSize) private var dynamicTypeSize

  var body: some View {
    VStack(alignment: .leading, spacing: 14) {
      CardHeading(title: "基础指标", icon: "waveform.path.ecg")
      if dynamicTypeSize.isAccessibilitySize {
        VStack(alignment: .leading, spacing: 10) {
          ForEach(metrics) { metric in
            metricView(metric)
          }
        }
      } else {
        HStack(alignment: .top, spacing: 10) {
          ForEach(metrics) { metric in
            metricView(metric, fillHeight: true)
          }
        }
        .fixedSize(horizontal: false, vertical: true)
      }
    }.padding(RAISpacing.cardPadding).frame(maxWidth: .infinity, alignment: .leading).raiGlass()
      .accessibilityIdentifier("runningFitness.basics")
  }

  private func metricView(_ metric: FitnessBasicMetric, fillHeight: Bool = false) -> some View {
    VStack(alignment: .leading, spacing: 4) {
      Text(metric.text).font(.system(.title2, design: .rounded, weight: .bold)).monospacedDigit()
        .foregroundStyle(RAIColors.primary)
        .lineLimit(1).minimumScaleFactor(0.75)
      Text(metric.unit).font(.caption2).foregroundStyle(RAIColors.secondary)
      Text(metric.title).font(.caption.weight(.semibold)).foregroundStyle(RAIColors.primary)
        .fixedSize(horizontal: false, vertical: true)
      Text(metric.note).font(.caption2).foregroundStyle(RAIColors.secondary).fixedSize(horizontal: false, vertical: true)
    }
    .padding(12)
    .frame(maxWidth: .infinity, maxHeight: fillHeight ? .infinity : nil, alignment: .topLeading)
    .raiInnerSurface(radius: RAIRadius.control)
    .accessibilityElement(children: .combine)
    .accessibilityIdentifier("runningFitness.basic." + metric.id)
  }
}

#Preview("基础指标 · 数据不足") {
  FitnessBasicMetricsCard(metrics: FitnessBasicMetric.metrics(snapshot: nil)).padding().raiScreen()
}

#Preview("跑力刻度") {
  VStack(spacing: 24) {
    FitnessScoreGauge(score: 61.9)
    FitnessScoreGauge(score: nil)
  }.padding().raiGlass().padding().raiScreen()
}
