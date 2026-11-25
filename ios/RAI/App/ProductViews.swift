import Charts
import ProductCore
import SwiftUI
import SyncCore

struct ProductTabs: View {
  @State private var model = ProductModel()
  @Bindable var sync: SyncModel
  @State private var tab = 0
  @Environment(\.scenePhase) private var phase
  var body: some View {
    TabView(selection: $tab) {
      Tab("首页", systemImage: "house.fill", value: 0) {
        NavigationStack { HomeView(model: model, sync: sync, tab: $tab) }
      }
      Tab("运动", systemImage: "figure.run", value: 1) {
        NavigationStack { ActivitiesView(model: model) }
      }
      Tab("训练", systemImage: "list.bullet.clipboard", value: 2) {
        NavigationStack { TrainingView(model: model) }
      }
      Tab("统计", systemImage: "chart.bar.xaxis", value: 3) {
        NavigationStack { StatisticsView(model: model) }
      }
      Tab("我的", systemImage: "person.crop.circle", value: 4) {
        NavigationStack { ProfileView(model: model, sync: sync) }
      }
    }.tint(RAIColors.primary)
      .task { await model.refresh() }
      .onChange(of: sync.connectionRevision) { _, _ in model = ProductModel(); Task { await model.refresh() } }
      // Midnight with the App open: today's card, date strip and start
      // button move to the new day.
      .onReceive(NotificationCenter.default.publisher(for: .NSCalendarDayChanged)) { _ in
        Task { await model.refresh() }
      }
      .onChange(of: phase) { _, value in
        if value == .active { Task { await model.sceneBecameActive(lastUploadAt: sync.lastUploadAt) } }
      }
      // No fixed polling. After a fresh upload, refresh with back-off until the
      // server shows it; the task is cancelled if another upload lands or the
      // tabs go away.
      .task(id: sync.lastUploadAt) {
        guard let uploadedAt = sync.lastUploadAt else { return }
        await model.followUpload(at: uploadedAt)
      }
  }
}
struct HomeView: View {
  @Bindable var model: ProductModel
  @Bindable var sync: SyncModel
  @Binding var tab: Int
  @Namespace private var hero
  @State private var selectedSession: ProductSession?
  @Environment(\.dynamicTypeSize) private var typeSize
  @Environment(\.accessibilityReduceMotion) private var reduced
  @AppStorage("healthAuthorizationRequested") private var healthAuthorizationRequested = false
  var body: some View {
    ScrollView {
      VStack(spacing: RAISpacing.cardGap) {
        greeting.padding(.bottom, 8)
        if needsSetup {
          SetupCard(model: model, sync: sync, connected: sync.activeSessionID != nil, authorized: authorized)
        }
        if connected {
          if let session = model.data.todaySession {
            Button {
              selectedSession = session
            } label: {
              TodayTrainingStrip(session: session, startable: model.canStart(session))
            }.buttonStyle(RAIPressStyle()).matchedTransitionSource(id: session.id, in: hero)
              .accessibilityIdentifier("home.hero")
          } else if model.data.plan == .null {
            Button { tab = 2 } label: {
              RAIRowLabel(title: "今日训练", icon: "figure.run", detail: "还没有训练计划，去「训练」创建一个。")
            }.buttonStyle(RAIPressStyle())
          }
          if let athlete = model.data.athlete, athlete.supportsPresentation {
            HomeMetricGrid(model: model, snapshot: athlete)
              .accessibilityElement(children: .contain).accessibilityIdentifier("model.home.active")
            FieldTestHomeCards(model: model)
          } else {
            NavigationLink {
              AnalysisView(model: model)
            } label: {
              EmptyCard(title: "运动模型", detail: athleteAbsenceDetail(model.data), icon: "waveform.path.ecg")
            }.buttonStyle(RAIPressStyle()).accessibilityIdentifier("home.status")
          }
          if let athlete = model.data.athlete, athlete.supportsPresentation {
            NavigationLink {
              TrainingLoadDetailView(model: model)
            } label: {
              HomeLoadCard(overview: model.data.overview, load: athlete.trainingLoad, points: model.trainingLoadPoints)
            }.buttonStyle(RAIPressStyle()).accessibilityIdentifier("home.load")
            if let window = athlete.loadFocus?.presentationValue?.windows.max(by: { $0.windowDays < $1.windowDays }) {
              HomeLoadFocusCard(window: window)
            }
          }
          VStack(alignment: .leading, spacing: 14) {
            HStack {
              CardHeading(title: "最近运动", icon: "clock")
              Spacer()
              Button { tab = 1 } label: {
                Text("全部")
                  .font(.caption.weight(.semibold))
                  .foregroundStyle(RAIColors.primary)
                  .padding(.horizontal, 12)
                  .padding(.vertical, 6)
                  .raiInteractiveGlass(in: Capsule())
                  .frame(minWidth: 44, minHeight: 44, alignment: .trailing)
                  .contentShape(Rectangle())
              }.buttonStyle(RAIPressStyle())
            }
            if let workout = model.data.workouts.first {
              NavigationLink {
                WorkoutDetail(model: model, workout: workout)
              } label: {
                HomeRecentWorkoutCard(workout: workout, route: model.homeRoutes[workout.id] ?? (model.previewOnly ? [] : nil))
              }.buttonStyle(RAIPressStyle()).accessibilityIdentifier("home.recent")
                .task(id: workout.id) { await model.loadHomeRoute(workout) }
            } else {
              Text("还没有已同步的跑步记录").font(.subheadline).foregroundStyle(RAIColors.secondary)
            }
          }.padding(RAISpacing.cardPadding).frame(maxWidth: .infinity, alignment: .leading).raiGlass()
          AthleteRefreshNotice(snapshot: model.data)
        }
        // Only the very first load shows a spinner; later refreshes are silent.
        if model.loading && model.data.workouts.isEmpty && model.data.athlete == nil {
          ProgressView("正在更新").font(.caption)
        }
        if let error = model.error {
          RAINotice(text: error).accessibilityIdentifier("product.error")
        }
      }.raiPagePadding()
    }.raiTabScreen(.home).refreshable { await model.refresh(); await model.loadTrainingLoadHistory() }
      .task(id: model.data.athlete?.assignment.version) { await model.loadTrainingLoadHistory() }
      .navigationDestination(item: $selectedSession) { session in
        SessionDetail(model: model, session: session, effective: model.data.effective).modifier(
          RAIDetailTransition(id: session.id, namespace: hero))
      }
      .accessibilityIdentifier("screen.home")
  }
  /// HealthKit never reveals whether read access was granted, only that the
  /// request was made; `authorization` changes when the user asks in-app.
  private var authorized: Bool {
    sync.authorization != "尚未请求" || healthAuthorizationRequested
  }
  private var needsSetup: Bool { !model.previewOnly && (sync.activeSessionID == nil || !authorized) }
  private var connected: Bool { sync.activeSessionID != nil || model.previewOnly }
  private var greeting: some View {
    Group {
      if typeSize.isAccessibilitySize {
        VStack(alignment: .leading, spacing: 12) {
          identity
          syncBadge
        }.frame(maxWidth: .infinity, alignment: .leading)
      } else {
        HStack(spacing: 12) {
          identity
          Spacer(minLength: 2)
          syncBadge
        }
      }
    }
  }
  private var identity: some View {
    HStack(alignment: .center, spacing: 12) {
      VStack(alignment: .leading, spacing: 2) {
        Text(HomeDates.header.string(from: Date())).font(.subheadline).foregroundStyle(RAIColors.secondary)
        Text("今天").font(RAITypography.pageTitle).foregroundStyle(RAIColors.primary)
          .accessibilityAddTraits(.isHeader)
      }
    }
  }
  private var syncBadge: some View {
    let badge = syncBadgeState
    let attention = badge == .attention
    return NavigationLink {
      WorkoutSyncView(model: sync)
    } label: {
      VStack(spacing: 3) {
        if badge == .syncing {
          ProgressView().controlSize(.mini).tint(RAIColors.graphite)
        } else {
          Image(systemName: attention ? "exclamationmark.icloud" : "cloud")
            .font(.subheadline.weight(.medium))
        }
        Text(badge.text).font(.caption2.weight(attention ? .semibold : .regular))
      }
      .foregroundStyle(attention ? RAIColors.primary : RAIColors.graphite)
      .padding(.horizontal, 12)
      .padding(.vertical, 8)
      .frame(minWidth: 44, minHeight: 44)
      .raiInteractiveGlass(in: Capsule(), tone: attention ? .highlighted : .neutral)
    }.buttonStyle(RAIPressStyle()).accessibilityIdentifier("home.sync")
  }
  private var syncBadgeState: ProductSyncBadge {
    ProductSyncBadge.resolve(
      busy: sync.busy,
      hasError: sync.error != nil,
      hasFailedResult: sync.workoutResults.values.contains { $0.state == .failed },
      hasSucceededResult: sync.workoutResults.values.contains { $0.state == .succeeded },
      lastUploadAt: sync.lastUploadAt,
      pendingChanges: sync.pendingChanges
    )
  }
}
/// First-run guide: the three things needed before the app shows anything.
struct SetupCard: View {
  var model: ProductModel? = nil
  @Bindable var sync: SyncModel
  let connected: Bool, authorized: Bool
  @State private var hasMaxHR = false
  var body: some View {
    VStack(alignment: .leading, spacing: 16) {
      VStack(alignment: .leading, spacing: 4) {
        Text("开始使用").font(.system(.title2, design: .rounded, weight: .bold)).foregroundStyle(RAIColors.primary)
        Text("完成下面几步，RAI 就能读取你的跑步并给出分析。").font(.subheadline)
          .foregroundStyle(RAIColors.secondary)
      }
      step(1, "连接你的服务器", connected ? "已连接" : "粘贴带 token 的服务器地址，或分别填写地址与令牌。", done: connected)
      step(2, "授权读取健康数据", authorized ? "已请求授权" : "只读取跑步、心率和睡眠，不会写入。", done: authorized)
      if let model, connected {
        NavigationLink {
          HeartRateSettingsView(model: model)
        } label: {
          step(3, "填写最大心率", hasMaxHR ? "已填写" : "用于计算训练负荷和心率区间，点此前往填写。", done: hasMaxHR, optional: true)
        }.buttonStyle(RAIPressStyle())
      } else {
        step(3, "填写最大心率", "在「我的 → 静息与最大心率」填写，用于计算训练负荷。", done: hasMaxHR, optional: true)
      }
      if !connected {
        NavigationLink {
          SyncView(model: sync)
        } label: {
          Label("去连接", systemImage: "link")
            .font(.headline).frame(maxWidth: .infinity).padding(.vertical, 16)
            .foregroundStyle(RAIColors.onDark)
            .raiInteractiveGlass(in: Capsule(), tone: .dark)
        }.buttonStyle(RAIPressStyle()).accessibilityIdentifier("setup.connect")
      } else if !authorized {
        RAIPrimaryButton(title: "授权读取健康数据", icon: "heart.text.square") {
          sync.authorize()
        }.disabled(sync.busy).accessibilityIdentifier("setup.authorize")
      }
    }.padding(RAISpacing.cardPaddingLarge).frame(maxWidth: .infinity, alignment: .leading).raiGlass(.prominent)
      .task(id: connected) {
        guard connected, let model else { hasMaxHR = false; return }
        let (response, _, _) = await model.loadHRSettingsV3()
        let maxHR = response?["savedHRSettings"]["maxHR"].number("value") ?? response?["hrReference"].number("maxHR")
        hasMaxHR = maxHR != nil
      }
      .accessibilityIdentifier("home.setup")
  }
  private func step(_ index: Int, _ title: String, _ detail: String, done: Bool, optional: Bool = false) -> some View {
    HStack(alignment: .top, spacing: 12) {
      ZStack {
        if done {
          RAIDarkGlassSurface(shape: Circle())
          Image(systemName: "checkmark").font(.caption.weight(.bold)).foregroundStyle(RAIColors.onDark)
        } else {
          Circle()
            .fill(RAIColors.glassLevel1Top)
            .overlay {
              Circle()
                .strokeBorder(
                  LinearGradient(
                    colors: [RAIColors.glassHighlightTop, RAIColors.glassEdgeBottom],
                    startPoint: .topLeading,
                    endPoint: .bottomTrailing
                  ),
                  lineWidth: 0.8
                )
            }
          Text("\(index)").font(.caption.weight(.bold)).foregroundStyle(RAIColors.graphite)
        }
      }.frame(width: 26, height: 26).accessibilityHidden(true)
      VStack(alignment: .leading, spacing: 2) {
        RAIFlowLayout(spacing: 6, lineSpacing: 4) {
          Text(title).font(.subheadline.weight(.semibold)).foregroundStyle(RAIColors.primary)
          if optional && !done {
            RAITag(text: "可选", tone: .neutral)
          }
        }
        Text(detail).font(.caption).foregroundStyle(RAIColors.secondary)
          .multilineTextAlignment(.leading)
          .fixedSize(horizontal: false, vertical: true)
      }
    }.accessibilityElement(children: .combine)
      .accessibilityValue(done ? "已完成" : (optional ? "可选" : "未完成"))
  }
}
func prescription(_ s: ProductSession) -> String {
  if s.type == "REST" { return "给身体一点恢复时间" }
  var parts: [String] = []
  // Adaptive sessions are prescribed by time; the distance is an estimate
  // from the pace zone. A race stays distance-first.
  if !s.focus.isEmpty && s.type != "RACE" {
    if s.duration > 0 { parts.append(ProductFormat.decimal(s.duration / 60) + " 分钟") }
    if s.distance > 0 { parts.append("约 " + ProductFormat.distance(s.distance) + " 公里") }
    return parts.joined(separator: " · ")
  }
  if s.distance > 0 { parts.append(ProductFormat.distance(s.distance) + " 公里") }
  if s.duration > 0 { parts.append(ProductFormat.decimal(s.duration / 60) + " 分钟") }
  return parts.joined(separator: " · ")
}
/// Why there is no athlete model yet, in terms of what the runner can do.
func athleteAbsenceDetail(_ snapshot: ProductSnapshot) -> String {
  switch snapshot.athleteAbsenceText {
  case "尚未启用": return "服务器上还没有启用运动模型，启用后这里会显示准备度、跑力和训练负荷。"
  case "正在计算": return "还在计算。同步几次跑步并填写最大心率后，这里会显示准备度、跑力和训练负荷。"
  default: return snapshot.athleteAbsenceText
  }
}
struct ActivityRow: View {
  let workout: ProductWorkout
  var pending = false
  var body: some View {
    HStack(spacing: RAISpacing.cardGap) {
      Image(systemName: "figure.run").font(.body.weight(.semibold)).foregroundStyle(RAIColors.onDark)
        .frame(width: 36, height: 36)
        .background { RAIDarkGlassSurface(shape: Circle()) }
        .accessibilityHidden(true)
      VStack(alignment: .leading, spacing: 4) {
        Text(workout.title).font(RAITypography.rowTitle).foregroundStyle(RAIColors.primary)
        Text(workout.detailLine.isEmpty ? "暂无数据" : workout.detailLine)
          .font(.caption).monospacedDigit().foregroundStyle(RAIColors.graphite)
        RAIFlowLayout {
          Text(workout.date, format: .dateTime.month().day().hour().minute())
            .font(.caption2).foregroundStyle(RAIColors.secondary)
          if workout.raw.string("analysisStatus") == "failed" {
            RAITag(text: "分析失败", tone: .attention, icon: "exclamationmark.triangle")
          } else if pending {
            RAITag(text: "分析中", tone: .neutral)
          }
        }
      }
      Spacer(minLength: 0)
      Image(systemName: "chevron.right").font(.caption.weight(.semibold)).foregroundStyle(RAIColors.tertiary)
        .accessibilityHidden(true)
    }.foregroundStyle(RAIColors.primary)
  }
}
struct ActivitiesView: View {
  @Bindable var model: ProductModel
  var body: some View {
    ScrollView {
      LazyVStack(alignment: .leading, spacing: RAISpacing.cardGap) {
        RAIPageHeading(title: "运动").padding(.bottom, 8)
        if model.data.workouts.isEmpty {
          EmptyCard(title: "还没有跑步记录", detail: "跑步同步到服务器后会出现在这里。", icon: "figure.run")
        }
        if let latest = model.data.workouts.first {
          NavigationLink {
            WorkoutDetail(model: model, workout: latest)
          } label: {
            VStack(alignment: .leading, spacing: RAISpacing.cardGap) {
              CardHeading(title: "最近运动", icon: "clock")
              ActivityRow(workout: latest, pending: latest.raw.string("analysisStatus") == "pending")
            }
            .padding(RAISpacing.cardPadding)
            .frame(maxWidth: .infinity, alignment: .leading)
            .raiGlass(.standard)
          }.buttonStyle(RAIPressStyle()).accessibilityIdentifier("workout.row")
        }
        let history = Array(model.data.workouts.dropFirst())
        if !history.isEmpty {
          LazyVStack(alignment: .leading, spacing: 0) {
            CardHeading(title: "历史记录", icon: "calendar")
              .padding(.horizontal, RAISpacing.cardPadding)
              .padding(.top, RAISpacing.cardPadding)
            ForEach(history) { w in
              NavigationLink {
                WorkoutDetail(model: model, workout: w)
              } label: {
                ActivityRow(workout: w, pending: w.raw.string("analysisStatus") == "pending")
                  .padding(.horizontal, RAISpacing.cardPadding)
                  .padding(.vertical, 14)
                  .frame(maxWidth: .infinity, alignment: .leading)
                  .contentShape(Rectangle())
              }.buttonStyle(RAIPressStyle()).accessibilityIdentifier("workout.row")
              if w.id != history.last?.id {
                Divider().overlay(RAIColors.divider)
                  .padding(.leading, RAISpacing.cardPadding + 36 + RAISpacing.cardGap)
              }
            }
          }
          .raiGlass(.light, radius: RAIRadius.card)
        }
        if !model.data.next.isEmpty {
          Button {
            Task { await model.loadMore() }
          } label: {
            HStack(spacing: 8) {
              if model.loadingMoreWorkouts { ProgressView().controlSize(.small) }
              Text(model.loadingMoreWorkouts ? "正在加载…" : "加载更多")
            }.frame(maxWidth: .infinity)
          }.buttonStyle(RAISecondaryButtonStyle())
            .disabled(model.loadingMoreWorkouts)
            .frame(maxWidth: .infinity)
        }
        if let error = model.error {
          RAINotice(text: error)
        }
      }.raiPagePadding()
    }.raiTabScreen(.activities).refreshable { await model.refresh() }
      .accessibilityIdentifier("screen.activities")
  }
}
struct AnalysisView: View {
  @Bindable var model: ProductModel
  var body: some View {
    ScrollView {
      VStack(spacing: 16) {
        NavigationLink {
          TrainingLoadDetailView(model: model)
        } label: {
          TrainingLoadEntryCard(points: model.trainingLoadPoints)
        }.buttonStyle(RAIPressStyle()).accessibilityIdentifier("trainingLoad.entry")
        NavigationLink {
          RunningFitnessDetailView(model: model)
        } label: {
          RunningFitnessEntryCard(snapshot: model.data.athlete, absenceText: model.data.athleteAbsenceText)
        }.buttonStyle(RAIPressStyle()).accessibilityIdentifier("runningFitness.entry")
        if let athlete = model.data.athlete, athlete.supportsPresentation {
          AthleteModelCard(snapshot: athlete)
          NavigationLink {
            AthleteHistoryView(model: model)
          } label: {
            RAIRowLabel(title: "历史记录", icon: "calendar", detail: "按天查看各项指标")
          }.buttonStyle(RAIPressStyle()).accessibilityIdentifier("model.history.link")
        }
        AthleteRefreshNotice(snapshot: model.data)
        MetricsExplainerLink()
      }.raiPagePadding()
    }.navigationTitle("运动模型").navigationBarTitleDisplayMode(.inline).raiScreen(.meadow)
      .refreshable { await model.refresh(); await model.loadTrainingLoadHistory() }
      .task { await model.loadTrainingLoadHistory() }
      .accessibilityIdentifier("screen.analysis")
  }
}

/// The two user inputs that are not heart rate. Each has its own sheet; the
/// value applies from today.
enum ModelInputKind: String, Identifiable {
  case sleepTarget = "sleep_target"
  case vo2Source = "vo2max_source_selection"
  var id: String { rawValue }
}

private struct ModelInputSheet: View {
  @Bindable var model: ProductModel
  let kind: ModelInputKind
  @Environment(\.dismiss) private var dismiss
  @Environment(\.dynamicTypeSize) private var typeSize
  @State private var sleepHours = ""
  @State private var sourceEpoch = ""
  @State private var vo2Sources: [VO2SourceOption] = []
  @State private var loadingSources = false
  @State private var selectionRevoked = false
  @State private var busy = false
  @State private var message: String?

  var body: some View {
    NavigationStack {
      ScrollView {
        VStack(alignment: .leading, spacing: RAISpacing.cardGap) {
          if kind == .sleepTarget {
            let layout = typeSize.isAccessibilitySize
              ? AnyLayout(VStackLayout(alignment: .leading, spacing: 8))
              : AnyLayout(HStackLayout(alignment: .center, spacing: 12))
            VStack(alignment: .leading, spacing: 12) {
              CardHeading(title: "睡眠目标（小时）", icon: "bed.double")
              layout {
                Text("目标睡眠时长")
                  .font(RAITypography.rowTitle)
                  .foregroundStyle(RAIColors.primary)
                if !typeSize.isAccessibilitySize { Spacer(minLength: 8) }
                HStack(spacing: 6) {
                  TextField("如 8", text: $sleepHours)
                    .keyboardType(.decimalPad)
                    .textFieldStyle(.plain)
                    .font(.subheadline)
                    .monospacedDigit()
                    .foregroundStyle(RAIColors.primary)
                    .multilineTextAlignment(typeSize.isAccessibilitySize ? .leading : .trailing)
                    .accessibilityLabel("目标睡眠时长")
                  Text("小时").font(.caption).foregroundStyle(RAIColors.secondary)
                }
                .padding(.horizontal, 12)
                .padding(.vertical, 9)
                .frame(maxWidth: typeSize.isAccessibilitySize ? .infinity : 150)
                .raiInnerSurface(radius: RAIRadius.control)
              }
              Text("你希望每晚睡多久，用于评估恢复情况。")
                .font(.caption)
                .foregroundStyle(RAIColors.secondary)
                .fixedSize(horizontal: false, vertical: true)
            }
            .padding(RAISpacing.cardPadding)
            .frame(maxWidth: .infinity, alignment: .leading)
            .raiGlass(.prominent)
          } else {
            VStack(alignment: .leading, spacing: 12) {
              CardHeading(title: "Apple VO₂ 估计的来源", icon: "applewatch")
              if loadingSources {
                HStack(spacing: 8) {
                  ProgressView().controlSize(.small)
                  Text("正在读取设备来源…").font(.caption).foregroundStyle(RAIColors.secondary)
                }
              } else if vo2Sources.isEmpty {
                Text("近一年没有同步到 Apple 的 VO₂ 估计。")
                  .font(.caption)
                  .foregroundStyle(RAIColors.secondary)
                  .fixedSize(horizontal: false, vertical: true)
              } else {
                VStack(spacing: 8) {
                  ForEach(vo2Sources, id: \.sourceEpoch) { source in
                    let selected = sourceEpoch == source.sourceEpoch
                    Button {
                      sourceEpoch = source.sourceEpoch
                    } label: {
                      HStack(spacing: 10) {
                        Image(systemName: selected ? "checkmark.circle.fill" : "circle")
                          .font(.body)
                          .foregroundStyle(selected ? RAIColors.primary : RAIColors.tertiary)
                        Text(vo2SourceLabel(source))
                          .font(.subheadline.weight(selected ? .semibold : .regular))
                          .foregroundStyle(RAIColors.primary)
                          .multilineTextAlignment(.leading)
                          .fixedSize(horizontal: false, vertical: true)
                        Spacer(minLength: 0)
                      }
                      .padding(12)
                      .frame(maxWidth: .infinity, minHeight: 44, alignment: .leading)
                      .raiInnerSurface(radius: RAIRadius.control)
                    }.buttonStyle(RAIPressStyle())
                      .accessibilityAddTraits(selected ? .isSelected : [])
                  }
                }
              }
              Divider().overlay(RAIColors.divider)
              Toggle("不再使用该来源", isOn: $selectionRevoked)
                .font(RAITypography.rowTitle)
                .tint(RAIColors.graphite)
              Text("通常会自动使用最近一直在记录的 Apple Watch；只有多个设备数据冲突时才需要在这里确认。")
                .font(.caption)
                .foregroundStyle(RAIColors.secondary)
                .fixedSize(horizontal: false, vertical: true)
            }
            .padding(RAISpacing.cardPadding)
            .frame(maxWidth: .infinity, alignment: .leading)
            .raiGlass(.prominent)
          }
          if model.pendingModelInput != nil {
            RAINotice(text: "上一次修改正在提交，联网后会自动完成。", kind: .info)
          }
          if let message {
            RAINotice(text: message)
          }
          RAIPrimaryButton(title: busy ? "保存中…" : "保存", icon: "checkmark") { submit() }
            .disabled(busy || !valid)
        }.raiPagePadding()
      }
      .scrollDismissesKeyboard(.interactively)
      .raiKeyboardDoneToolbar()
      .raiScreen()
      .tint(RAIColors.graphite)
      .onAppear {
        if kind == .sleepTarget && sleepHours.isEmpty {
          sleepHours = UserDefaults.standard.string(forKey: Self.savedSleepKey()) ?? ""
        }
      }
      .task {
        guard kind == .vo2Source else { return }
        loadingSources = true
        defer { loadingSources = false }
        vo2Sources = await model.loadVO2Sources()
        if sourceEpoch.isEmpty { sourceEpoch = vo2Sources.first?.sourceEpoch ?? "" }
      }
      .navigationTitle(kind == .sleepTarget ? "睡眠目标" : "Apple VO₂ 来源")
      .navigationBarTitleDisplayMode(.inline)
      .toolbar { ToolbarItem(placement: .cancellationAction) { Button("关闭") { dismiss() } } }
    }
  }

  /// The last target saved from this phone, per connection: another server
  /// or dataset has its own. The server keeps the authoritative input but has
  /// no read endpoint for it yet, so this only pre-fills the field.
  private static func savedSleepKey() -> String {
    "savedSleepTargetHours." + ((try? ClientConfiguration.activeDescriptor()?.sessionID) ?? "unconfigured")
  }

  private var valid: Bool {
    if kind == .vo2Source {
      return trimmedSourceEpoch.range(
        of: "^sha256:[0-9a-f]{64}$", options: .regularExpression) != nil
    }
    guard let hours = Double(sleepHours.trimmingCharacters(in: .whitespacesAndNewlines)) else { return false }
    return hours > 0 && hours <= 24
  }

  private func vo2SourceLabel(_ source: VO2SourceOption) -> String {
    let device = source.productType.hasPrefix("Watch") ? "Apple Watch" : (source.productType.isEmpty ? source.bundleIdentifier : source.productType)
    return "\(device) · 最近 \(source.latestDate) · \(source.samples) 次"
  }

  private var trimmedSourceEpoch: String {
    sourceEpoch.trimmingCharacters(in: .whitespacesAndNewlines)
  }

  private func submit() {
    busy = true
    message = nil
    let trimmedHours = sleepHours.trimmingCharacters(in: .whitespacesAndNewlines)
    Task {
      let payload: [String: JSON]
      if kind == .vo2Source {
        payload = [
          "sourceEpoch": .string(trimmedSourceEpoch),
          "revoked": .bool(selectionRevoked),
        ]
      } else {
        payload = ["hours": .number(Double(trimmedHours) ?? 0)]
      }
      let failure = await model.submitModelInput(
        kind: kind.rawValue, payload: payload, effectiveFrom: Date())
      await MainActor.run {
        busy = false
        if let failure {
          message = failure
        } else {
          if kind == .sleepTarget { UserDefaults.standard.set(trimmedHours, forKey: Self.savedSleepKey()) }
          dismiss()
        }
      }
    }
  }
}
struct AthleteRefreshNotice: View {
  let snapshot: ProductSnapshot
  var body: some View {
    if snapshot.athleteNeedsAppUpdate {
      Label(ProductReasonText.updateApp, systemImage: "arrow.down.app")
        .font(.caption.weight(.medium)).foregroundStyle(RAIColors.primary)
        .accessibilityIdentifier("model.update-app")
    } else if snapshot.athleteShowingPrevious, let athlete = snapshot.athlete {
      Label("今日模型更新中，暂显示上次结果（" + Date(timeIntervalSince1970: Double(athlete.releasePublishedAt) / 1_000_000).formatted(date: .omitted, time: .shortened) + "）",
            systemImage: "arrow.triangle.2.circlepath")
        .font(.caption).foregroundStyle(RAIColors.secondary)
        .accessibilityIdentifier("model.refresh.updating")
    } else if snapshot.athleteRefreshFailed {
      VStack(alignment: .leading, spacing: 4) {
        Text("运动模型刷新失败，可下拉重试。")
        if let athlete = snapshot.athlete {
          Text("当前显示上次结果：" + Date(timeIntervalSince1970: Double(athlete.evaluationAt) / 1_000_000).formatted(date: .abbreviated, time: .shortened))
        }
      }.font(.caption).foregroundStyle(RAIColors.secondary)
        .accessibilityIdentifier("model.refresh.failure")
    }
  }
}

/// Load composition of one window as a single stacked bar; unknown runs are
/// counted separately, never drawn as low intensity.
struct LoadFocusBar: View {
  let window: LoadFocusWindow
  var body: some View {
    let b = window.buckets
    let parts: [(String, Double, Color)] = [
      ("低强度有氧", b.lowAerobicAU, RAIChartStyle.intensityLow),
      ("高强度有氧", b.highAerobicAU, RAIChartStyle.intensityHigh),
      ("无氧", b.anaerobicProxyAU, RAIChartStyle.intensityPeak),
      ("未分类", b.unclassifiedAU, RAIChartStyle.intensityUnclassified),
    ]
    let total = parts.reduce(0) { $0 + $1.1 }
    VStack(alignment: .leading, spacing: 6) {
      HStack {
        Text("近 \(window.windowDays) 天构成").font(.caption).foregroundStyle(RAIColors.primary)
        Spacer()
        if let coverage = window.classifiedCoverage {
          Text("可归类 \(Int((coverage * 100).rounded()))%").font(.caption2).foregroundStyle(RAIColors.secondary)
        }
      }
      if total > 0 {
        let active = parts.filter { $0.1 > 0 }
        GeometryReader { geo in
          let gap: CGFloat = 2
          let available = max(0, geo.size.width - CGFloat(max(active.count - 1, 0)) * gap)
          HStack(spacing: gap) {
            ForEach(active, id: \.0) { part in
              RoundedRectangle(cornerRadius: 3).fill(part.2)
                .frame(width: available * part.1 / total)
            }
          }
        }.frame(height: 10)
        RAIFlowLayout(spacing: 10, lineSpacing: 4) {
          ForEach(active, id: \.0) { part in
            HStack(spacing: 4) {
              Circle().fill(part.2)
                .overlay {
                  if part.0 == "未分类" { Circle().stroke(RAIColors.tertiary, lineWidth: 0.8) }
                }
                .frame(width: 7, height: 7)
              Text("\(part.0) \(Int((part.1 / total * 100).rounded()))%").font(.caption2).foregroundStyle(RAIColors.secondary)
            }
          }
        }
      } else {
        Text("没有已知负荷").font(.caption2).foregroundStyle(RAIColors.secondary)
      }
      if window.unknownWorkouts > 0 {
        Text("\(window.unknownWorkouts) 次跑步负荷未知，未计入").font(.caption2).foregroundStyle(RAIColors.secondary)
      }
    }.accessibilityElement(children: .combine)
  }
}

struct AthleteModelCard: View {
  let snapshot: AthleteModelSnapshot
  var summary = false
  @AppStorage(ExperimentalMetrics.key) private var showExperimental = false
  @Environment(\.dynamicTypeSize) private var typeSize
  var body: some View {
    VStack(alignment: .leading, spacing: 12) {
      CardHeading(title: summary ? "运动模型" : "恢复与准备度", icon: summary ? "figure.run.circle" : "heart.text.square")
      row("训练准备度", value: snapshot.trainingReadiness.value?.score, unit: "分", metric: snapshot.trainingReadiness.envelope, digits: 0)
      if snapshot.trainingReadiness.envelope.presentationValueAvailable,
         let notice = ProductReasonText.lowReadinessNotice(score: snapshot.trainingReadiness.value?.score) {
        Text(notice).font(.caption).foregroundStyle(RAIColors.secondary).accessibilityIdentifier("model.readiness.lowHint")
      }
      if snapshot.trainingReadiness.envelope.mode == "workout_only" {
        Text("昨夜恢复数据不足，仅按训练负荷估计").font(.caption).foregroundStyle(RAIColors.secondary)
      }
      if let session = snapshot.sessionRecovery, let value = session.presentationValue {
        Text("距下一次高强度训练：" + value.text).font(.caption).foregroundStyle(RAIColors.secondary)
        Text("按已同步的跑步估计").font(.caption2).foregroundStyle(RAIColors.secondary)
      }
      if summary, let fitness = snapshot.runningFitness {
        row("跑力", value: fitness.value?.overall.score, unit: "分", metric: fitness.envelope, digits: 1)
      }
      if !summary {
      row("生理恢复", value: snapshot.physiologicalRecovery.value?.score, unit: "分", metric: snapshot.physiologicalRecovery.envelope, digits: 0)
      if snapshot.physiologicalRecovery.envelope.presentationValueAvailable,
         let level = ProductReasonText.recoveryLevel(snapshot.physiologicalRecovery.value?.deviationLevel) {
        Text(level).font(.caption).foregroundStyle(RAIColors.secondary).accessibilityIdentifier("model.recovery.level")
      }
      if snapshot.physiologicalRecovery.envelope.mode == "estimated", let value = snapshot.physiologicalRecovery.value {
        Text("数据有限：近期 \(value.trendNights ?? 0) 晚 · 基线 \(value.baselineNights ?? 0) 晚").font(.caption2).foregroundStyle(RAIColors.secondary)
        if let missing = value.missingComponents, !missing.isEmpty {
          Text("昨夜数据不足：" + missing.map { ["hrv":"HRV", "rhr":"静息心率", "sleep":"睡眠"][$0] ?? $0 }.joined(separator: "、")).font(.caption2).foregroundStyle(RAIColors.secondary)
        }
      }
      if let value = snapshot.physiologicalRecovery.presentationValue {
        ForEach(value.inputSourceDescriptions, id: \.self) { description in
          Text(description).font(.caption2).foregroundStyle(RAIColors.secondary)
        }
      }
      if snapshot.physiologicalRecovery.value?.sleepRelativeToHabit == true { Text("睡眠按你的个人习惯评估").font(.caption2).foregroundStyle(RAIColors.secondary) }

      sectionDivider("训练负荷")
      row("近 7 天日均负荷", value: snapshot.trainingLoad.value?.acute, unit: "", metric: snapshot.trainingLoad.envelope, digits: 0)
      if let focus = snapshot.loadFocus?.presentationValue {
        ForEach(focus.windows, id: \.windowDays) { window in
          LoadFocusBar(window: window)
        }
      }

      sectionDivider("最大摄氧量")
      if showExperimental, let rai = snapshot.raiVO2Max {
        row(rai.value?.experimental == true ? "RAI VO₂（" + ProductReasonText.experimentalLabel + "）" : "RAI VO₂", value: rai.value?.value, unit: "mL/kg/min", metric: rai.envelope, digits: 1)
      }
      row("Apple VO₂ 估计", value: snapshot.externalVO2Max.value?.value, unit: "mL/kg/min", metric: snapshot.externalVO2Max.envelope, digits: 1)
      }
    }.padding(RAISpacing.cardPadding).frame(maxWidth: .infinity, alignment: .leading).raiGlass()
      .accessibilityIdentifier("model.card")
  }
  private func sectionDivider(_ title: String) -> some View {
    VStack(alignment: .leading, spacing: 10) {
      Divider().overlay(RAIColors.divider).padding(.top, 4)
      Text(title).font(.subheadline.weight(.semibold)).foregroundStyle(RAIColors.secondary)
    }
  }
  @ViewBuilder private func row(_ title: String, value: Double?, unit: String, metric: MetricEnvelope, digits: Int) -> some View {
    let layout = typeSize.isAccessibilitySize ? AnyLayout(VStackLayout(alignment: .leading)) : AnyLayout(HStackLayout())
    layout {
      Text(title + (metric.mode == "estimated" ? "（估计）" : "")).font(.subheadline).foregroundStyle(RAIColors.primary)
      if !typeSize.isAccessibilitySize { Spacer(minLength: 8) }
      if metric.presentationValueAvailable, let value, value.isFinite {
        Text((ProductFormat.decimal(value, digits: digits) + " " + unit).trimmingCharacters(in: .whitespaces)).font(.body.weight(.semibold)).monospacedDigit()
          .foregroundStyle(RAIColors.primary)
      } else {
        Text(AthleteModelCard.reason(metric)).font(.caption).foregroundStyle(RAIColors.secondary)
      }
    }.accessibilityElement(children: .combine)
  }
  static func reason(_ metric: MetricEnvelope) -> String {
    metric.metric == "runningFitness"
      ? ProductReasonText.runningFitness(modelStatus: metric.modelStatus.rawValue, reason: metric.displayReason?.rawValue,
                                         state: metric.presentationState.rawValue)
      : ProductReasonText.text(for: metric.displayReason?.rawValue, state: metric.presentationState.rawValue)
  }
}

struct AthleteHistoryView: View {
  @Bindable var model: ProductModel
  @AppStorage(ExperimentalMetrics.key) private var showExperimental = false
  @State private var metric: String
  /// Pages already read in this view, by metric: switching back paints at
  /// once and is read again behind it.
  @State private var pages: [String: AthleteHistoryPage] = [:]
  @State private var failed = false
  private var page: AthleteHistoryPage? { pages[metric] }

  init(model: ProductModel, initialMetric: String = "trainingLoad") {
    self.model = model
    _metric = State(initialValue: initialMetric)
  }

  var body: some View {
    ScrollView {
      LazyVStack(alignment: .leading, spacing: RAISpacing.cardGap) {
        HStack {
          Text("指标").font(.subheadline.weight(.semibold)).foregroundStyle(RAIColors.primary)
          Spacer(minLength: 8)
          Picker("指标", selection: $metric) {
            Text("训练负荷").tag("trainingLoad")
            if model.data.athlete?.schemaVersion == "rai.athlete_model/4" {
              Text("跑力").tag("runningFitness")
            }
            if ["rai.athlete_model/3", "rai.athlete_model/4"].contains(model.data.athlete?.schemaVersion ?? "") {
              Text("高强度恢复").tag("sessionRecovery")
              Text("负荷构成").tag("loadFocus")
            }
            Text("生理恢复").tag("physiologicalRecovery")
            Text("训练准备度").tag("trainingReadiness")
            if showExperimental { Text("RAI VO₂（实验）").tag("raiVO2Max") }
            Text("Apple VO₂ 估计").tag("externalVO2Max")
          }
          .pickerStyle(.menu)
          .tint(RAIColors.primary)
        }
        .padding(RAISpacing.cardPadding)
        .frame(maxWidth: .infinity, alignment: .leading)
        .raiGlass(.standard)

        if let page, page.metric == metric, page.assignment == model.data.athlete?.assignment {
          let chartPoints = datedPoints(page.points)
          if chartPoints.count >= 2 {
            VStack(alignment: .leading, spacing: 10) {
              CardHeading(title: "趋势", icon: "chart.xyaxis.line")
              Chart(chartPoints, id: \.date) { item in
                AreaMark(x: .value("日期", item.date), y: .value("数值", item.value))
                  .foregroundStyle(RAIChartStyle.accentAreaGradient)
                  .interpolationMethod(.catmullRom)
                LineMark(x: .value("日期", item.date), y: .value("数值", item.value))
                  .foregroundStyle(RAIChartStyle.accentBlue)
                  .lineStyle(StrokeStyle(lineWidth: 2))
                  .interpolationMethod(.catmullRom)
              }
              .chartXAxis {
                AxisMarks(values: .automatic(desiredCount: 4)) { _ in
                  AxisGridLine().foregroundStyle(RAIChartStyle.gridLine)
                  AxisValueLabel(format: .dateTime.month(.defaultDigits).day()).foregroundStyle(RAIColors.secondary)
                }
              }
              .chartYAxis {
                AxisMarks(position: .leading, values: .automatic(desiredCount: 4)) {
                  AxisGridLine().foregroundStyle(RAIChartStyle.gridLine)
                  AxisValueLabel().foregroundStyle(RAIColors.secondary)
                }
              }
              .frame(height: 170)
              .accessibilityElement(children: .ignore)
              .accessibilityLabel("历史趋势图，共 \(chartPoints.count) 天")
            }
            .padding(RAISpacing.cardPadding)
            .frame(maxWidth: .infinity, alignment: .leading)
            .raiGlass(.standard)
          }

          if page.points.isEmpty {
            EmptyCard(title: "这段时间没有历史结果", detail: "同步更多记录后，按天结果会显示在这里。", icon: "calendar")
          } else {
            LazyVStack(alignment: .leading, spacing: 0) {
              CardHeading(title: "每日记录", icon: "list.bullet")
                .padding(.horizontal, RAISpacing.cardPadding)
                .padding(.top, RAISpacing.cardPadding)
                .padding(.bottom, 8)
              ForEach(page.points) { point in
                RAIFactRow(title: point.date, value: display(point))
                  .padding(.horizontal, RAISpacing.cardPadding)
                  .padding(.vertical, 12)
                  .accessibilityIdentifier("model.history.point")
                if point.id != page.points.last?.id {
                  Divider().overlay(RAIColors.divider)
                    .padding(.horizontal, RAISpacing.cardPadding)
                }
              }
            }
            .raiGlass(.light)
          }
        } else if failed {
          VStack(alignment: .leading, spacing: 10) {
            Text("历史暂不可用").font(.subheadline).foregroundStyle(RAIColors.secondary)
            Button("重试") { Task { await load() } }
              .buttonStyle(RAISecondaryButtonStyle())
          }
          .padding(RAISpacing.cardPadding)
          .frame(maxWidth: .infinity, alignment: .leading)
          .raiGlass(.light)
        } else {
          ProgressView("正在读取历史")
            .frame(maxWidth: .infinity, minHeight: 120)
        }
      }.raiPagePadding()
    }
    .raiScreen(.meadow)
    .navigationTitle("历史记录")
    .navigationBarTitleDisplayMode(.inline)
    .refreshable { await load() }
    .task(id: metric + ":" + String(model.data.athlete?.assignment.version ?? 0)) {
      await load()
    }
  }

  private func datedPoints(_ points: [AthleteHistoryPoint]) -> [(date: Date, value: Double)] {
    points.compactMap { p in
      guard ["available", "partial", "preliminary", "established"].contains(p.state),
        let value = p.value, value.isFinite,
        let date = HomeDates.chartDay.date(from: p.date) else { return nil }
      return (date, value)
    }.sorted { $0.date < $1.date }
  }

  private func load() async {
    failed = false
    let requested = metric
    // A page of another assignment can never be shown; drop it.
    if let cached = pages[requested], cached.assignment != model.data.athlete?.assignment {
      pages[requested] = nil
    }
    do {
      let response = try await model.loadAthleteHistory(metric: requested)
      if !Task.isCancelled, response.metric == requested, response.assignment == model.data.athlete?.assignment {
        pages[requested] = response
      }
    } catch {
      // A cached page stays on screen; only an empty view says it failed.
      if !Task.isCancelled, requested == metric, pages[requested] == nil { failed = true }
    }
  }

  private func display(_ p: AthleteHistoryPoint) -> String {
    guard ["available", "partial", "preliminary", "established"].contains(p.state),
      let value = p.value, value.isFinite else { return "暂无数值" }
    switch p.unit {
    case "score_0_100": return ProductFormat.decimal(value) + " 分"
    case "AU/day": return ProductFormat.decimal(value, digits: 1) + " /日"
    case "mL/kg/min": return ProductFormat.decimal(value, digits: 1) + " mL/kg/min"
    default: return ProductFormat.decimal(value, digits: 1)
    }
  }
}

struct ProfileView: View {
  @Environment(\.accessibilityReduceMotion) private var reduced
  @Environment(\.accessibilityReduceTransparency) private var opaque
  @Environment(\.dynamicTypeSize) private var typeSize
  @Bindable var model: ProductModel
  @Bindable var sync: SyncModel
  @State private var modelInput: ModelInputKind?
  @State private var hasHeartRateSuggestion = false
  @State private var needsHeartRateConfirmation = false
  @AppStorage(ExperimentalMetrics.key) private var showExperimental = false

  var body: some View {
    ScrollView {
      VStack(spacing: RAISpacing.cardGap) {
        RAIPageHeading(title: "我的").padding(.bottom, 8)
        identityCard
        trainingParametersCard
        dataSyncCard
        if !model.execution.string("executionID").isEmpty {
          ProfileGlassCard(title: "训练执行", icon: "figure.run.circle") {
            NavigationLink {
              ExecutionView(model: model)
            } label: {
              ProfileGlassRow(title: "最近一次训练与反馈", icon: "checkmark.circle")
            }.buttonStyle(RAIPressStyle())
          }
        }
        if model.pending != nil && model.conflict {
          VStack(alignment: .leading, spacing: 10) {
            CardHeading(title: "训练计划已更新", icon: "exclamationmark.triangle")
            Text("有一次修改和最新计划冲突，没有保存。")
              .font(.footnote)
              .foregroundStyle(RAIColors.secondary)
              .fixedSize(horizontal: false, vertical: true)
            Button("查看最新计划") { Task { await model.reviewConflict() } }
              .buttonStyle(RAISecondaryButtonStyle())
          }
          .padding(RAISpacing.cardPadding)
          .frame(maxWidth: .infinity, alignment: .leading)
          .raiGlass()
        }
        #if DEBUG && targetEnvironment(simulator)
          if ProcessInfo.processInfo.environment["RAI_SYNTHETIC_ACCEPTANCE"] == "1" {
            VStack(alignment: .leading, spacing: 8) {
              CardHeading(title: "验收诊断", icon: "wrench.and.screwdriver")
              Text(
                "图形加速=\(RAIRenderer.metalAvailable ? "可用" : "不可用")，动态效果=\(reduced ? "减弱" : "正常")，透明度=\(opaque ? "降低" : "正常")，字号=\(typeSize.isAccessibilitySize ? "辅助功能字号" : "标准字号")"
              )
              .font(.caption)
              .foregroundStyle(RAIColors.secondary)
              .fixedSize(horizontal: false, vertical: true)
              .accessibilityIdentifier("profile.a11y")
            }
            .padding(RAISpacing.cardPadding)
            .frame(maxWidth: .infinity, alignment: .leading)
            .raiGlass()
          }
        #endif
        aboutCard
        if let error = model.error {
          RAINotice(text: error)
        }
      }.raiPagePadding()
    }
    .scrollDismissesKeyboard(.interactively)
    .raiTabScreen(.profile)
    .accessibilityIdentifier("screen.profile")
    .sheet(item: $modelInput) { ModelInputSheet(model: model, kind: $0).raiSheet() }
    .task(id: model.statisticsRevision) {
      let (response, supported, _) = await model.loadHRSettingsV3()
      guard let response, supported else { hasHeartRateSuggestion = false; needsHeartRateConfirmation = false; return }
      let resolved = response["resolvedHRReference"]
      needsHeartRateConfirmation = HRSettingDraft.isLegacy(resolved["maxHR"]) || HRSettingDraft.isLegacy(resolved["restingHR"])
      let saved = response["savedHRSettings"]
      let maximum = saved["maxHR"].number("value") ?? response["hrReference"].number("maxHR")
      // Only a fixed (manual) resting value can be suggested an update; an
      // automatic backup value is not what the calculation uses.
      let resting: Double?
      if case .object = saved["restingHR"] {
        resting = saved["restingHR"].string("mode") == "manual" ? saved["restingHR"]["manualValue"].number("value") : nil
      } else {
        resting = response["hrReference"].number("restingHR")
      }
      hasHeartRateSuggestion = HRSettingDraft.maximumSuggestion(response["observedMaxHR"], current: maximum) != nil
        || HRSettingDraft.restingSuggestion(response["observedRestingHR"], current: resting, maximum: maximum) != nil
    }
  }

  private var identityCard: some View {
    let connected = sync.activeSessionID != nil || model.previewOnly
    let headerLayout = typeSize.isAccessibilitySize
      ? AnyLayout(VStackLayout(alignment: .leading, spacing: 6))
      : AnyLayout(HStackLayout(alignment: .center, spacing: 8))
    return VStack(alignment: .leading, spacing: 12) {
      headerLayout {
        CardHeading(title: "连接状态", icon: "server.rack")
        if !typeSize.isAccessibilitySize { Spacer(minLength: 8) }
        RAITag(
          text: connected ? "已连接" : "未连接",
          tone: connected ? .neutral : .emphasis,
          icon: connected ? "checkmark" : "wifi.slash"
        )
      }
      if let host = sync.activeServerHost {
        Divider().overlay(RAIColors.divider)
        RAIFactRow(title: "服务器", value: host)
      } else if !model.previewOnly {
        Text("前往「服务器与健康授权」连接你的私有 RAI 服务器。")
          .font(.caption)
          .foregroundStyle(RAIColors.secondary)
          .fixedSize(horizontal: false, vertical: true)
      }
    }
    .padding(RAISpacing.cardPadding)
    .frame(maxWidth: .infinity, alignment: .leading)
    .raiGlass(.prominent)
  }

  private var trainingParametersCard: some View {
    ProfileGlassCard(
      title: "训练参数",
      icon: "slider.horizontal.3",
      footer: "最大心率用于计算训练负荷、准备度和心率区间，建议最先填写。"
    ) {
      NavigationLink {
        HeartRateSettingsView(model: model)
      } label: {
        ProfileGlassRow(title: "静息与最大心率", icon: "heart") {
          if needsHeartRateConfirmation {
            Label("旧版心率设置，点此确认", systemImage: "checkmark.seal")
              .font(.caption.weight(.medium))
              .foregroundStyle(RAIColors.graphite)
              .fixedSize(horizontal: false, vertical: true)
              .accessibilityIdentifier("profile.hr-legacy-confirm")
          } else if hasHeartRateSuggestion {
            Label("发现新的心率建议，点此确认", systemImage: "sparkles")
              .font(.caption.weight(.medium))
              .foregroundStyle(RAIColors.graphite)
              .fixedSize(horizontal: false, vertical: true)
              .accessibilityIdentifier("profile.hr-suggestion")
          }
        }
      }.buttonStyle(RAIPressStyle()).accessibilityIdentifier("profile.hr-settings")
      rowDivider
      Button {
        modelInput = .sleepTarget
      } label: {
        ProfileGlassRow(title: "睡眠目标", icon: "bed.double")
      }.buttonStyle(RAIPressStyle()).disabled(!model.configured).accessibilityIdentifier("profile.model-input")
      if needsVO2SourceSelection {
        // Normally chosen automatically; only an unresolved conflict asks.
        rowDivider
        Button {
          modelInput = .vo2Source
        } label: {
          ProfileGlassRow(title: "Apple VO₂ 来源", icon: "applewatch") {
            Text("多个设备的 VO₂ 数据不一致，点此确认使用哪一个")
              .font(.caption.weight(.medium))
              .foregroundStyle(RAIColors.graphite)
              .fixedSize(horizontal: false, vertical: true)
          }
        }.buttonStyle(RAIPressStyle()).disabled(!model.configured).accessibilityIdentifier("profile.vo2-source")
      }
    }
  }

  private var dataSyncCard: some View {
    ProfileGlassCard(
      title: "数据与同步",
      icon: "arrow.triangle.2.circlepath",
      footer: sync.activeSessionID == nil ? "尚未连接服务器。" : "新的跑步会在结束约 1 分钟后自动上传。"
    ) {
      NavigationLink {
        WorkoutSyncView(model: sync)
      } label: {
        ProfileGlassRow(title: "跑步记录同步", icon: "figure.run")
      }.buttonStyle(RAIPressStyle()).accessibilityIdentifier("profile.workout-sync")
      rowDivider
      NavigationLink {
        SyncView(model: sync)
      } label: {
        ProfileGlassRow(title: "服务器与健康授权", icon: "server.rack")
      }.buttonStyle(RAIPressStyle()).accessibilityIdentifier("profile.sync")
      rowDivider
      Button {
        Task { await model.reconnect() }
      } label: {
        ProfileGlassRow(
          title: model.loading ? "正在刷新…" : "重新连接并刷新",
          icon: "arrow.clockwise",
          chevron: false
        ) {
          EmptyView()
        } trailing: {
          if model.loading {
            ProgressView().controlSize(.small)
          }
        }
      }.buttonStyle(RAIPressStyle()).disabled(model.loading)
    }
  }

  private var aboutCard: some View {
    let versionLayout = typeSize.isAccessibilitySize
      ? AnyLayout(VStackLayout(alignment: .leading, spacing: 2))
      : AnyLayout(HStackLayout(alignment: .firstTextBaseline, spacing: 8))
    return ProfileGlassCard(
      title: "关于",
      icon: "ellipsis.circle",
      footer: "RAI 只读取健康数据，不会写入或删除健康 App 中的记录。分析与训练建议由你自己的服务器计算。"
    ) {
      NavigationLink {
        MetricsExplainerView()
      } label: {
        ProfileGlassRow(title: "指标说明", icon: "info.circle")
      }.buttonStyle(RAIPressStyle()).accessibilityIdentifier("profile.explainer")
      rowDivider
      Toggle(isOn: $showExperimental) {
        HStack(spacing: 12) {
          ProfileRowIcon(systemName: "flask")
          Text("显示实验指标")
            .font(RAITypography.rowTitle)
            .foregroundStyle(RAIColors.primary)
            .fixedSize(horizontal: false, vertical: true)
        }
      }
      .tint(RAIColors.graphite)
      .padding(.horizontal, RAISpacing.cardPadding)
      .padding(.vertical, 10)
      .frame(maxWidth: .infinity, minHeight: 52, alignment: .leading)
      .accessibilityIdentifier("profile.experimental")
      rowDivider
      HStack(spacing: 12) {
        ProfileRowIcon(systemName: "tag")
        versionLayout {
          Text("版本")
            .font(RAITypography.rowTitle)
            .foregroundStyle(RAIColors.primary)
          if !typeSize.isAccessibilitySize { Spacer(minLength: 8) }
          Text(appVersion)
            .font(.subheadline)
            .monospacedDigit()
            .foregroundStyle(RAIColors.secondary)
        }
      }
      .padding(.horizontal, RAISpacing.cardPadding)
      .padding(.vertical, 12)
      .frame(maxWidth: .infinity, minHeight: 52, alignment: .leading)
      .accessibilityElement(children: .combine)
    }
  }

  private var rowDivider: some View {
    Divider().overlay(RAIColors.divider)
      .padding(.leading, RAISpacing.cardPadding + 32 + 12)
      .padding(.trailing, RAISpacing.cardPadding)
  }

  private var needsVO2SourceSelection: Bool {
    guard let env = model.data.athlete?.externalVO2Max.envelope else { return false }
    return ([env.modelStatus.rawValue] + env.reasonCodes.map(\.rawValue) + env.productReasonCodes.map(\.rawValue))
      .contains(where: { ["source_selection_required", "source_conflict"].contains($0) })
  }

  private var appVersion: String {
    let info = Bundle.main.infoDictionary
    let short = info?["CFBundleShortVersionString"] as? String ?? "--"
    let build = info?["CFBundleVersion"] as? String ?? "--"
    return "\(short)（\(build)）"
  }
}

private struct ProfileGlassCard<Content: View>: View {
  let title: String
  let icon: String
  var level: RAIGlassLevel = .standard
  var footer: String? = nil
  @ViewBuilder var content: () -> Content

  var body: some View {
    VStack(alignment: .leading, spacing: 0) {
      CardHeading(title: title, icon: icon)
        .padding(.horizontal, RAISpacing.cardPadding)
        .padding(.top, RAISpacing.cardPadding)
        .padding(.bottom, 6)
      content()
      if let footer {
        Text(footer)
          .font(.caption)
          .foregroundStyle(RAIColors.secondary)
          .fixedSize(horizontal: false, vertical: true)
          .padding(.horizontal, RAISpacing.cardPadding)
          .padding(.top, 4)
          .padding(.bottom, RAISpacing.cardPadding)
      } else {
        Spacer().frame(height: 6)
      }
    }
    .frame(maxWidth: .infinity, alignment: .leading)
    .raiGlass(level)
  }
}

private struct ProfileRowIcon: View {
  let systemName: String

  var body: some View {
    Image(systemName: systemName)
      .font(.subheadline.weight(.semibold))
      .foregroundStyle(RAIColors.graphite)
      .frame(width: 32, height: 32)
      .raiInnerSurface(radius: 10)
      .accessibilityHidden(true)
  }
}

private struct ProfileGlassRow<Detail: View, Trailing: View>: View {
  let title: String
  let icon: String
  var chevron: Bool = true
  @ViewBuilder var detail: () -> Detail
  @ViewBuilder var trailing: () -> Trailing
  @Environment(\.isEnabled) private var enabled

  var body: some View {
    HStack(spacing: 12) {
      ProfileRowIcon(systemName: icon)
      VStack(alignment: .leading, spacing: 3) {
        Text(title)
          .font(RAITypography.rowTitle)
          .foregroundStyle(RAIColors.primary)
          .multilineTextAlignment(.leading)
          .fixedSize(horizontal: false, vertical: true)
        detail()
      }
      Spacer(minLength: 8)
      trailing()
      if chevron {
        Image(systemName: "chevron.right")
          .font(.caption.weight(.semibold))
          .foregroundStyle(RAIColors.tertiary)
          .accessibilityHidden(true)
      }
    }
    .padding(.horizontal, RAISpacing.cardPadding)
    .padding(.vertical, 12)
    .frame(maxWidth: .infinity, minHeight: 52, alignment: .leading)
    .contentShape(Rectangle())
    .opacity(enabled ? 1 : 0.42)
  }
}

private extension ProfileGlassRow where Detail == EmptyView, Trailing == EmptyView {
  init(title: String, icon: String, chevron: Bool = true) {
    self.init(title: title, icon: icon, chevron: chevron, detail: { EmptyView() }, trailing: { EmptyView() })
  }
}

private extension ProfileGlassRow where Trailing == EmptyView {
  init(title: String, icon: String, chevron: Bool = true, @ViewBuilder detail: @escaping () -> Detail) {
    self.init(title: title, icon: icon, chevron: chevron, detail: detail, trailing: { EmptyView() })
  }
}


func trainingTag(_ type: String) -> String {
  [
    "REST": "恢复与休息", "EASY": "有氧耐力", "LONG": "长距离耐力", "TEMPO": "节奏耐力", "INTERVAL": "间歇训练",
    "RECOVERY": "低强度恢复", "RACE": "目标比赛",
  ][type] ?? "训练安排"
}

/// One HKWorkout = one protocol-6 payload. A round is strictly sequential and
/// ends with only two final per-record states: 上传成功 or 上传失败.
struct WorkoutSyncView: View {
  @Bindable var model: SyncModel
  @Environment(\.dynamicTypeSize) private var typeSize
  @State private var filter: Filter = .all
  @State private var detail: HealthWorkoutSummary?
  @State private var exportStatus: String?
  @State private var showExcluded = false
  @AppStorage("developerOptions") private var developerOptions = false
  @AppStorage("healthAuthorizationRequested") private var healthAuthorizationRequested = false
  private enum Filter: String, CaseIterable { case all = "全部", unsynced = "未上传", failed = "失败", succeeded = "已上传" }

  var body: some View {
    ScrollView {
      LazyVStack(spacing: 12) {
        intro
        if model.loadingWorkouts { ProgressView("正在读取跑步记录…").font(.caption) }
        batchSummary
        selectionBar
        sourcePolicyNote
        ForEach(filtered) { workout in
          row(workout)
        }
        if filtered.isEmpty && !model.loadingWorkouts {
          EmptyCard(
            title: model.workouts.isEmpty ? "还没有读到跑步记录" : "没有符合条件的记录",
            detail: model.workouts.isEmpty
              ? "连接服务器并授权读取健康数据后，健康 App 中的跑步会出现在这里。"
              : "换一个筛选条件试试。",
            icon: "figure.run")
        }
        if model.hasMoreWorkouts {
          Button {
            Task { await model.loadMoreWorkouts() }
          } label: {
            HStack {
              if model.loadingMoreWorkouts { ProgressView().controlSize(.small) }
              Text(model.loadingMoreWorkouts ? "正在读取更早记录…" : "加载更早记录")
            }.frame(maxWidth: .infinity)
          }.buttonStyle(RAISecondaryButtonStyle())
            .disabled(!model.canLoadMoreWorkouts)
            .accessibilityIdentifier("sync.loadMore")
        } else if !model.workouts.isEmpty {
          Text("已加载全部历史记录（\(model.workouts.count) 条）")
            .font(.caption2).foregroundStyle(RAIColors.secondary)
        }
        if let error = model.error {
          RAINotice(text: error)
        }
        #if DEBUG
        if developerOptions {
          SyncDiagnosticsCard()
        } else {
          SyncIssueLine()
        }
        #else
        SyncIssueLine()
        #endif
      }.raiPagePadding()
    }
    .raiScreen(.forest)
    .navigationTitle("跑步记录同步")
    .navigationBarTitleDisplayMode(.inline)
    .toolbar {
      #if DEBUG
      if developerOptions {
        ToolbarItem(placement: .topBarLeading) {
          Button("导出证据") {
            exportStatus = model.exportAcceptanceEvidence()?.lastPathComponent
          }.disabled(model.busy)
        }
      }
      #endif
      ToolbarItem(placement: .topBarTrailing) {
        Button("刷新") { Task { await model.loadWorkouts() } }.disabled(model.workoutBusy || model.loadingWorkouts)
      }
    }
    .refreshable { await model.loadWorkouts() }
    .task { if model.workouts.isEmpty { await model.loadWorkouts() } }
    // The upload belongs to SyncModel, not to this page: leaving the page (or
    // closing the detail sheet) must not stop it. Only the cancel button does.
    .sheet(item: $detail) { workout in
      NavigationStack { WorkoutSyncDetail(model: model, workout: workout) }.raiSheet()
    }
    .accessibilityIdentifier("screen.workout-sync")
  }

  private var selectionEditable: Bool {
    !model.workoutBusy && !model.loadingWorkouts && !model.loadingMoreWorkouts
  }

  private var intro: some View {
    let succeeded = model.workoutResults.values.filter { $0.state == .succeeded }.count
    let failed = model.workoutResults.values.filter { $0.state == .failed }.count
    return VStack(alignment: .leading, spacing: 10) {
      HStack(alignment: .firstTextBaseline) {
        Text("已上传 \(succeeded) 条").font(.system(.title3, design: .rounded, weight: .bold))
          .foregroundStyle(RAIColors.primary)
        if failed > 0 { RAITag(text: "\(failed) 条失败", tone: .attention, icon: "exclamationmark.triangle") }
        Spacer()
        if let last = model.lastUploadAt {
          Text("最近 \(last, format: .dateTime.month().day().hour().minute())").font(.caption).foregroundStyle(RAIColors.secondary)
        }
      }
      Text("新的跑步会在结束约 1 分钟后自动上传，半小时后再补传一次晚到的数据。")
        .font(.caption).foregroundStyle(RAIColors.secondary).fixedSize(horizontal: false, vertical: true)
      if !healthAuthorizationRequested && model.authorization == "尚未请求" {
        Button("请求读取权限") { model.authorize() }.buttonStyle(RAISecondaryButtonStyle())
          .disabled(model.busy || model.activeSessionID == nil)
      }
      if model.busy {
        HStack(spacing: 8) {
          ProgressView().controlSize(.small)
          Text(model.status).font(.caption2).foregroundStyle(RAIColors.secondary)
        }
      }
      if let exportStatus { Text("已导出：\(exportStatus)").font(.caption2).foregroundStyle(RAIColors.graphite) }
    }.padding(16).frame(maxWidth: .infinity, alignment: .leading).raiGlass()
  }

  @ViewBuilder private var batchSummary: some View {
    if let batch = model.batch {
      let succeeded = batch.ids.filter { model.workoutResults[$0]?.state == .succeeded }.count
      let failed = batch.ids.filter { model.workoutResults[$0]?.state == .failed }.count
      VStack(alignment: .leading, spacing: 7) {
        HStack {
          Text(batch.finishedAt == nil ? "本轮上传进行中" : "本轮结果").font(.subheadline.weight(.semibold))
            .foregroundStyle(RAIColors.primary)
          Spacer()
          if let duration = batch.duration { Text(String(format: "%.1f 秒", duration)).font(.caption2).foregroundStyle(RAIColors.secondary) }
        }
        Text("已选 \(batch.ids.count) 条 · 上传成功 \(succeeded) 条 · 上传失败 \(failed) 条").font(.caption)
          .foregroundStyle(RAIColors.secondary)
        if batch.finishedAt == nil {
          ProgressView(value: Double(succeeded + failed), total: Double(max(batch.ids.count, 1)))
            .tint(RAIColors.graphite)
          Button("取消上传") { model.cancelWorkoutSync() }.buttonStyle(RAISecondaryButtonStyle())
        }
      }.padding(14).frame(maxWidth: .infinity, alignment: .leading).raiGlass(.light)
        .accessibilityIdentifier("sync.batchSummary")
    }
  }

  private var selectionBar: some View {
    let footerLayout = typeSize.isAccessibilitySize
      ? AnyLayout(VStackLayout(alignment: .leading, spacing: 10))
      : AnyLayout(HStackLayout(alignment: .center, spacing: 10))
    return VStack(spacing: 10) {
      Picker("筛选", selection: $filter) {
        ForEach(Filter.allCases, id: \.self) { Text($0.rawValue).tag($0) }
      }.pickerStyle(.segmented)
      footerLayout {
        Text("两周前的历史记录不会自动上传。").font(.caption).foregroundStyle(RAIColors.secondary)
          .fixedSize(horizontal: false, vertical: true)
        if !typeSize.isAccessibilitySize { Spacer() }
        Button("补传历史记录") { Task { await model.backfillUnsyncedWorkouts() } }
          .buttonStyle(RAISecondaryButtonStyle())
          .disabled(!model.canStartWorkoutSync || !selectionEditable)
          .accessibilityIdentifier("sync.backfill")
      }.frame(maxWidth: .infinity, alignment: .leading)
    }.padding(14).frame(maxWidth: .infinity, alignment: .leading).raiGlass(.light)
  }

  private func row(_ workout: HealthWorkoutSummary) -> some View {
    let result = model.workoutResults[workout.id]
    let metricColumns = [GridItem(.adaptive(minimum: typeSize.isAccessibilitySize ? 110 : 68), alignment: .leading)]
    let bottomLayout = typeSize.isAccessibilitySize
      ? AnyLayout(VStackLayout(alignment: .leading, spacing: 8))
      : AnyLayout(HStackLayout(alignment: .center, spacing: 10))
    return VStack(alignment: .leading, spacing: 10) {
      HStack(alignment: .top, spacing: 10) {
        VStack(alignment: .leading, spacing: 4) {
          RAIFlowLayout(spacing: 6, lineSpacing: 2) {
            Text(workout.isIndoor == true ? "室内跑步" : workout.isIndoor == false ? "户外跑步" : "跑步").font(.headline)
              .foregroundStyle(RAIColors.primary)
            Text(workout.start, format: .dateTime.year().month().day().hour().minute()).font(.caption).foregroundStyle(RAIColors.secondary)
          }
          LazyVGrid(columns: metricColumns, alignment: .leading, spacing: 8) {
            metric("距离", workout.distanceM == nil ? "--" : ProductFormat.distance(workout.distanceM) + " 公里")
            metric("时长", ProductFormat.duration(workout.durationS))
            metric("配速", workout.averagePaceSecondsPerM == nil ? "--" : ProductFormat.pace(workout.averagePaceSecondsPerM) + "/公里")
            metric("心率", workout.averageHeartRate.map { String(format: "%.0f", $0) } ?? "--")
          }
        }
        Spacer(minLength: 0)
        if workout.isEligible { resultBadge(result) } else {
          RAITag(text: workout.isExcluded ? "不上传" : "来源待确认")
        }
      }
      bottomLayout {
        RAIFlowLayout(spacing: 8, lineSpacing: 2) {
          Text(workout.sourceName ?? "--").font(.caption2).foregroundStyle(RAIColors.secondary)
          if let device = workout.deviceName { Text(device).font(.caption2).foregroundStyle(RAIColors.secondary) }
        }
        if !typeSize.isAccessibilitySize { Spacer() }
        HStack(spacing: 12) {
          Button("详情") { detail = workout }
            .font(.caption.weight(.semibold)).foregroundStyle(RAIColors.secondary)
            .frame(minWidth: 44, minHeight: 44)
            .contentShape(Rectangle())
          if workout.isEligible {
            Button(result == nil ? "上传" : "重新上传") { model.syncWorkouts([workout.id]) }
              .font(.caption.weight(.semibold)).foregroundStyle(RAIColors.primary)
              .padding(.horizontal, 12)
              .frame(minWidth: 44, minHeight: 44)
              .raiInnerSurface(radius: RAIRadius.control)
              .contentShape(Rectangle())
              .disabled(!model.canStartWorkoutSync || result?.state == .pending || result?.state == .uploading)
          } else {
            Text(workout.isExcluded ? "不是 Apple Watch 记录的跑步" : "来源暂时无法确认")
              .font(.caption2).foregroundStyle(RAIColors.secondary)
              .fixedSize(horizontal: false, vertical: true)
          }
        }
      }.frame(maxWidth: .infinity, alignment: .leading)
      if let result, result.state == .failed, let reason = result.reason {
        Label(reason, systemImage: "exclamationmark.triangle.fill")
          .font(.caption2.weight(.semibold)).foregroundStyle(RAIColors.primary)
      } else if let result, result.state == .succeeded, let reason = result.reason {
        // Only a later copy failed; the run itself is on the server.
        Label(reason, systemImage: "info.circle")
          .font(.caption2).foregroundStyle(RAIColors.secondary)
      }
    }.padding(16).frame(maxWidth: .infinity, alignment: .leading).raiGlass(.light, radius: RAIRadius.row)
      .accessibilityIdentifier("sync.workout.row")
  }

  private func metric(_ title: String, _ value: String) -> some View {
    VStack(alignment: .leading, spacing: 1) {
      Text(title).font(.caption2).foregroundStyle(RAIColors.secondary)
      Text(value).font(.caption.monospacedDigit()).foregroundStyle(RAIColors.primary)
    }
  }

  private func resultBadge(_ result: WorkoutUploadResult?) -> some View {
    let tag: RAITag = {
      switch result?.state {
      case .none: return RAITag(text: "未上传", tone: .neutral)
      case .pending: return RAITag(text: "等待上传", tone: .neutral)
      case .uploading: return RAITag(text: "正在上传", tone: .emphasis)
      case .succeeded: return RAITag(text: "已上传", tone: .neutral, icon: "checkmark")
      case .failed: return RAITag(text: "上传失败", tone: .attention, icon: "exclamationmark.triangle")
      }
    }()
    return tag.accessibilityIdentifier("sync.result")
  }

  private var filtered: [HealthWorkoutSummary] {
    model.workouts.filter { workout in
      // A record the frozen source policy excludes is never offered for sync.
      // It stays visible only on request, with a plain-language reason.
      if workout.isExcluded && !showExcluded { return false }
      switch filter {
      case .all: return true
      case .unsynced:
        let state = model.workoutResults[workout.id]?.state
        return state == nil || state == .pending || state == .uploading
      case .failed: return model.workoutResults[workout.id]?.state == .failed
      case .succeeded: return model.workoutResults[workout.id]?.state == .succeeded
      }
    }
  }
  /// Plain-language source-policy summary. No bundle identifier, hash, stack
  /// trace or internal error name reaches this line.
  private var sourcePolicyNote: some View {
    let excluded = model.workouts.filter(\.isExcluded).count
    let pending = model.workouts.filter(\.isUnclassified).count
    return Group {
      if excluded > 0 || pending > 0 {
        VStack(alignment: .leading, spacing: 6) {
          if excluded > 0 {
            HStack(spacing: 6) {
              Image(systemName: "applewatch.slash").font(.caption2).foregroundStyle(RAIColors.secondary)
              Text("有 \(excluded) 条不是 Apple Watch 记录的跑步（第三方 App 或手动添加），不会上传")
                .font(.caption2).foregroundStyle(RAIColors.secondary)
              Spacer(minLength: 0)
              Button(showExcluded ? "收起" : "查看") { showExcluded.toggle() }
                .font(.caption2.weight(.semibold)).foregroundStyle(RAIColors.primary)
                .frame(minWidth: 44, minHeight: 44, alignment: .trailing)
                .contentShape(Rectangle())
            }
          }
          if pending > 0 {
            Text("有 \(pending) 条跑步的来源暂时无法确认，不会上传")
              .font(.caption2).foregroundStyle(RAIColors.secondary)
          }
        }.padding(12).frame(maxWidth: .infinity, alignment: .leading).raiGlass(.light, radius: RAIRadius.inner)
          .accessibilityIdentifier("sync.sourcePolicyNote")
      }
    }
  }
}

struct WorkoutSyncDetail: View {
  @Bindable var model: SyncModel
  let workout: HealthWorkoutSummary
  @Environment(\.dismiss) private var dismiss
  @AppStorage("developerOptions") private var developerOptions = false
  private var result: WorkoutUploadResult? { model.workoutResults[workout.id] }

  private var resultLabel: String {
    switch result?.state {
    case .none: return "未上传"
    case .pending: return "等待上传"
    case .uploading: return "正在上传"
    case .succeeded: return "已上传"
    case .failed: return "上传失败"
    }
  }

  var body: some View {
    ScrollView {
      VStack(alignment: .leading, spacing: RAISpacing.cardGap) {
        VStack(alignment: .leading, spacing: 10) {
          CardHeading(title: "记录", icon: "figure.run")
          RAIFactRow(title: "开始", value: workout.start.formatted(date: .abbreviated, time: .standard))
          Divider().overlay(RAIColors.divider)
          RAIFactRow(title: "时长", value: ProductFormat.duration(workout.durationS))
          Divider().overlay(RAIColors.divider)
          RAIFactRow(title: "距离", value: workout.distanceM == nil ? "--" : ProductFormat.distance(workout.distanceM) + " 公里")
          Divider().overlay(RAIColors.divider)
          RAIFactRow(title: "平均配速", value: workout.averagePaceSecondsPerM == nil ? "--" : ProductFormat.pace(workout.averagePaceSecondsPerM) + "/公里")
          Divider().overlay(RAIColors.divider)
          RAIFactRow(title: "平均心率", value: workout.averageHeartRate.map { String(format: "%.0f bpm", $0) } ?? "--")
        }
        .padding(RAISpacing.cardPadding)
        .frame(maxWidth: .infinity, alignment: .leading)
        .raiGlass(.prominent)

        VStack(alignment: .leading, spacing: 10) {
          CardHeading(title: "上传状态", icon: "icloud.and.arrow.up")
          RAIFactRow(title: "状态", value: resultLabel)
          if let acceptedAt = result?.acceptedAt {
            Divider().overlay(RAIColors.divider)
            RAIFactRow(title: "上传时间", value: acceptedAt.formatted(date: .abbreviated, time: .standard))
          }
          if developerOptions, let errorCode = result?.errorCode {
            Divider().overlay(RAIColors.divider)
            RAIFactRow(title: "错误代码", value: errorCode)
          }
          if let reason = result?.reason {
            // On an uploaded run the reason is only a note about a later copy.
            let note = result?.state == .succeeded
            Divider().overlay(RAIColors.divider)
            Label(reason, systemImage: note ? "info.circle" : "exclamationmark.triangle.fill")
              .font(note ? .caption : .caption.weight(.semibold))
              .foregroundStyle(note ? RAIColors.secondary : RAIColors.primary)
              .fixedSize(horizontal: false, vertical: true)
          }
        }
        .padding(RAISpacing.cardPadding)
        .frame(maxWidth: .infinity, alignment: .leading)
        .raiGlass()

        if !workout.isEligible {
          VStack(alignment: .leading, spacing: 8) {
            CardHeading(title: "来源", icon: "applewatch.slash")
            Text(workout.isExcluded
              ? "这条跑步不是 Apple Watch 记录的，RAI 只分析手表记录的跑步，因此不会上传。"
              : "这条跑步的来源暂时无法确认，不会上传。")
              .font(.caption)
              .foregroundStyle(RAIColors.secondary)
              .fixedSize(horizontal: false, vertical: true)
          }
          .padding(RAISpacing.cardPadding)
          .frame(maxWidth: .infinity, alignment: .leading)
          .raiGlass()
        }

        RAIPrimaryButton(title: result == nil ? "上传这条记录" : "重新上传", icon: "arrow.up.circle") {
          model.syncWorkouts([workout.id])
        }.disabled(!model.canStartWorkoutSync || !workout.isEligible)

        Text("上传后通常 1–2 分钟内完成分析，结果会出现在「运动」中。")
          .font(.caption)
          .foregroundStyle(RAIColors.secondary)
          .fixedSize(horizontal: false, vertical: true)
          .padding(.horizontal, 4)
      }.raiPagePadding()
    }
    .navigationTitle("上传详情")
    .navigationBarTitleDisplayMode(.inline)
    .toolbar { ToolbarItem(placement: .cancellationAction) { Button("关闭") { dismiss() } } }
    .raiScreen()
  }
}

// MARK: - 跑力

struct RunningFitnessEntryCard: View {
  let snapshot: AthleteModelSnapshot?
  var absenceText = "正在计算"

  var body: some View {
    let metric = snapshot?.runningFitness
    let value = metric?.presentationValue
    HStack(spacing: 16) {
      ZStack {
        Circle().stroke(RAIChartStyle.track, lineWidth: 7)
        if let score = value?.overall.score {
          Circle()
            .trim(from: 0, to: max(0, min(score / 100, 1)))
            .stroke(RAIChartStyle.arcGradient, style: StrokeStyle(lineWidth: 7, lineCap: .round))
            .rotationEffect(.degrees(-90))
        }
        Text(ProductFormat.decimal(value?.overall.score, digits: 1))
          .font(.system(.title3, design: .rounded, weight: .bold)).monospacedDigit()
          .foregroundStyle(RAIColors.primary)
      }.frame(width: 64, height: 64)
      VStack(alignment: .leading, spacing: 4) {
        HStack(spacing: 6) {
          Text("跑力").font(.headline).foregroundStyle(RAIColors.primary)
          RAITag(text: value.map { RunningFitnessText.stage($0.status) } ?? absenceText, tone: .neutral)
        }
        Text(subtitle(metric)).font(.caption).foregroundStyle(RAIColors.secondary).lineLimit(2)
      }
      Spacer(minLength: 0)
      Image(systemName: "chevron.right").font(.caption).foregroundStyle(RAIColors.tertiary)
    }.padding(16).frame(maxWidth: .infinity, alignment: .leading).raiGlass()
  }

  private func subtitle(_ metric: RunningFitnessMetric?) -> String {
    guard let metric else { return "单次与长期跑力、四项能力、成绩预测与配速区间" }
    guard let value = metric.presentationValue else {
      return ProductReasonText.runningFitness(
        modelStatus: metric.envelope.modelStatus.rawValue, reason: metric.envelope.displayReason?.rawValue,
        state: metric.envelope.presentationState.rawValue)
    }
    if let range = value.overall.range {
      return "范围 \(ProductFormat.decimal(range.low, digits: 0))–\(ProductFormat.decimal(range.high, digits: 0)) 分 · " + RunningFitnessText.basis(value.overall.basis)
    }
    return RunningFitnessText.basis(value.overall.basis)
  }
}

struct RunningFitnessDetailView: View {
  @Bindable var model: ProductModel
  @AppStorage(ExperimentalMetrics.key) private var showExperimental = false

  var body: some View {
    ScrollView {
      VStack(alignment: .leading, spacing: 16) {
        AthleteRefreshNotice(snapshot: model.data)
        if let snapshot = model.data.athlete, snapshot.supportsPresentation, let metric = snapshot.runningFitness {
          if let value = metric.presentationValue {
            hero(value)
            dimensions(value)
            FieldTestEntryCard(model: model)
            FitnessBasicMetricsCard(metrics: FitnessBasicMetric.metrics(snapshot: snapshot))
            predictions(value)
            zones(value)
            singleRuns(value)
          } else {
            EmptyCard(
              title: "跑力暂不可用",
              detail: ProductReasonText.runningFitness(
                modelStatus: metric.envelope.modelStatus.rawValue, reason: metric.envelope.displayReason?.rawValue,
                state: metric.envelope.presentationState.rawValue))
            FitnessBasicMetricsCard(metrics: FitnessBasicMetric.metrics(snapshot: snapshot))
            FieldTestEntryCard(model: model)
          }
          if showExperimental { researchDiagnostics() }
          NavigationLink {
            RunningFitnessHistoryView(model: model)
          } label: {
            RAIRowLabel(title: "跑力历史", icon: "calendar")
          }.buttonStyle(RAIPressStyle()).accessibilityIdentifier("runningFitness.history")
        } else {
          EmptyCard(
            title: "跑力暂不可用",
            detail: model.configured
              ? (model.data.athlete == nil ? model.data.athleteAbsenceText : "服务器正在更新模型，稍后自动恢复。")
              : "请先连接服务器。")
        }
        MetricsExplainerLink()
      }.raiPagePadding()
    }.navigationTitle("跑力").navigationBarTitleDisplayMode(.inline).raiScreen(.dusk).refreshable { await model.refresh() }
      .task(id: showExperimental) {
        if showExperimental { await model.loadAthleteDiagnostics() }
      }
      .accessibilityIdentifier("screen.runningFitness")
  }

  private func hero(_ value: RunningFitnessValue) -> some View {
    VStack(alignment: .leading, spacing: 12) {
      HStack {
        CardHeading(title: "跑步能力", icon: "figure.run")
        Spacer(minLength: 8)
        RAITag(text: RunningFitnessText.stage(value.status), tone: .neutral)
      }
      FitnessScoreGauge(score: value.overall.score)
      Text(RunningFitnessText.freshness(value.freshness)).font(.caption).foregroundStyle(RAIColors.secondary)
      if let score = value.overall.score, let range = value.overall.range {
        FitnessRangeBar(score: score, range: range)
      }
      Text(RunningFitnessText.basis(value.overall.basis) + (value.overall.range.map { range in
        range.high - range.low > 25 ? "，证据还少，范围较宽" : "" } ?? ""))
        .font(.caption).foregroundStyle(RAIColors.secondary)
      if value.stability.changeUnconfirmed {
        Label("最近一次训练让结果变化较大，等待另一次训练确认。", systemImage: "info.circle")
          .font(.caption).foregroundStyle(RAIColors.graphite)
      }
    }.padding(RAISpacing.cardPaddingLarge).frame(maxWidth: .infinity, alignment: .leading).raiGlass(.prominent)
  }

  private func dimensions(_ value: RunningFitnessValue) -> some View {
    VStack(alignment: .leading, spacing: 16) {
      CardHeading(title: "能力分析", icon: "chart.bar.doc.horizontal")
      Text(value.paceProfile != nil ? "当前跑力下，四类能力与个人配速五区的对应。" : "当前跑力下，四类能力对应的训练配速区间。")
        .font(.caption).foregroundStyle(RAIColors.secondary)
      ForEach(value.dimensions.ordered, id: \.key) { item in
        let thresholdMissing: Bool = {
          guard item.key == "threshold" else { return false }
          if let profile = value.paceProfile {
            return !profile.isAvailable || profile.zones.first(where: { $0.zone == "Z4" }) == nil
          }
          return value.zones.zone(item.value.zone) == nil
        }()
        if thresholdMissing {
          NavigationLink {
            FieldTestCenterView(model: model)
          } label: {
            VStack(alignment: .leading, spacing: 8) {
              FitnessAbilityRow(key: item.key, dimension: item.value, zone: nil, profile: value.paceProfile)
              HStack {
                RAITag(text: "去测试", tone: .emphasis, icon: "stopwatch")
                Spacer(minLength: 8)
                Image(systemName: "chevron.right")
                  .font(.caption.weight(.semibold))
                  .foregroundStyle(RAIColors.tertiary)
                  .accessibilityHidden(true)
              }
            }
            .contentShape(Rectangle())
          }.buttonStyle(RAIPressStyle()).accessibilityIdentifier("runningFitness.threshold.test")
        } else {
          FitnessAbilityRow(key: item.key, dimension: item.value, zone: value.zones.zone(item.value.zone), profile: value.paceProfile)
        }
        if item.key != "sprint" { Divider().overlay(RAIColors.divider) }
      }
    }.padding(RAISpacing.cardPadding).frame(maxWidth: .infinity, alignment: .leading).raiGlass()
      .accessibilityIdentifier("runningFitness.dimensions")
  }

  private func predictions(_ value: RunningFitnessValue) -> some View {
    VStack(alignment: .leading, spacing: 12) {
      CardHeading(title: "成绩预测", icon: "flag.checkered")
      ForEach(value.predictions) { p in
        VStack(alignment: .leading, spacing: 3) {
          HStack(alignment: .firstTextBaseline) {
            Text(RunningFitnessText.distanceName(p.distance)).font(.subheadline.weight(.medium)).foregroundStyle(RAIColors.primary)
            Spacer(minLength: 8)
            Text(RunningFitnessText.raceTime(p.seconds))
              .font(.system(.headline, design: .rounded, weight: .bold)).monospacedDigit()
              .foregroundStyle(RAIColors.primary)
          }
          HStack {
            if let range = p.range {
              Text(RunningFitnessText.raceTime(range.low) + "–" + RunningFitnessText.raceTime(range.high)).font(.caption2).monospacedDigit()
            }
            Spacer()
            Text((p.seconds.map { RunningFitnessText.pace($0 / p.distanceM * 1000) + "/km · " } ?? "")
              + RunningFitnessText.predictionSupport(p.predictionSupport)).font(.caption2).monospacedDigit()
          }.foregroundStyle(RAIColors.secondary)
          if p.longRunCovered == false {
            Text("最近长跑时长还不足以覆盖这个距离").font(.caption2).foregroundStyle(RAIColors.graphite)
          }
        }
        if p.id != value.predictions.last?.id { Divider().overlay(RAIColors.divider) }
      }
    }.padding(RAISpacing.cardPadding).frame(maxWidth: .infinity, alignment: .leading).raiGlass()
      .accessibilityIdentifier("runningFitness.predictions")
  }

  @ViewBuilder private func fiveZoneRows(_ profile: FitnessPaceProfile) -> some View {
    Text(FitnessPaceProfileText.status(profile)).font(.caption2).foregroundStyle(RAIColors.secondary)
      .accessibilityIdentifier("runningFitness.paceProfile.status")
    if profile.isAvailable {
      ForEach(profile.zones) { zone in
        HStack(spacing: 10) {
          Text(zone.zone).font(.caption.bold()).frame(width: 34, height: 26)
            .background(RAIChartStyle.zoneFill(zone.zone), in: Capsule())
            .overlay { Capsule().strokeBorder(Color.white.opacity(0.55), lineWidth: 0.6) }
            .foregroundStyle(RAIChartStyle.zoneForeground(zone.zone))
          Text(FiveZoneText.name(zone: zone.zone, label: zone.label)).font(.subheadline.weight(.semibold))
            .foregroundStyle(RAIColors.primary)
          Spacer(minLength: 4)
          Text(FitnessPaceProfileText.range(zone)).font(.subheadline.weight(.medium)).monospacedDigit()
            .foregroundStyle(RAIColors.primary)
        }
        if zone.id != profile.zones.last?.id { Divider().overlay(RAIColors.divider) }
      }
      Text("用于跑后复盘；课表按课型另给目标" + (profile.validUntil.map { "，有效至 \($0)" } ?? ""))
        .font(.caption2).foregroundStyle(RAIColors.secondary)
    }
  }

  private func zones(_ value: RunningFitnessValue) -> some View {
    VStack(alignment: .leading, spacing: 12) {
      CardHeading(title: value.paceProfile != nil ? "个人配速区间" : "训练配速", icon: "speedometer")
      if let profile = value.paceProfile { fiveZoneRows(profile) }
      let legacyZones = value.paceProfile == nil ? value.zones.zones : []
      ForEach(legacyZones) { zone in
        let available = zone.slowPaceSecondsPerKm != nil
        HStack(spacing: 10) {
          Text(zone.name).font(.caption.bold()).frame(width: 34, height: 26)
            .background(available ? RAIChartStyle.zoneFill(zone.name) : RAIColors.statusNormalFill, in: Capsule())
            .overlay { Capsule().strokeBorder(Color.white.opacity(0.55), lineWidth: 0.6) }
            .foregroundStyle(available ? RAIChartStyle.zoneForeground(zone.name) : RAIColors.tertiary)
          VStack(alignment: .leading, spacing: 2) {
            HStack(spacing: 6) {
              Text(RunningFitnessText.zoneName(zone.name)).font(.subheadline.weight(.semibold))
                .foregroundStyle(RAIColors.primary)
              if zone.schedulable {
                RAITag(text: "计划可用", tone: .neutral)
              }
            }
            Text(RunningFitnessText.zoneSupport(zone)).font(.caption2).foregroundStyle(RAIColors.secondary)
          }
          Spacer(minLength: 4)
          if let pace = RunningFitnessText.zonePace(zone) {
            Text(pace).font(.subheadline.weight(.medium)).monospacedDigit().foregroundStyle(RAIColors.primary)
          } else {
            Text("--").font(.subheadline).foregroundStyle(RAIColors.secondary)
          }
        }
        if zone.id != legacyZones.last?.id { Divider().overlay(RAIColors.divider) }
      }
      let paces = value.racePaces.filter { $0.paceSecondsPerKm != nil && $0.schedulable }
      if !paces.isEmpty {
        Divider().overlay(RAIColors.divider)
        Text("比赛配速参考").font(.caption).foregroundStyle(RAIColors.secondary)
        ForEach(paces) { p in
          HStack {
            Text(RunningFitnessText.distanceName(p.distance)).font(.caption).foregroundStyle(RAIColors.primary)
            Spacer()
            Text(RunningFitnessText.pace(p.paceSecondsPerKm) + "/km").font(.caption.monospacedDigit())
              .foregroundStyle(RAIColors.primary)
            Text("可排课").font(.caption2).foregroundStyle(RAIColors.secondary)
          }
        }
      }
    }.padding(RAISpacing.cardPadding).frame(maxWidth: .infinity, alignment: .leading).raiGlass()
      .accessibilityIdentifier("runningFitness.zones")
  }

  private func singleRuns(_ value: RunningFitnessValue) -> some View {
    VStack(alignment: .leading, spacing: 10) {
      CardHeading(title: "近期单次跑力", icon: "chart.xyaxis.line")
      if let reference = value.referenceDailyScore {
        Text("同口径日常基准 \(ProductFormat.decimal(reference, digits: 1)) 分").font(.caption).foregroundStyle(RAIColors.secondary)
      }
      let scored = value.singleRuns.filter { $0.score != nil }
      if scored.isEmpty {
        Text("近 42 天没有可计算单次跑力的跑步。").font(.caption).foregroundStyle(RAIColors.secondary)
      } else {
        FitnessSinglesChart(runs: scored, reference: value.referenceDailyScore)
      }
      let runs = Array(scored.suffix(3).reversed())
      ForEach(runs) { run in
        HStack(spacing: 8) {
          Text(String(run.day.dropFirst(5)).replacingOccurrences(of: "-", with: "/")).font(.caption.monospacedDigit())
            .foregroundStyle(RAIColors.secondary)
          Spacer()
          Text(ProductFormat.decimal(run.score, digits: 1))
            .font(.system(.subheadline, design: .rounded, weight: .semibold)).monospacedDigit()
            .foregroundStyle(RAIColors.primary)
          if let range = run.range {
            Text("(\(ProductFormat.decimal(range.low, digits: 0))–\(ProductFormat.decimal(range.high, digits: 0)))").font(.caption2).foregroundStyle(RAIColors.secondary)
          }
          RAITag(text: RunningFitnessText.singleStatus(run.status), tone: .neutral)
        }
        if run.id != runs.last?.id { Divider().overlay(RAIColors.divider) }
      }
    }.padding(RAISpacing.cardPadding).frame(maxWidth: .infinity, alignment: .leading).raiGlass()
      .accessibilityIdentifier("runningFitness.singles")
  }

  private func researchDiagnostics() -> some View {
    VStack(alignment: .leading, spacing: 12) {
      CardHeading(title: "进阶指标（实验）", icon: "waveform.path.ecg")
        .accessibilityIdentifier("runningFitness.diagnostics")
      if let diagnostics = model.diagnostics, diagnostics.supportsPresentation {
        if diagnostics.items.isEmpty {
          Text("今天还没有进阶指标。")
            .font(.caption).foregroundStyle(RAIColors.secondary)
        } else {
          ForEach(diagnostics.items) { item in researchRow(item) }
        }
        Text("实验性指标，仅供观察趋势，不参与跑力和训练负荷的计算。")
          .font(.caption2).foregroundStyle(RAIColors.secondary)
      } else if let error = model.diagnosticsError {
        Text(error).font(.caption).foregroundStyle(RAIColors.secondary)
      } else {
        Text("正在读取…").font(.caption).foregroundStyle(RAIColors.secondary)
      }
    }.padding(RAISpacing.cardPadding).frame(maxWidth: .infinity, alignment: .leading).raiGlass()
  }

  private func researchRow(_ item: AthleteDiagnosticItem) -> some View {
    VStack(alignment: .leading, spacing: 4) {
      HStack(alignment: .firstTextBaseline, spacing: 8) {
        Text(researchTitle(item.key)).font(.subheadline.weight(.semibold)).foregroundStyle(RAIColors.primary)
        Spacer(minLength: 6)
        RAITag(text: researchStatusText(item.status), tone: item.isAvailable ? .emphasis : .neutral)
      }
      Text(researchDetail(item)).font(.caption).foregroundStyle(RAIColors.secondary)
      if !item.isAvailable, let code = item.reasonCodes.first {
        Text(researchReasonText(code)).font(.caption2).foregroundStyle(RAIColors.secondary)
      }
    }
    .frame(maxWidth: .infinity, alignment: .leading)
    .padding(.vertical, 2)
    .accessibilityElement(children: .combine)
    .accessibilityIdentifier("runningFitness.diagnostic." + item.key)
  }
}

/// Daily long-term line and single-run points; missing days stay empty.
struct RunningFitnessHistoryView: View {
  @Bindable var model: ProductModel
  @State private var history: RunningFitnessHistory?
  @State private var failed = false

  var body: some View {
    ScrollView {
      LazyVStack(alignment: .leading, spacing: RAISpacing.cardGap) {
        if let history {
          let trendPoints = scoredDays(history.days)
          if trendPoints.count >= 2 {
            VStack(alignment: .leading, spacing: 10) {
              CardHeading(title: "跑力趋势", icon: "chart.xyaxis.line")
              Chart {
                ForEach(trendPoints, id: \.date) { point in
                  AreaMark(x: .value("日期", point.date), y: .value("长期跑力", point.score))
                    .foregroundStyle(RAIChartStyle.accentAreaGradient)
                    .interpolationMethod(.catmullRom)
                  LineMark(x: .value("日期", point.date), y: .value("长期跑力", point.score))
                    .foregroundStyle(RAIChartStyle.accentBlue)
                    .lineStyle(StrokeStyle(lineWidth: 2))
                    .interpolationMethod(.catmullRom)
                }
                ForEach(singlePoints(history.days), id: \.id) { run in
                  PointMark(x: .value("日期", run.date), y: .value("单次跑力", run.score))
                    .foregroundStyle(RAIChartStyle.accentDeep)
                    .symbolSize(28)
                }
              }
              .chartXAxis {
                AxisMarks(values: .automatic(desiredCount: 4)) { _ in
                  AxisGridLine().foregroundStyle(RAIChartStyle.gridLine)
                  AxisValueLabel(format: .dateTime.month(.defaultDigits).day()).foregroundStyle(RAIColors.secondary)
                }
              }
              .chartYAxis {
                AxisMarks(position: .leading, values: .automatic(desiredCount: 4)) {
                  AxisGridLine().foregroundStyle(RAIChartStyle.gridLine)
                  AxisValueLabel().foregroundStyle(RAIColors.secondary)
                }
              }
              .frame(height: 170)
              .accessibilityElement(children: .ignore)
              .accessibilityLabel("跑力历史趋势图，共 \(trendPoints.count) 天")
            }
            .padding(RAISpacing.cardPadding)
            .frame(maxWidth: .infinity, alignment: .leading)
            .raiGlass(.standard)
          }

          if history.days.isEmpty {
            EmptyCard(title: "这段时间没有跑力结果", detail: "同步更多带心率的跑步后，每日跑力历史会出现在这里。", icon: "figure.run")
          } else {
            LazyVStack(alignment: .leading, spacing: 0) {
              CardHeading(title: "每日记录", icon: "calendar")
                .padding(.horizontal, RAISpacing.cardPadding)
                .padding(.top, RAISpacing.cardPadding)
                .padding(.bottom, 8)
              ForEach(history.days) { day in
                VStack(alignment: .leading, spacing: 4) {
                  RAIFactRow(title: day.date, value: ProductFormat.decimal(day.overall.score, digits: 1) + " 分")
                  RAIFlowLayout(spacing: 8, lineSpacing: 2) {
                    Text(RunningFitnessText.stage(day.status)).font(.caption2)
                    if let ref = day.referenceDailyScore { Text("日常基准 " + ProductFormat.decimal(ref, digits: 1)).font(.caption2) }
                    ForEach(day.singleRuns.filter { $0.score != nil }) { run in
                      Text("单次 " + ProductFormat.decimal(run.score, digits: 1)).font(.caption2)
                    }
                  }.foregroundStyle(RAIColors.secondary)
                }
                .padding(.horizontal, RAISpacing.cardPadding)
                .padding(.vertical, 12)
                .frame(maxWidth: .infinity, alignment: .leading)
                .accessibilityIdentifier("runningFitness.history.day")
                if day.id != history.days.last?.id {
                  Divider().overlay(RAIColors.divider)
                    .padding(.horizontal, RAISpacing.cardPadding)
                }
              }
            }
            .raiGlass(.light)
          }
          Text("按当前算法重算后的历史；重算前的结果不与新刻度混合显示。").font(.caption2).foregroundStyle(RAIColors.secondary)
            .padding(.horizontal, 4)
        } else if failed {
          VStack(alignment: .leading, spacing: 10) {
            Text("历史暂不可用").font(.subheadline).foregroundStyle(RAIColors.secondary)
            Button("重试") { Task { await load() } }
              .buttonStyle(RAISecondaryButtonStyle())
          }
          .padding(RAISpacing.cardPadding)
          .frame(maxWidth: .infinity, alignment: .leading)
          .raiGlass(.light)
        } else {
          ProgressView("正在读取历史")
            .frame(maxWidth: .infinity, minHeight: 120)
        }
      }.raiPagePadding()
    }
    .raiScreen(.dusk)
    .navigationTitle("跑力历史")
    .navigationBarTitleDisplayMode(.inline)
    .refreshable { await load() }
    .task { await load() }
  }

  private func scoredDays(_ days: [RunningFitnessDay]) -> [(date: Date, score: Double)] {
    days.compactMap { day in
      guard let score = day.overall.score, score.isFinite, let date = HomeDates.chartDay.date(from: day.date) else { return nil }
      return (date, score)
    }.sorted { $0.date < $1.date }
  }

  private func singlePoints(_ days: [RunningFitnessDay]) -> [(id: String, date: Date, score: Double)] {
    days.flatMap { day -> [(id: String, date: Date, score: Double)] in
      guard let date = HomeDates.chartDay.date(from: day.date) else { return [] }
      return day.singleRuns.compactMap { run in
        guard let score = run.score, score.isFinite else { return nil }
        return (run.workoutID, date, score)
      }
    }
  }

  private func load() async {
    failed = false
    do { history = try await model.loadRunningFitnessHistory() } catch {
      if !Task.isCancelled && history == nil { failed = true }
    }
  }
}

private func researchTitle(_ key: String) -> String {
  switch key {
  case "workout_durability": return "长距离耐力"
  case "aerobic_efficiency": return "有氧效率"
  case "critical_speed": return "临界速度"
  case "load_settling": return "负荷回落"
  default: return "其他指标"
  }
}

private func researchDetail(_ item: AthleteDiagnosticItem) -> String {
  switch item.key {
  case "workout_durability":
    guard let value = item.durability else { return "尚未产生可用结果" }
    var parts: [String] = []
    if let decoupling = value.decoupling {
      parts.append("心率漂移 \(ProductFormat.decimal(decoupling * 100, digits: 1))%")
    }
    if let decay = value.paceDecay {
      parts.append("配速衰减 \(ProductFormat.decimal(decay * 100, digits: 1))%")
    }
    if parts.isEmpty, let ef1 = value.ef1 {
      parts.append("效率因子 \(ProductFormat.decimal(ef1, digits: 2))")
    }
    return parts.isEmpty ? "缺乏稳定的心率或配速对照" : parts.joined(separator: " · ")
  case "aerobic_efficiency":
    guard let value = item.efficiency else { return "尚未产生可用结果" }
    var parts: [String] = []
    if let efficiency = value.efficiencyMPerBeat {
      parts.append("效率 \(ProductFormat.decimal(efficiency, digits: 2)) m/beat")
    }
    if let heartRate = value.heartRateBPM {
      parts.append("心率 \(ProductFormat.decimal(heartRate, digits: 0)) bpm")
    }
    return parts.isEmpty ? "缺乏有效心率区间" : parts.joined(separator: " · ")
  case "critical_speed":
    guard let value = item.criticalSpeed else { return "尚未产生可用结果" }
    var parts: [String] = []
    if let cs = value.csMPS { parts.append("临界速度 \(ProductFormat.decimal(cs, digits: 2)) m/s") }
    if let dPrime = value.dPrimeMeters {
      parts.append("无氧储备 \(ProductFormat.decimal(dPrime, digits: 0)) m")
    }
    if parts.isEmpty { parts.append("有效跑步 \(value.workoutCount) 次") }
    return parts.joined(separator: " · ")
  case "load_settling":
    guard let value = item.loadSettling else { return "尚未产生可用结果" }
    var parts: [String] = []
    if let hours = value.hours { parts.append("回落 \(ProductFormat.decimal(hours, digits: 1)) 小时") }
    if let bucket = value.bucket, !bucket.isEmpty { parts.append("区间 \(bucket) 小时") }
    return parts.isEmpty ? "等待负荷回落基线" : parts.joined(separator: " · ")
  default:
    return "暂无说明"
  }
}

private func researchStatusText(_ status: String) -> String {
  switch status {
  case "available": return "可用"
  case "partial": return "部分可用"
  case "collecting": return "积累中"
  case "unstable": return "不稳定"
  case "stale": return "已过期"
  case "unavailable": return "暂不可用"
  default: return "数据还不够"
  }
}

private func researchReasonText(_ code: String) -> String {
  switch code {
  case "technical_failure": return "结果校验未通过，等待重新计算。"
  case "insufficient_history": return "历史跨度不足，继续训练即可积累。"
  case "insufficient_comparable_runs": return "可比跑步不足。"
  case "too_few_workouts": return "有效跑步次数不足。"
  case "too_few_durations": return "需要覆盖更多不同时长。"
  case "too_few_heart_rate_workouts": return "带心率的跑步不足。"
  case "missing_hr": return "本次跑步缺少有效心率。"
  case "hr_support_low": return "心率覆盖不足。"
  case "steady_support_too_short": return "稳定配速区间过短。"
  case "baseline_missing": return "尚未建立基线。"
  case "coverage_incomplete": return "数据覆盖不完整。"
  case "score_below_threshold": return "质量分数低于阈值。"
  case "degenerate_fit": return "拟合退化，暂不外推。"
  case "loo_cs_unstable": return "留一验证波动过大。"
  case "loo_rmse_high": return "留一验证误差过大。"
  case "source_unknown": return "数据来源未确认。"
  case "terrain_unknown": return "地形信息缺失。"
  case "context_unknown": return "跑步场景未知。"
  case "maximal_annotations_insufficient": return "确认的最大努力次数不足。"
  case "maximal_duration_coverage_insufficient": return "最大努力时长覆盖不足。"
  case "no_qualified_maximal_effort": return "暂无符合条件的最努力跑步。"
  default: return "暂不可用。"
  }
}

// MARK: - 训练负荷

struct TrainingLoadEntryCard: View {
  let points: [TrainingLoadPoint]

  var body: some View {
    let latest = TrainingLoadSeries.latest(points)
    HStack(spacing: 14) {
      VStack(alignment: .leading, spacing: 6) {
        HStack(spacing: 6) {
          Text("训练负荷").font(.headline).foregroundStyle(RAIColors.primary)
        }
        if let latest {
          HStack(spacing: 16) {
            loadFact("体能", latest.fitness, RAIColors.primary)
            loadFact("疲劳", latest.fatigue, RAIColors.graphite)
            loadFact("平衡", latest.balance, RAIColors.primary)
          }
        } else {
          Text("暂无可用的负荷历史").font(.caption).foregroundStyle(RAIColors.secondary)
        }
      }
      Spacer(minLength: 0)
      Image(systemName: "chevron.right").font(.caption).foregroundStyle(RAIColors.tertiary)
    }.padding(16).frame(maxWidth: .infinity, alignment: .leading).raiGlass()
  }

  private func loadFact(_ title: String, _ value: Double?, _ color: Color) -> some View {
    VStack(alignment: .leading, spacing: 2) {
      Text(title).font(.caption2).foregroundStyle(RAIColors.secondary)
      Text(ProductFormat.decimal(value)).font(.subheadline.weight(.semibold)).monospacedDigit()
        .foregroundStyle(color)
    }
  }
}

struct TrainingLoadDetailView: View {
  @Bindable var model: ProductModel
  @Environment(\.dynamicTypeSize) private var typeSize

  private var points: [TrainingLoadPoint] { model.trainingLoadPoints }

  var body: some View {
    ScrollView {
      VStack(alignment: .leading, spacing: 16) {
        if let latest = TrainingLoadSeries.latest(points) {
          summary(latest)
          trend
        } else {
          EmptyCard(
            title: "暂无训练负荷",
            detail: "同步跑步并填写最大心率后，这里会显示体能与疲劳的变化。")
        }
        weekly
        Text(
          "体能反映近 6 周的训练积累，疲劳反映近 1 周的训练压力。平衡 = 体能 − 疲劳：为正说明身体已恢复，为负说明还在消化训练。"
        ).font(.caption).foregroundStyle(RAIColors.secondary)
      }.raiPagePadding()
    }.navigationTitle("训练负荷").navigationBarTitleDisplayMode(.inline).raiScreen(.meadow)
      .refreshable { await model.refresh(); await model.loadTrainingLoadHistory() }
      .task { await model.loadTrainingLoadHistory() }
      .accessibilityIdentifier("screen.trainingLoad")
  }

  private func summary(_ latest: TrainingLoadPoint) -> some View {
    let tiles = Group {
      summaryTile("体能", latest.fitness, "近 6 周")
      summaryTile("疲劳", latest.fatigue, "近 1 周")
      summaryTile("平衡", latest.balance, "体能 − 疲劳")
    }
    return VStack(alignment: .leading, spacing: 12) {
      CardHeading(title: "当前负荷", icon: "chart.line.uptrend.xyaxis")
      if typeSize.isAccessibilitySize {
        VStack(spacing: 10) { tiles }
      } else {
        HStack(spacing: 10) { tiles }
      }
    }.padding(RAISpacing.cardPadding).frame(maxWidth: .infinity, alignment: .leading).raiGlass(.prominent)
  }

  private func summaryTile(
    _ title: String, _ value: Double?, _ caption: String
  ) -> some View {
    VStack(alignment: .leading, spacing: 4) {
      Text(title).font(.caption).foregroundStyle(RAIColors.secondary)
      Text(ProductFormat.decimal(value)).font(.title2.bold()).monospacedDigit()
        .foregroundStyle(RAIColors.primary)
      Text(caption).font(.caption2).foregroundStyle(RAIColors.secondary)
    }.frame(maxWidth: .infinity, alignment: .leading).padding(12)
      .raiInnerSurface(radius: RAIRadius.control)
  }

  private var trend: some View {
    let datedPoints = points.compactMap { point -> (date: Date, fitness: Double?, fatigue: Double?)? in
      guard let date = HomeDates.chartDay.date(from: point.day) else { return nil }
      return (date, point.fitness, point.fatigue)
    }
    let latest = TrainingLoadSeries.latest(points)
    return VStack(alignment: .leading, spacing: 12) {
      CardHeading(title: "体能与疲劳趋势", icon: "waveform.path.ecg")
      Chart(datedPoints, id: \.date) { point in
        if let value = point.fitness {
          LineMark(x: .value("日期", point.date), y: .value("体能", value), series: .value("系列", "体能"))
            .foregroundStyle(RAIChartStyle.accentBlue)
            .lineStyle(StrokeStyle(lineWidth: 2))
            .interpolationMethod(.catmullRom)
        }
        if let value = point.fatigue {
          LineMark(x: .value("日期", point.date), y: .value("疲劳", value), series: .value("系列", "疲劳"))
            .foregroundStyle(RAIChartStyle.accentLavender)
            .lineStyle(StrokeStyle(lineWidth: 1.8, dash: [4, 3]))
            .interpolationMethod(.catmullRom)
        }
      }.chartXAxis {
        AxisMarks(values: .automatic(desiredCount: 4)) { _ in
          AxisGridLine().foregroundStyle(RAIChartStyle.gridLine)
          AxisValueLabel(format: .dateTime.month(.defaultDigits).day()).foregroundStyle(RAIColors.secondary)
        }
      }.chartYAxis {
        AxisMarks(position: .leading) {
          AxisGridLine().foregroundStyle(RAIChartStyle.gridLine)
          AxisValueLabel().foregroundStyle(RAIColors.secondary)
        }
      }
        .frame(height: 210)
        .accessibilityElement(children: .ignore)
        .accessibilityLabel("体能与疲劳趋势图")
        .accessibilityValue(
          latest.map { "最新体能 \(ProductFormat.decimal($0.fitness))，疲劳 \(ProductFormat.decimal($0.fatigue))" } ?? "暂无数据"
        )
      HStack(spacing: 16) {
        legend("体能", RAIChartStyle.accentBlue, dashed: false)
        legend("疲劳", RAIChartStyle.accentLavender, dashed: true)
      }
    }.padding(RAISpacing.cardPadding).frame(maxWidth: .infinity, alignment: .leading).raiGlass(.standard)
  }

  private var weekly: some View {
    let days = HomeDates.rollingWeek(model.data.overview)
    let entries = days.enumerated().map { idx, day in
      let date = day.string("date")
      return (id: date.isEmpty ? "day-\(idx)" : date, index: idx, date: date, load: day.number("load"))
    }
    return VStack(alignment: .leading, spacing: 12) {
      CardHeading(title: "近 7 天负荷", icon: "chart.bar")
      if entries.isEmpty {
        Text("暂无周负荷数据").font(.caption).foregroundStyle(RAIColors.secondary)
      } else {
        Chart(entries, id: \.id) { entry in
          if let load = entry.load {
            BarMark(x: .value("日", entry.index), y: .value("负荷", load), width: .ratio(0.55))
              .foregroundStyle(RAIChartStyle.accentBarGradient).cornerRadius(3)
              .annotation(position: .top, spacing: 3) {
                if load > 0 {
                  Text(ProductFormat.decimal(load))
                    .font(.caption2.monospacedDigit())
                    .foregroundStyle(RAIColors.secondary)
                }
              }
              .accessibilityLabel(shortDay(entry.date))
              .accessibilityValue("负荷 \(ProductFormat.decimal(load))")
          }
        }.chartXAxis {
          AxisMarks(values: Array(0..<entries.count)) { value in
            AxisValueLabel {
              let idx = value.as(Int.self) ?? 0
              Text(entries.indices.contains(idx) ? shortDay(entries[idx].date) : "").font(.caption2).foregroundStyle(RAIColors.secondary)
            }
          }
        }.chartYAxis(.hidden).frame(height: 146)
          .accessibilityLabel("近 7 天每日负荷")
      }
    }.padding(RAISpacing.cardPadding).frame(maxWidth: .infinity, alignment: .leading).raiGlass()
  }

  private func legend(_ title: String, _ color: Color, dashed: Bool) -> some View {
    HStack(spacing: 5) {
      if dashed {
        HStack(spacing: 2) {
          Circle().fill(color).frame(width: 3.5, height: 3.5)
          Circle().fill(color).frame(width: 3.5, height: 3.5)
        }
      } else {
        Circle().fill(color).frame(width: 7, height: 7)
      }
      Text(title).font(.caption2).foregroundStyle(RAIColors.secondary)
    }
  }
}

private func shortDay(_ day: String) -> String {
  guard day.count >= 10 else { return day }
  return String(day.suffix(5))
}

/// Score marker on the 0–100 scale with the model range drawn around it.
struct FitnessRangeBar: View {
  let score: Double
  let range: FitnessRange
  private static let markerSize: CGFloat = 16
  var body: some View {
    VStack(alignment: .leading, spacing: 4) {
      GeometryReader { geo in
        let w = geo.size.width
        let x = { (v: Double) in CGFloat(max(0, min(100, v)) / 100) * w }
        let start = x(range.low)
        let end = x(range.high)
        let barWidth = min(w, max(6, end - start))
        let barStart = min(start, max(0, w - barWidth))
        let frac = CGFloat(max(0, min(100, score)) / 100)
        ZStack(alignment: .leading) {
          Capsule().fill(RAIChartStyle.track).frame(height: 8)
            .overlay { Capsule().strokeBorder(RAIColors.divider, lineWidth: 0.5) }
          Capsule().fill(RAIChartStyle.accentBlue.opacity(0.35))
            .frame(width: barWidth, height: 8).offset(x: barStart)
          RAIGaugeMarker(size: Self.markerSize, strokeWidth: 2.5)
            .offset(x: frac * max(0, w - Self.markerSize))
        }.frame(height: Self.markerSize)
      }.frame(height: Self.markerSize)
      HStack {
        Text("0").font(.caption2)
        Spacer()
        Text("范围 \(ProductFormat.decimal(range.low, digits: 0))–\(ProductFormat.decimal(range.high, digits: 0)) 分").font(.caption2.weight(.semibold))
        Spacer()
        Text("100").font(.caption2)
      }.foregroundStyle(RAIColors.secondary).monospacedDigit()
    }.accessibilityElement(children: .ignore)
      .accessibilityLabel("范围 \(Int(range.low.rounded())) 到 \(Int(range.high.rounded())) 分")
  }
}

/// Single-run scores with their sensitivity ranges and the same-policy
/// baseline. Days without a score are simply absent.
struct FitnessSinglesChart: View {
  let runs: [FitnessSingleBrief]
  let reference: Double?
  private static let parser: DateFormatter = {
    let f = DateFormatter()
    f.calendar = Calendar(identifier: .gregorian)
    f.locale = Locale(identifier: "en_US_POSIX")
    f.timeZone = TimeZone(identifier: "UTC")
    f.dateFormat = "yyyy-MM-dd"
    return f
  }()
  private func yDomain(_ values: [(Double, FitnessRange?)]) -> ClosedRange<Double> {
    var lo = reference ?? 50, hi = reference ?? 50
    for (score, range) in values {
      lo = min(lo, range?.low ?? score, score)
      hi = max(hi, range?.high ?? score, score)
    }
    lo = max(0, (lo - 5).rounded(.down))
    hi = min(100, (hi + 5).rounded(.up))
    return lo...max(hi, lo + 10)
  }
  var body: some View {
    let points = runs.compactMap { run -> (Date, Double, FitnessRange?, String)? in
      guard let score = run.score, let day = Self.parser.date(from: run.day) else { return nil }
      return (day, score, run.range, run.workoutID)
    }
    Chart {
      if let reference {
        RuleMark(y: .value("日常基准", reference))
          .foregroundStyle(RAIChartStyle.accentLavender.opacity(0.75))
          .lineStyle(StrokeStyle(lineWidth: 1.2, dash: [4, 3]))
      }
      ForEach(points, id: \.3) { point in
        if let range = point.2 {
          RuleMark(x: .value("日期", point.0), yStart: .value("低", range.low), yEnd: .value("高", range.high))
            .foregroundStyle(RAIChartStyle.accentBlue.opacity(0.32)).lineStyle(StrokeStyle(lineWidth: 4, lineCap: .round))
        }
        PointMark(x: .value("日期", point.0), y: .value("单次跑力", point.1))
          .foregroundStyle(RAIChartStyle.accentDeep).symbolSize(42)
      }
    }
    .chartYScale(domain: yDomain(points.map { ($0.1, $0.2) }))
    .chartXAxis {
      AxisMarks(values: .automatic(desiredCount: 4)) { _ in
        AxisGridLine().foregroundStyle(RAIChartStyle.gridLine)
        AxisValueLabel(format: .dateTime.month(.defaultDigits).day(), centered: true).foregroundStyle(RAIColors.secondary)
      }
    }
    .chartYAxis {
      AxisMarks(position: .leading, values: .automatic(desiredCount: 4)) {
        AxisGridLine().foregroundStyle(RAIChartStyle.gridLine)
        AxisValueLabel().foregroundStyle(RAIColors.secondary)
      }
    }
    .frame(height: 160)
    .accessibilityLabel("近期单次跑力图，共 \(points.count) 次")
  }
}
