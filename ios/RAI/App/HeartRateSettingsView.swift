import Foundation
import SwiftUI
import SyncCore
import ProductCore

struct HeartRateSettingsView: View {
  @Bindable var model: ProductModel
  /// The run the user came from, when opened from a Workout's HRmax hint.
  var entry: HRSuggestionEntry? = nil
  @Environment(\.dismiss) private var dismiss
  @Environment(\.dynamicTypeSize) private var typeSize
  @State private var maximum = ""
  @State private var resting = ""
  @State private var originalMax: JSON?
  @State private var originalRest: JSON?
  @State private var originalMode = "automatic"
  @State private var observedMax: JSON?
  @State private var observedRest: JSON?
  @State private var resolvedMax: JSON = .null
  @State private var resolvedRest: JSON = .null
  @State private var datasetTimeZone: TimeZone?
  @State private var adoptedMax: Double?
  @State private var adoptedMaxAt: Date?
  @State private var adoptedRest: Double?
  @State private var supported = false
  @State private var loading = true
  @State private var busy = false
  @State private var loadFailed = false
  @State private var message: String?

  var body: some View {
    ScrollView {
      VStack(alignment: .leading, spacing: RAISpacing.cardGap) {
        VStack(alignment: .leading, spacing: 14) {
          CardHeading(title: "心率设置", icon: "heart")
          heartRateField("最大心率", placeholder: "填写最大心率", value: $maximum, id: "hr-settings.max")
          Divider().overlay(RAIColors.divider)
          heartRateField("静息心率", placeholder: "可留空", value: $resting, id: "hr-settings.resting")
          if let restingStatus {
            Text(restingStatus)
              .font(.caption)
              .foregroundStyle(RAIColors.secondary)
              .fixedSize(horizontal: false, vertical: true)
              .accessibilityIdentifier("hr-settings.resting-status")
          }
          Text("填写后固定使用，直到你再次修改。静息心率留空时，自动参考健康数据。保存后从今天起用于计算。")
            .font(.caption)
            .foregroundStyle(RAIColors.secondary)
            .fixedSize(horizontal: false, vertical: true)
        }
        .padding(RAISpacing.cardPadding)
        .frame(maxWidth: .infinity, alignment: .leading)
        .raiGlass(.prominent)

        if loading {
          HStack(spacing: 10) {
            ProgressView().controlSize(.small)
            Text("正在读取设置…").font(.subheadline).foregroundStyle(RAIColors.secondary)
          }
          .padding(RAISpacing.cardPadding)
          .frame(maxWidth: .infinity, alignment: .leading)
          .raiGlass()
        } else if loadFailed {
          VStack(alignment: .leading, spacing: 10) {
            Text("暂时无法读取心率设置，请重试。")
              .font(.subheadline)
              .foregroundStyle(RAIColors.primary)
              .fixedSize(horizontal: false, vertical: true)
            Button("重新读取") { Task { await load() } }
              .buttonStyle(RAISecondaryButtonStyle())
          }
          .padding(RAISpacing.cardPadding)
          .frame(maxWidth: .infinity, alignment: .leading)
          .raiGlass()
        }

        if !loading && !loadFailed && (legacyMax || legacyRest) {
          VStack(alignment: .leading, spacing: 10) {
            Text("这是旧版心率设置，计算结果都标为估计。保存一次即可确认为当前设置，从今天起使用。")
              .font(.subheadline)
              .foregroundStyle(RAIColors.primary)
              .fixedSize(horizontal: false, vertical: true)
            if legacyRest && !resting.isEmpty {
              Text("静息心率建议留空，改用健康数据的自动基线；固定值的结果仍是估计。")
                .font(.footnote)
                .foregroundStyle(RAIColors.secondary)
                .fixedSize(horizontal: false, vertical: true)
              Button("静息心率改用自动健康数据") { resting = ""; adoptedRest = nil }
                .buttonStyle(RAISecondaryButtonStyle())
                .accessibilityIdentifier("hr-settings.legacy-resting-automatic")
            }
          }
          .padding(RAISpacing.cardPadding)
          .frame(maxWidth: .infinity, alignment: .leading)
          .raiGlass()
          .accessibilityIdentifier("hr-settings.legacy-confirm")
        }

        if maximumState != .none || restingSuggestion != nil {
          VStack(alignment: .leading, spacing: 12) {
            CardHeading(title: "心率建议", icon: "sparkles")
            switch maximumState {
            case .suggest(let value, let observedAt, let day):
              VStack(alignment: .leading, spacing: 8) {
                Text("最大心率建议 · \(Int(value)) bpm")
                  .font(.headline)
                  .foregroundStyle(RAIColors.primary)
                Text("跑步中观测到持续 15 秒以上的更高心率，可作为最大心率参考。" + (day.map { "来自 \(Self.dayLabel($0)) 的跑步。" } ?? ""))
                  .font(.footnote)
                  .foregroundStyle(RAIColors.secondary)
                  .fixedSize(horizontal: false, vertical: true)
                Button("采用为最大心率") { maximum = String(Int(value)); adoptedMax = value; adoptedMaxAt = observedAt }
                  .buttonStyle(RAISecondaryButtonStyle())
                  .accessibilityIdentifier("hr-settings.use-observed")
              }
            case .adopted(let value):
              Text("已填入最大心率 \(Int(value)) bpm，点保存后生效。")
                .font(.footnote)
                .foregroundStyle(RAIColors.primary)
                .fixedSize(horizontal: false, vertical: true)
                .accessibilityIdentifier("hr-settings.max-adopted")
            case .covered(let peak):
              Text("当前最大心率已不低于这次跑步的 15 秒峰值 \(Int(peak)) bpm，无需更新。")
                .font(.footnote)
                .foregroundStyle(RAIColors.secondary)
                .fixedSize(horizontal: false, vertical: true)
                .accessibilityIdentifier("hr-settings.max-suggestion-note")
            case .none:
              EmptyView()
            }
            if maximumState != .none && restingSuggestion != nil {
              Divider().overlay(RAIColors.divider)
            }
            if let value = restingSuggestion {
              VStack(alignment: .leading, spacing: 8) {
                Text("静息心率建议 · \(Int(value)) bpm")
                  .font(.headline)
                  .foregroundStyle(RAIColors.primary)
                Text("你填写的固定值与近期健康数据（\(observedRest?.number("sampleDays").map { Int($0) } ?? 0) 天稳定观测）相差 3 bpm 以上。改用自动后，每次计算都取跑前的健康数据基线。")
                  .font(.footnote)
                  .foregroundStyle(RAIColors.secondary)
                  .fixedSize(horizontal: false, vertical: true)
                Button("改用自动健康数据") { resting = ""; adoptedRest = nil }
                  .buttonStyle(RAISecondaryButtonStyle())
                  .accessibilityIdentifier("hr-settings.use-resting-automatic")
                Button("更新固定值为 \(Int(value)) bpm") { resting = String(Int(value)); adoptedRest = value }
                  .buttonStyle(RAISecondaryButtonStyle())
                  .accessibilityIdentifier("hr-settings.use-resting-observed")
              }
            }
            if restingSuggestion != nil || maximumState.awaitsSave {
              Text("采用建议只会填入数值，点保存后生效。")
                .font(.caption)
                .foregroundStyle(RAIColors.secondary)
                .fixedSize(horizontal: false, vertical: true)
            }
          }
          .padding(RAISpacing.cardPadding)
          .frame(maxWidth: .infinity, alignment: .leading)
          .raiGlass()
        }

        if !loading && !loadFailed && !supported {
          RAINotice(text: "服务器暂不支持心率设置，请更新服务器后再保存。")
        }
        if let validationMessage {
          RAINotice(text: validationMessage)
        }
        if let message {
          RAINotice(text: message, kind: .info)
        }
        if model.pendingModelInput != nil {
          RAINotice(text: "上一次修改正在提交，联网后会自动完成。", kind: .info)
        }
        RAIPrimaryButton(title: busy ? "保存中…" : "保存", icon: "checkmark") { save() }
          .disabled(!valid || busy || loading || !supported || loadFailed)
          .accessibilityIdentifier("hr-settings.save")
      }.raiPagePadding()
    }
    .scrollDismissesKeyboard(.interactively)
    .raiKeyboardDoneToolbar()
    .tint(RAIColors.graphite)
    .navigationTitle("静息与最大心率")
    .navigationBarTitleDisplayMode(.inline)
    .raiScreen(.forest)
    .accessibilityIdentifier("screen.hr-settings")
    .disabled(busy)
    .onChange(of: maximum) { _, newValue in
      if Double(newValue) != adoptedMax { adoptedMax = nil; adoptedMaxAt = nil }
    }
    .onChange(of: resting) { _, newValue in
      if Double(newValue) != adoptedRest { adoptedRest = nil }
    }
    .task { await load() }
  }

  private func heartRateField(_ title: String, placeholder: String, value: Binding<String>, id: String) -> some View {
    let layout = typeSize.isAccessibilitySize
      ? AnyLayout(VStackLayout(alignment: .leading, spacing: 8))
      : AnyLayout(HStackLayout(alignment: .center, spacing: 12))
    return layout {
      Text(title)
        .font(RAITypography.rowTitle)
        .foregroundStyle(RAIColors.primary)
      if !typeSize.isAccessibilitySize { Spacer(minLength: 8) }
      HStack(spacing: 6) {
        TextField(placeholder, text: value)
          .keyboardType(.numberPad)
          .textFieldStyle(.plain)
          .font(.subheadline)
          .monospacedDigit()
          .foregroundStyle(RAIColors.primary)
          .multilineTextAlignment(typeSize.isAccessibilitySize ? .leading : .trailing)
          .accessibilityLabel(title)
          .accessibilityIdentifier(id)
        Text("bpm")
          .font(.caption)
          .foregroundStyle(RAIColors.secondary)
      }
      .padding(.horizontal, 12)
      .padding(.vertical, 9)
      .frame(maxWidth: typeSize.isAccessibilitySize ? .infinity : 170)
      .raiInnerSurface(radius: RAIRadius.control)
    }.disabled(loading || loadFailed)
  }
  private var maximumState: MaximumSuggestionState {
    HRSettingDraft.maximumSuggestionState(observedMax, entry: entry, saved: originalMax?.number("value"), draft: Double(maximum),
      adopted: adoptedMax, now: Date(), timeZone: datasetTimeZone)
  }
  private var legacyMax: Bool { HRSettingDraft.isLegacy(resolvedMax) }
  private var legacyRest: Bool { HRSettingDraft.isLegacy(resolvedRest) }
  /// The resting line under the field: the resolved automatic source while
  /// automatic stays saved, a hint while clearing a fixed value, and a note
  /// that a fixed value is an estimate when automatic data would be usable.
  private var restingStatus: String? {
    guard !loading, !loadFailed else { return nil }
    if resting.isEmpty {
      return originalMode == "automatic" ? HeartRateReferenceText.automaticResting(resolvedRest) : "保存后改为自动参考健康数据。"
    }
    if originalMode == "automatic", HRSettingDraft.keepsAutomaticBackup(Double(resting), originalResting: originalRest) {
      return "自动参考健康数据；数据不足时使用这个备用值。改动后按固定值保存。"
    }
    if case .object = observedRest { return "固定值的计算结果标为估计；留空可使用健康数据的自动基线。" }
    return nil
  }
  private static func dayLabel(_ day: String) -> String {
    let parts = day.split(separator: "-").compactMap { Int($0) }
    return parts.count == 3 ? "\(parts[1]) 月 \(parts[2]) 日" : day
  }
  private var restingSuggestion: Double? {
    HRSettingDraft.restingSuggestion(observedRest, current: Double(resting), maximum: Double(maximum))
  }
  private var validationMessage: String? {
    if !maximum.isEmpty, Double(maximum).map({ !$0.isFinite || $0 < 30 || $0 >= 220 }) ?? true { return "最大心率须为 30–219 bpm。" }
    if !resting.isEmpty {
      guard let rest = Double(resting), rest.isFinite, rest >= 30, rest < 220 else { return "静息心率须为 30–219 bpm。" }
      if let max = Double(maximum), rest >= max { return "静息心率须低于最大心率。" }
    }
    return nil
  }
  private var valid: Bool { Double(maximum) != nil && validationMessage == nil }

  private func load() async {
    loading = true
    let (response, canWrite, timeZone) = await model.loadHRSettingsV3()
    supported = canWrite
    datasetTimeZone = timeZone
    loadFailed = response == nil
    guard let response else { loading = false; return }
    originalMax = nil; originalRest = nil; originalMode = "automatic"
    observedMax = response["observedMaxHR"]; observedRest = response["observedRestingHR"]
    resolvedMax = response["resolvedHRReference"]["maxHR"]; resolvedRest = response["resolvedHRReference"]["restingHR"]
    if case .object = response["savedHRSettings"] {
      let saved = response["savedHRSettings"]
      if case .object = saved["maxHR"] { originalMax = saved["maxHR"] }
      originalMode = saved["restingHR"].string("mode").isEmpty ? "automatic" : saved["restingHR"].string("mode")
      // The app writes "manual + value" or "automatic + null"; an automatic
      // backup value (API-only) is shown and kept automatic while unchanged.
      if case .object = saved["restingHR"]["manualValue"] { originalRest = saved["restingHR"]["manualValue"] }
    } else if case .object = response["hrReference"] {
      let old = response["hrReference"]
      originalMax = .object(["value": old["maxHR"], "basis": .string("user_setting"), "method": old["method"], "unit": .string("bpm"), "measuredAt": old["measuredAt"]])
      if let value = old.number("restingHR") {
        originalRest = HRSettingDraft.value(value, method: "user_entered", basis: "user_setting", measuredAt: nil)
        originalMode = "manual"
      }
    }
    maximum = originalMax?.number("value").map { String(format: "%g", $0) } ?? ""
    resting = originalRest?.number("value").map { String(format: "%g", $0) } ?? ""
    adoptedMax = nil; adoptedMaxAt = nil; adoptedRest = nil
    loading = false
  }
  private func save() {
    guard valid, let max = Double(maximum) else { return }
    let payload = HRSettingDraft.simplePatch(maximum: max, resting: Double(resting), originalMaximum: originalMax,
      originalResting: originalRest, originalMode: originalMode, suggestedMaximum: adoptedMax, suggestedMaximumObservedAt: adoptedMaxAt,
      suggestedResting: adoptedRest, confirmLegacyMaximum: legacyMax, confirmLegacyResting: legacyRest)
    guard !payload.isEmpty else { message = "设置没有变化。"; return }
    busy = true
    Task {
      message = await model.submitModelInput(kind: "hr_reference", payload: payload,
        effectiveFrom: HRSettingDraft.effectiveFrom(now: Date(), timeZone: datasetTimeZone), schemaVersion: "rai.hr_reference/3")
      busy = false
      if message == nil { dismiss() }
    }
  }
}
