import ProductCore
import SwiftUI
import SyncCore

struct ExecutionView: View {
  @Bindable var model: ProductModel
  @State private var candidates = false
  @State private var currentStep = 0
  var session: ProductSession { ProductSession(model.execution["snapshot"]) }
  var body: some View {
    ScrollView {
      VStack(alignment: .leading, spacing: 20) {
        VStack(alignment: .leading, spacing: 14) {
          RAITag(text: statusText(model.execution.string("status")), tone: .emphasis)
          Text(session.title).font(RAITypography.pageTitle)
            .foregroundStyle(RAIColors.primary)
          Text(prescription(session)).font(.title2).monospacedDigit().foregroundStyle(RAIColors.primary)
          Text("本次训练内容").font(.caption).foregroundStyle(RAIColors.secondary)
          if model.execution.string("status") == "started" {
            TimelineView(.periodic(from: .now, by: 1)) { context in
              Text(elapsed(at: context.date)).font(
                .system(.largeTitle, design: .rounded, weight: .bold)
              ).monospacedDigit().foregroundStyle(RAIColors.primary)
            }
            Text("计时仅供参考，实际数据以手表记录为准。").font(.caption).foregroundStyle(RAIColors.secondary)
          }
        }.padding(24).frame(maxWidth: .infinity, alignment: .leading).raiGlass(.prominent, radius: RAIRadius.sheetHero)
        let steps = session.raw["steps"].list
        if !steps.isEmpty && model.execution.string("status") == "started" {
          let index = min(currentStep, steps.count - 1)
          let step = steps[index]
          VStack(alignment: .leading, spacing: 12) {
            Text("当前步骤").font(.subheadline).foregroundStyle(RAIColors.secondary)
            Text(stepTitle(step.string("kind"))).font(.title.bold()).foregroundStyle(RAIColors.primary)
            Text(
              "目标 \(ProductFormat.duration(step.number("durationS"))) · 自感用力 \(Int(step.number("effort") ?? 0))"
            ).monospacedDigit().foregroundStyle(RAIColors.primary)
            if index + 1 < steps.count {
              Button("下一步：" + stepTitle(steps[index + 1].string("kind"))) {
                currentStep += 1
                UserDefaults.standard.set(
                  currentStep, forKey: "executionStep:" + model.execution.string("executionID"))
              }.buttonStyle(RAISecondaryButtonStyle())
            }
          }.padding(22).frame(maxWidth: .infinity, alignment: .leading).raiGlass()
        }
        if !steps.isEmpty {
          let indexedSteps = steps.enumerated().map { (id: "\($0.offset)-\($0.element.string("kind"))", index: $0.offset, step: $0.element) }
          VStack(alignment: .leading, spacing: 12) {
            CardHeading(title: "训练步骤", icon: "list.number")
            ForEach(indexedSteps, id: \.id) { item in
              Text(
                "\(item.index+1). \(stepTitle(item.step.string("kind"))) · \(ProductFormat.duration(item.step.number("durationS"))) · 自感用力 \(Int(item.step.number("effort") ?? 0))"
              ).foregroundStyle(RAIColors.primary)
              if let count = item.step.number("repeats"), count > 0 {
                Text("\(Int(count)) 次，每次恢复 \(ProductFormat.duration(item.step.number("recoveryS")))")
                  .font(.caption).foregroundStyle(RAIColors.secondary)
              }
            }
          }.padding(22).frame(maxWidth: .infinity, alignment: .leading).raiGlass(.light)
        }
        if model.execution.string("status") == "started" {
          RAIPrimaryButton(title: "完成训练", icon: "checkmark") {
            Task { await model.changeExecution("complete") }
          }.disabled(model.loading).accessibilityIdentifier("execution.complete")
        }
        if model.execution.string("status") == "completed" {
          if model.execution.string("workoutID").isEmpty {
            EmptyCard(title: "关联跑步记录", detail: "跑步同步后，选择这次训练对应的记录，就能看到完成情况。", icon: "link")
            Button("选择跑步记录") { candidates = true }.buttonStyle(RAISecondaryButtonStyle()).accessibilityIdentifier("execution.associate")
          }
          FeedbackCard(feedback: model.execution["feedback"].list.last ?? .null)
        }
        Button("刷新", systemImage: "arrow.clockwise") {
          Task { await model.refreshExecution() }
        }.buttonStyle(RAISecondaryButtonStyle()).accessibilityIdentifier("execution.refresh")
        if let error = model.error { RAINotice(text: error) }
      }.raiPagePadding()
    }.navigationTitle("训练").navigationBarTitleDisplayMode(.inline).raiScreen(.forest).task {
      await model.refreshExecution()
      // The step is saved on every advance; pick it up again after a relaunch.
      currentStep = UserDefaults.standard.integer(
        forKey: "executionStep:" + model.execution.string("executionID"))
    }.sheet(isPresented: $candidates) {
      NavigationStack {
        ScrollView {
          LazyVStack(spacing: 12) {
            Text("选择这次训练对应的跑步").font(.footnote).foregroundStyle(RAIColors.secondary)
            ForEach(model.data.workouts) { w in
              Button {
                Task {
                  await model.changeExecution("associate", workout: w.id)
                  if !model.execution.string("workoutID").isEmpty { candidates = false }
                }
              } label: {
                VStack(alignment: .leading, spacing: 8) {
                  ActivityRow(workout: w)
                  Text("选择这条").font(.caption.weight(.semibold)).foregroundStyle(RAIColors.primary)
                }.padding(18).frame(maxWidth: .infinity, alignment: .leading).raiGlass(.light)
              }.buttonStyle(RAIPressStyle()).accessibilityIdentifier("associate.candidate")
            }
            if !model.data.next.isEmpty {
              Button {
                Task { await model.loadMore() }
              } label: {
                HStack(spacing: 8) {
                  if model.loadingMoreWorkouts { ProgressView().controlSize(.small) }
                  Text(model.loadingMoreWorkouts ? "正在加载…" : "加载更多")
                }
              }
              .buttonStyle(RAISecondaryButtonStyle())
              .disabled(model.loadingMoreWorkouts)
            }
            if model.data.workouts.isEmpty { Text("还没有已同步的跑步记录。").foregroundStyle(RAIColors.secondary) }
          }.raiPagePadding()
        }.raiScreen().navigationTitle("关联跑步").navigationBarTitleDisplayMode(.inline)
          .toolbar { ToolbarItem(placement: .cancellationAction) { Button("关闭") { candidates = false } } }
      }.raiSheet()
    }.accessibilityIdentifier("screen.execution")
  }
  private static let fractionalISOFormatter: ISO8601DateFormatter = {
    let f = ISO8601DateFormatter()
    f.formatOptions = [.withInternetDateTime, .withFractionalSeconds]
    return f
  }()
  private static let plainISOFormatter = ISO8601DateFormatter()
  func elapsed(at date: Date) -> String {
    let raw = model.execution.string("startedAt")
    let start = Self.fractionalISOFormatter.date(from: raw) ?? Self.plainISOFormatter.date(from: raw)
    return ProductFormat.duration(start.map { max(0, date.timeIntervalSince($0)) })
  }
}
struct FeedbackCard: View {
  let feedback: JSON
  @Environment(\.dynamicTypeSize) private var typeSize
  var body: some View {
    VStack(alignment: .leading, spacing: 14) {
      CardHeading(title: "训练反馈", icon: "checkmark.circle")
      Text(feedbackStatus(feedback.string("status"))).font(.subheadline)
        .foregroundStyle(RAIColors.secondary)
      LazyVGrid(
        columns: [GridItem(.adaptive(minimum: typeSize.isAccessibilitySize ? 280 : 120))],
        alignment: .leading, spacing: 18
      ) {
        item("计划距离", ProductFormat.distance(feedback["distance"].number("planned")) + " 公里")
        item("实际距离", ProductFormat.distance(feedback["distance"].number("actual")) + " 公里")
        item(
          "距离完成度",
          ProductFormat.decimal(feedback["distance"].number("ratio").map { $0 * 100 }) + "%")
        item("训练负荷", ProductFormat.decimal(feedback.number("actualLoad")))
        item("计划时长", ProductFormat.duration(feedback["duration"].number("planned")))
        item("实际时长", ProductFormat.duration(feedback["duration"].number("actual")))
      }
      Text("缺少的数值会在跑步分析完成后补上。").font(.caption).foregroundStyle(RAIColors.secondary)
    }.padding(22).frame(maxWidth: .infinity, alignment: .leading).raiGlass().accessibilityIdentifier("feedback.card")
  }
  func item(_ title: String, _ value: String) -> some View {
    VStack(alignment: .leading, spacing: 5) {
      Text(title).font(.caption).foregroundStyle(RAIColors.secondary)
        .fixedSize(horizontal: false, vertical: true)
      Text(value).font(.title3.bold()).monospacedDigit().foregroundStyle(RAIColors.primary)
        .fixedSize(horizontal: false, vertical: true)
    }.frame(maxWidth: .infinity, alignment: .leading)
  }
}

func feedbackStatus(_ status: String) -> String {
  [
    "completed": "已完成，等待跑步数据", "under_target": "低于计划", "on_target": "达到计划", "over_target": "高于计划",
    "mixed": "距离与时长表现不同", "skipped": "已跳过",
  ][status] ?? "等待分析"
}
