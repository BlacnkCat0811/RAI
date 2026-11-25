import ProductCore
import SwiftUI
import SyncCore

/// Entry on the running-fitness page; the retest status shows when known.
struct FieldTestEntryCard: View {
  @Bindable var model: ProductModel
  var body: some View {
    NavigationLink {
      FieldTestCenterView(model: model)
    } label: {
      RAIRowLabel(title: "跑步能力测试", icon: "stopwatch", detail: detail)
    }.buttonStyle(RAIPressStyle()).accessibilityIdentifier("fieldTest.entry")
  }
  private var detail: String {
    guard let g = model.fieldTestGuide else { return "30 分钟计时跑，校准阈值配速与阈值心率" }
    let due = FieldTestText.due(g.due, days: g.daysSinceLast)
    return due.isEmpty ? "30 分钟计时跑，校准阈值配速与阈值心率" : due
  }
}

/// Home: a synced run that looks like today's test, or a due retest.
struct FieldTestHomeCards: View {
  @Bindable var model: ProductModel
  @State private var confirming: FieldTestConfirmation?
  var body: some View {
    Group {
      // Keep the presenting card alive while confirmation clears the intent;
      // its sheet must remain mounted to show the recomputed result.
      if let id = model.fieldTestCandidateID ?? confirming?.id {
        let protocolID = confirming?.protocolID ?? model.fieldTestIntent?.protocol ?? FieldTestProtocol.tt30
        Button { confirming = FieldTestConfirmation(id: id, protocolID: protocolID) } label: {
          RAIRowLabel(title: "检测到" + FieldTestProtocol.name(protocolID), icon: "checkmark.seal", detail: "查看实跑主段和测试状态")
        }.buttonStyle(RAIPressStyle()).accessibilityIdentifier("fieldTest.candidate")
      } else if let g = model.fieldTestGuide, g.due == "due" || g.due == "overdue" || g.due == "never" {
        NavigationLink {
          FieldTestCenterView(model: model)
        } label: {
          RAIRowLabel(title: g.due == "never" ? "做一次测试校准阈值配速" : "该做能力测试了", icon: "stopwatch", detail: FieldTestText.due(g.due, days: g.daysSinceLast))
        }.buttonStyle(RAIPressStyle()).accessibilityIdentifier("fieldTest.due")
      }
    }
    .sheet(item: $confirming) { ref in
      NavigationStack { FieldTestConfirmView(model: model, workoutID: ref.id, protocolID: ref.protocolID) }.raiSheet()
    }
  }
}

private struct FieldTestConfirmation: Identifiable {
  let id: String
  let protocolID: String
}

struct FieldTestCenterView: View {
  @Bindable var model: ProductModel
  @State private var protocolID = FieldTestProtocol.tt30
  @State private var message: String?
  @State private var preview: WatchPreviewRequest?
  @State private var distance = 10_000.0
  @State private var minutes = ""
  @State private var seconds = ""
  @State private var scheduling = false
  @State private var schedulingBusy = false
  @State private var cancelling = false
  @State private var planDate = Date()

  private var guide: FieldTestGuide? { model.fieldTestGuides[protocolID] }
  private var scheduleDateRange: ClosedRange<Date> {
    let cal = model.fieldTestCalendar
    let today = cal.startOfDay(for: Date())
    let cap = cal.date(byAdding: .day, value: 13, to: today) ?? today
    let parts = (model.data.sessions.map(\.date).max() ?? "").split(separator: "-").compactMap { Int($0) }
    let last = parts.count == 3 ? cal.date(from: DateComponents(year: parts[0], month: parts[1], day: parts[2])) : nil
    return today...max(today, min(last ?? cap, cap))
  }

  var body: some View {
    ScrollView {
      VStack(alignment: .leading, spacing: 16) {
        Picker("测试", selection: $protocolID) {
          ForEach(FieldTestProtocol.all, id: \.self) { Text(FieldTestProtocol.name($0)).tag($0) }
        }.pickerStyle(.segmented).accessibilityIdentifier("fieldTest.protocol")
        intro
        if let error = model.fieldTestError, guide == nil {
          EmptyCard(title: "能力测试暂不可用", detail: error)
        }
        if let g = guide {
          status(g)
          pacing(g)
          if g.pacing.basis != "state" { recentInput }
          steps(g)
          actions
        } else if model.fieldTestLoading {
          ProgressView().frame(maxWidth: .infinity)
        }
        history
      }.raiPagePadding()
    }.scrollDismissesKeyboard(.interactively)
      .raiKeyboardDoneToolbar()
      .navigationTitle("能力测试").navigationBarTitleDisplayMode(.inline).raiScreen(.dusk)
      .refreshable { await model.loadFieldTests(protocol: protocolID) }
      .task(id: protocolID) { await model.loadFieldTests(protocol: protocolID) }
      .sheet(isPresented: $scheduling) { scheduleSheet.raiSheet() }
      .watchWorkoutPreview($preview)
      .accessibilityIdentifier("screen.fieldTest")
  }

  private var intro: some View {
    VStack(alignment: .leading, spacing: 8) {
      CardHeading(title: FieldTestProtocol.name(protocolID), icon: "stopwatch")
      Text(FieldTestText.intro(protocolID))
        .font(.subheadline).foregroundStyle(RAIColors.secondary).fixedSize(horizontal: false, vertical: true)
    }.padding(20).frame(maxWidth: .infinity, alignment: .leading).raiGlass(.light)
  }

  private func status(_ g: FieldTestGuide) -> some View {
    VStack(alignment: .leading, spacing: 8) {
      let due = FieldTestText.due(g.due, days: g.daysSinceLast, protocol: protocolID)
      if !due.isEmpty { Text(due).font(.subheadline.weight(.semibold)).foregroundStyle(RAIColors.primary) }
      if g.checks.isEmpty {
        Label("今天的准备检查没有发现问题", systemImage: "checkmark.circle").font(.caption).foregroundStyle(RAIColors.graphite)
      }
      ForEach(g.checks) { c in
        Label(FieldTestText.check(c.code), systemImage: "exclamationmark.triangle").font(.caption).foregroundStyle(RAIColors.primary)
          .fixedSize(horizontal: false, vertical: true)
      }
      Text("场地：室外平路、少红绿灯；气温 5–25℃；跑步机记录不计成绩。").font(.caption).foregroundStyle(RAIColors.secondary)
        .fixedSize(horizontal: false, vertical: true)
    }.padding(20).frame(maxWidth: .infinity, alignment: .leading).raiGlass()
  }

  private func pacing(_ g: FieldTestGuide) -> some View {
    VStack(alignment: .leading, spacing: 10) {
      CardHeading(title: "配速建议", icon: "speedometer")
      Text(FieldTestText.pacingBasis(g.pacing.basis)).font(.caption).foregroundStyle(RAIColors.secondary)
      if g.pacing.targetSpeedMPS != nil {
        if protocolID == FieldTestProtocol.speed6 {
          row("6 分钟目标", FieldTestText.paceRange(g.pacing.targetSpeedRange) + "/km")
          Text("从一开始就按目标配速均匀跑，最后 1 分钟有余力再加速。这是配速带，不是成绩保证。")
            .font(.caption).foregroundStyle(RAIColors.secondary).fixedSize(horizontal: false, vertical: true)
        } else {
          row("前 5 分钟", FieldTestText.pace(speed: g.pacing.startSpeedMPS) + "/km")
          row("30 分钟目标", FieldTestText.paceRange(g.pacing.targetSpeedRange) + "/km")
          Text("第 5–20 分钟按目标配速，最后 10 分钟有余力再加速。宁可前慢后快，不要前快后崩。这是配速带，不是成绩保证。")
            .font(.caption).foregroundStyle(RAIColors.secondary).fixedSize(horizontal: false, vertical: true)
        }
      } else {
        Text("按“能坚持 \(FieldTestText.minutes(g.protocol.mainSegmentSeconds))的最大均匀努力”完成：吃力但可控。输入一次近期成绩可以得到配速建议。")
          .font(.subheadline).foregroundStyle(RAIColors.primary).fixedSize(horizontal: false, vertical: true)
      }
    }.padding(20).frame(maxWidth: .infinity, alignment: .leading).raiGlass(.prominent)
  }

  private var recentInput: some View {
    VStack(alignment: .leading, spacing: 10) {
      Text("8 周内的一次成绩（只用于这次配速建议，不会保存）").font(.caption).foregroundStyle(RAIColors.secondary)
      Picker("距离", selection: $distance) {
        Text("5K").tag(5_000.0)
        Text("10K").tag(10_000.0)
        Text("半马").tag(21_097.5)
      }.pickerStyle(.segmented)
      HStack {
        TextField("分", text: $minutes)
          .keyboardType(.numberPad)
          .textFieldStyle(.plain)
          .padding(.horizontal, 10)
          .padding(.vertical, 8)
          .raiInnerSurface(radius: RAIRadius.control)
        Text("分").foregroundStyle(RAIColors.secondary)
        TextField("秒", text: $seconds)
          .keyboardType(.numberPad)
          .textFieldStyle(.plain)
          .padding(.horizontal, 10)
          .padding(.vertical, 8)
          .raiInnerSurface(radius: RAIRadius.control)
        Text("秒").foregroundStyle(RAIColors.secondary)
      }
      Button("用这个成绩估计配速") {
        guard let m = Double(minutes), m > 0 else { return }
        let total = m * 60 + (Double(seconds) ?? 0)
        Task { await model.loadFieldTests(protocol: protocolID, recent: (distance, total)) }
      }.buttonStyle(RAISecondaryButtonStyle()).disabled(Double(minutes) == nil)
      if let error = model.fieldTestError, guide != nil {
        Label(error, systemImage: "exclamationmark.triangle.fill").font(.caption.weight(.semibold)).foregroundStyle(RAIColors.primary)
      }
    }.padding(20).frame(maxWidth: .infinity, alignment: .leading).raiGlass(.light)
  }

  private func steps(_ g: FieldTestGuide) -> some View {
    VStack(alignment: .leading, spacing: 8) {
      CardHeading(title: "步骤", icon: "list.number")
      row("热身", FieldTestText.minutes(g.protocol.warmupSeconds) + "，最后做 3–4 次 20 秒加速")
      row("主段", FieldTestText.minutes(g.protocol.mainSegmentSeconds) + "全力，中间不停、不走")
      row("放松", FieldTestText.minutes(g.protocol.cooldownSeconds) + "慢跑")
      Text("全部记在同一次跑步里。前一天不要做高强度训练。").font(.caption).foregroundStyle(RAIColors.secondary)
    }.padding(20).frame(maxWidth: .infinity, alignment: .leading).raiGlass(.light)
  }

  private var actions: some View {
    VStack(alignment: .leading, spacing: 10) {
      if let intent = model.fieldTestIntent {
        Text(intent.planID != nil
          ? "已生成手表训练。在预览里添加到 Apple Watch，然后在手表“体能训练”里开始；完成并同步后会自动识别。"
          : intent.trainingSession != nil && SyncModel.shared.watchSchedule.enabled
            ? "已安排在 \(intent.day)。测试当天会自动出现在 Apple Watch「体能训练」的日程中；完成并同步后会自动识别。"
            : "已记下 \(intent.day) 的\(FieldTestProtocol.name(intent.protocol))。完成并同步后会自动识别这次跑步。")
          .font(.subheadline).fixedSize(horizontal: false, vertical: true)
        if let plan = intent.planID, let g = model.fieldTestGuides[intent.protocol] {
          Button("再次打开手表训练预览") { preview = WatchPreviewRequest(id: plan, workout: g.watchWorkout) }
            .buttonStyle(RAISecondaryButtonStyle())
          Button("改为自己开“户外跑步”") { model.startFieldTestManually(protocol: intent.protocol) }
            .buttonStyle(RAISecondaryButtonStyle()).accessibilityIdentifier("fieldTest.manualFallback")
        }
        Button(cancelling ? "正在取消…" : (intent.trainingSession == nil ? "取消识别提醒" : "取消这次测试")) {
          cancelling = true
          Task {
            message = await model.cancelFieldTest()
            cancelling = false
          }
        }.buttonStyle(RAISecondaryButtonStyle()).disabled(cancelling)
      } else {
        RAIPrimaryButton(title: "发送到 Apple Watch", icon: "applewatch") {
          switch model.prepareFieldTestForWatch(protocol: protocolID) {
          case .success(let request):
            message = nil
            preview = request
          case .failure(let failure):
            message = failure.message
          }
        }.accessibilityIdentifier("fieldTest.sendToWatch")
        Button("我自己开“户外跑步”") { model.startFieldTestManually(protocol: protocolID) }.buttonStyle(RAISecondaryButtonStyle())
          .accessibilityIdentifier("fieldTest.manual")
        Button("安排到训练计划") {
          message = nil
          let range = scheduleDateRange
          planDate = min(model.fieldTestCalendar.date(byAdding: .day, value: 1, to: range.lowerBound) ?? range.lowerBound, range.upperBound)
          scheduling = true
        }.buttonStyle(RAISecondaryButtonStyle()).accessibilityIdentifier("fieldTest.schedule")
      }
      if let message { Text(message).font(.caption).foregroundStyle(RAIColors.primary).fixedSize(horizontal: false, vertical: true) }
    }.padding(20).frame(maxWidth: .infinity, alignment: .leading).raiGlass()
  }

  private var scheduleSheet: some View {
    NavigationStack {
      Form {
        Section {
          DatePicker("日期", selection: $planDate, in: scheduleDateRange, displayedComponents: .date)
            .environment(\.calendar, model.fieldTestCalendar)
            .environment(\.timeZone, model.fieldTestCalendar.timeZone)
            .disabled(schedulingBusy)
          Text("作为一节高强度课加入训练计划：计划会避开前后一天的其他高强度课，并把这节课计入当周训练量。").font(.caption).foregroundStyle(RAIColors.secondary)
        }.raiFormRow()
        if let message { Section { Label(message, systemImage: "exclamationmark.triangle.fill").font(.footnote.weight(.semibold)).foregroundStyle(RAIColors.primary) }.raiFormRow() }
      }
      .scrollContentBackground(.hidden)
      .listRowSeparatorTint(RAIColors.divider)
      .raiScreen()
      .tint(RAIColors.graphite)
      .navigationTitle("安排" + FieldTestProtocol.name(protocolID))
      .navigationBarTitleDisplayMode(.inline)
      .toolbar {
        ToolbarItem(placement: .cancellationAction) { Button("关闭") { scheduling = false }.disabled(schedulingBusy) }
        ToolbarItem(placement: .confirmationAction) {
          Button(schedulingBusy ? "正在加入…" : "加入计划") {
            schedulingBusy = true
            Task {
              defer { schedulingBusy = false }
              message = await model.scheduleFieldTest(protocol: protocolID, date: planDate)
              if message == nil || model.fieldTestIntent?.trainingSession != nil {
                scheduling = false
              }
            }
          }.disabled(schedulingBusy)
        }
      }
    }.presentationDetents([.medium]).interactiveDismissDisabled(schedulingBusy)
  }

  @ViewBuilder private var history: some View {
    if let tests = model.fieldTestHistory?.tests, !tests.isEmpty {
      VStack(alignment: .leading, spacing: 10) {
        CardHeading(title: "测试记录", icon: "clock.arrow.circlepath")
        ForEach(tests) { e in
          NavigationLink {
            FieldTestResultView(model: model, initialEntry: e)
          } label: {
            HStack {
              Text(e.day + " · " + FieldTestProtocol.name(e.protocol)).font(.subheadline.monospacedDigit()).foregroundStyle(RAIColors.primary)
              Spacer()
              Text(FieldTestText.status(e.status, updating: e.updating))
                .font(.caption.weight(e.status == "not_counted" ? .semibold : .regular))
                .foregroundStyle(e.status == "not_counted" ? RAIColors.primary : RAIColors.secondary)
              Image(systemName: "chevron.right").font(.caption).foregroundStyle(RAIColors.secondary)
            }.contentShape(Rectangle())
          }.buttonStyle(.plain)
        }
      }.padding(20).frame(maxWidth: .infinity, alignment: .leading).raiGlass(.light)
    }
  }

  private func row(_ title: String, _ value: String) -> some View {
    RAIFactRow(title: title, value: value)
  }
}

/// Confirms a synced run as a 30-minute time trial. The server suggests the
/// main segment; the stepper re-evaluates a chosen start on the server.
struct FieldTestConfirmView: View {
  @Bindable var model: ProductModel
  let workoutID: String
  let protocolID: String
  @Environment(\.dismiss) private var dismiss
  @State private var suggestion: FieldTestSuggestion?
  @State private var startMinute = 0
  @State private var error: String?
  @State private var busy = false
  @State private var selectedStart: Int?
  @State private var evaluatedStart: Int?
  @State private var confirmedActualBounds = false
  @State private var result: FieldTestEntry?

  var body: some View {
    Form {
      if let s = suggestion {
        let recorded = protocolID == FieldTestProtocol.tt30 && s.segment.recordedMain == true
        let manualTT30 = protocolID == FieldTestProtocol.tt30 && !recorded
        let start = recorded ? Int(s.segment.startOffsetSeconds.rounded()) : startMinute * 60
        let canSubmit = s.fits && !s.segment.invalid && s.segment.expectedStatus != "not_counted"
          && evaluatedStart == start && (!manualTT30 || confirmedActualBounds)
        Section("主段") {
          if recorded {
            LabeledContent("手表记录起点", value: RunningFitnessText.raceTime(s.segment.startOffsetSeconds))
            LabeledContent("主段时长", value: RunningFitnessText.raceTime(s.segment.durationSeconds))
          } else {
            Stepper("从第 \(startMinute) 分钟开始", value: $startMinute, in: 0...600)
            Text("第 \(startMinute)–\(startMinute + Int(FieldTestProtocol.mainSeconds(protocolID) / 60)) 分钟").foregroundStyle(RAIColors.secondary)
          }
          if manualTT30 && s.fits {
            Toggle("从所选起点连续完成了 30 分钟计时跑", isOn: $confirmedActualBounds)
          }
          Text(s.segment.checks.contains { $0.code == "test_main_incomplete" }
               ? "测试未完成"
               : FieldTestText.expected(s.segment.expectedStatus, protocol: protocolID)).font(.subheadline.weight(.semibold))
            .foregroundStyle(s.segment.invalid ? RAIColors.primary : RAIColors.graphite)
          if let v = s.segment.meanSpeedMPS {
            Text("主段平均配速 " + FieldTestText.pace(speed: v) + "/km").font(.caption).foregroundStyle(RAIColors.secondary)
          }
        }.raiFormRow()
        if !s.segment.checks.isEmpty {
          Section("检查") {
            ForEach(s.segment.checks) { c in
              VStack(alignment: .leading, spacing: 2) {
                Text(FieldTestText.check(c.code, protocol: protocolID)).font(.subheadline).foregroundStyle(RAIColors.primary)
                Text(FieldTestText.level(c.level)).font(.caption2).foregroundStyle(RAIColors.secondary)
              }
            }
          }.raiFormRow()
        }
        Section {
          Button(busy ? "正在提交…" : "确认为" + FieldTestProtocol.name(protocolID)) {
            busy = true
            error = nil
            Task {
              if let failure = await model.confirmFieldTest(workoutID, protocol: protocolID, startOffsetSeconds: start, confirmedActualBounds: manualTT30) {
                error = failure
              } else {
                result = model.fieldTestHistory?.tests.first { $0.workoutID == workoutID.lowercased() }
                if result == nil { dismiss() }
              }
              busy = false
            }
          }.disabled(busy || !canSubmit).buttonStyle(RAIFormButtonStyle()).accessibilityIdentifier("fieldTest.confirm")
          Button("保留为普通跑步") {
            model.dismissFieldTestCandidate(workoutID: workoutID)
            dismiss()
          }.buttonStyle(RAIFormButtonStyle())
        }.raiFormRow()
      } else if error == nil {
        Section { ProgressView() }.raiFormRow()
      }
      if let error { Section { Label(error, systemImage: "exclamationmark.triangle.fill").font(.footnote.weight(.semibold)).foregroundStyle(RAIColors.primary) }.raiFormRow() }
    }
    .scrollContentBackground(.hidden)
    .listRowSeparatorTint(RAIColors.divider)
    .raiScreen()
    .tint(RAIColors.graphite)
    .navigationTitle("确认" + FieldTestProtocol.name(protocolID))
    .navigationBarTitleDisplayMode(.inline)
      .toolbar { ToolbarItem(placement: .cancellationAction) { Button("关闭") { dismiss() } } }
      .task(id: selectedStart) { await load(selectedStart) }
      .onChange(of: startMinute) { old, new in
        guard suggestion?.segment.recordedMain != true else { return }
        guard suggestion != nil, evaluatedStart != new * 60 else { return }
        confirmedActualBounds = false
        evaluatedStart = nil
        selectedStart = new * 60
      }
      .onChange(of: confirmedActualBounds) { _, confirmed in
        if confirmed && suggestion?.segment.checks.contains(where: { $0.code == "test_main_confirmation_required" }) == true {
          selectedStart = startMinute * 60
        }
      }
      .navigationDestination(isPresented: Binding(get: { result != nil }, set: { if !$0 { result = nil } })) {
        if let result { FieldTestResultView(model: model, initialEntry: result) }
      }
  }

  private func load(_ start: Int?) async {
    evaluatedStart = nil
    let response = await model.fieldTestSuggestion(workoutID, protocol: protocolID, startOffsetSeconds: start)
    guard !Task.isCancelled else { return }
    switch response {
    case .success(let value):
      suggestion = value
      evaluatedStart = Int(value.segment.startOffsetSeconds.rounded())
      error = nil
      if start == nil { startMinute = Int(value.segment.startOffsetSeconds / 60) }
    case .failure(let failure):
      error = failure.message
    }
  }
}

struct FieldTestResultView: View {
  @Bindable var model: ProductModel
  let initialEntry: FieldTestEntry
  @State private var refreshError: String?
  private var entry: FieldTestEntry { model.fieldTestHistory?.tests.first { $0.id == initialEntry.id } ?? initialEntry }
  var body: some View {
    ScrollView {
      VStack(alignment: .leading, spacing: 16) {
        VStack(alignment: .leading, spacing: 8) {
          Text(entry.day).font(.headline).foregroundStyle(RAIColors.primary)
          Text(FieldTestText.status(entry.status, updating: entry.updating)).font(.subheadline.weight(.semibold))
            .foregroundStyle(entry.status == "not_counted" && !entry.updating ? RAIColors.primary : RAIColors.graphite)
          if entry.updating { Text("服务器正在按这次测试重算，结果会自动更新，也可以下拉刷新。").font(.caption).foregroundStyle(RAIColors.secondary) }
          let seg = entry.segment
          Text("主段：第 \(Int(seg.startOffsetSeconds / 60))–\(Int((seg.startOffsetSeconds + seg.durationSeconds) / 60)) 分钟").font(.caption).foregroundStyle(RAIColors.primary)
          if let v = seg.meanSpeedMPS { Text("平均配速 " + FieldTestText.pace(speed: v) + "/km").font(.caption).foregroundStyle(RAIColors.primary) }
          if let d = seg.distanceM { Text(String(format: "主段距离 %.2f 公里", d / 1000)).font(.caption).foregroundStyle(RAIColors.primary) }
          if let r = seg.halfSplitRatio { Text(String(format: "后半程 / 前半程速度 %.0f%%", r * 100)).font(.caption).foregroundStyle(RAIColors.primary) }
          Text(FieldTestProtocol.name(entry.protocol)).font(.caption).foregroundStyle(RAIColors.secondary)
          ForEach(seg.checks) { c in
            Label(FieldTestText.check(c.code, protocol: entry.protocol), systemImage: c.level == "invalid" ? "xmark.octagon" : "exclamationmark.triangle")
              .font(.caption).foregroundStyle(RAIColors.graphite).fixedSize(horizontal: false, vertical: true)
          }
        }.padding(20).frame(maxWidth: .infinity, alignment: .leading).raiGlass(.prominent)
        compare
        if let refreshError { Label(refreshError, systemImage: "exclamationmark.triangle.fill").font(.caption.weight(.semibold)).foregroundStyle(RAIColors.primary) }
      }.raiPagePadding()
    }.navigationTitle("测试结果").navigationBarTitleDisplayMode(.inline).raiScreen(.dusk)
      .accessibilityIdentifier("screen.fieldTestResult")
      .refreshable { refreshError = await model.refreshFieldTestHistory() }
      .task(id: entry.effortID) {
        for _ in 0..<16 {
          guard entry.updating, !Task.isCancelled else { return }
          do { try await Task.sleep(for: .seconds(15)) } catch { return }
          refreshError = await model.refreshFieldTestHistory()
        }
      }
  }

  private var compare: some View {
    VStack(alignment: .leading, spacing: 10) {
      CardHeading(title: "测前 → 测后", icon: "arrow.right.circle")
      if entry.protocol == FieldTestProtocol.speed6 {
        line("速度能力（v6）", entry.before.map { RunningFitnessText.pace($0.speedPaceSecondsPerKm) }, entry.after.map { RunningFitnessText.pace($0.speedPaceSecondsPerKm) })
      } else {
        line("阈值配速", entry.before.map { RunningFitnessText.pace($0.thresholdPaceSecondsPerKm) }, entry.after.map { RunningFitnessText.pace($0.thresholdPaceSecondsPerKm) })
        line("阈值心率", entry.before.map { FieldTestText.thresholdHeartRate($0) }, entry.after.map { FieldTestText.thresholdHeartRate($0) })
      }
      line("5K 预测", entry.before.map { RunningFitnessText.raceTime($0.prediction("5k")?.seconds) }, entry.after.map { RunningFitnessText.raceTime($0.prediction("5k")?.seconds) })
      line("10K 预测", entry.before.map { RunningFitnessText.raceTime($0.prediction("10k")?.seconds) }, entry.after.map { RunningFitnessText.raceTime($0.prediction("10k")?.seconds) })
      if entry.protocol == FieldTestProtocol.speed6 {
        line("无氧耐力区间（Z5）", entry.before.map { RunningFitnessText.zonePace($0.z5) ?? "--" }, entry.after.map { RunningFitnessText.zonePace($0.z5) ?? "--" })
      } else {
        line("阈值区间（Z4）", entry.before.map { RunningFitnessText.zonePace($0.z4) ?? "--" }, entry.after.map { RunningFitnessText.zonePace($0.z4) ?? "--" })
      }
      Text("测前取开跑前一天结束时的状态，测后取完跑当天的状态。" + (entry.before?.replayed == true ? "开跑前一天没有已发布结果，测前按当时的数据重新计算，不含阈值心率。" : ""))
        .font(.caption).foregroundStyle(RAIColors.secondary).fixedSize(horizontal: false, vertical: true)
    }.padding(20).frame(maxWidth: .infinity, alignment: .leading).raiGlass()
  }

  private func line(_ title: String, _ before: String?, _ after: String?) -> some View {
    RAIFactRow(title: title, value: (before ?? "--") + " → " + (after ?? (entry.updating ? "更新中" : "--")))
  }
}
