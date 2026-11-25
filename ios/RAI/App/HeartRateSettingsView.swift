import Foundation
import SwiftUI
import SyncCore
import ProductCore

struct HeartRateSettingsView: View {
  @Bindable var model: ProductModel
  @Environment(\.dismiss) private var dismiss
  @Environment(\.dynamicTypeSize) private var typeSize
  @State private var maximum = ""
  @State private var resting = ""
  @State private var originalMax: JSON?
  @State private var originalRest: JSON?
  @State private var originalMode = "automatic"
  @State private var observedMax: JSON?
  @State private var observedRest: JSON?
  @State private var adoptedMax: Double?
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

        if maximumSuggestion != nil || restingSuggestion != nil {
          VStack(alignment: .leading, spacing: 12) {
            CardHeading(title: "心率建议", icon: "sparkles")
            if let value = maximumSuggestion {
              VStack(alignment: .leading, spacing: 8) {
                Text("最大心率建议 · \(Int(value)) bpm")
                  .font(.headline)
                  .foregroundStyle(RAIColors.primary)
                Text("跑步中观测到更高的连续 30 秒心率中位数，可作为最大心率参考。")
                  .font(.footnote)
                  .foregroundStyle(RAIColors.secondary)
                  .fixedSize(horizontal: false, vertical: true)
                Button("采用为最大心率") { maximum = String(Int(value)); adoptedMax = value }
                  .buttonStyle(RAISecondaryButtonStyle())
                  .accessibilityIdentifier("hr-settings.use-observed")
              }
            }
            if maximumSuggestion != nil && restingSuggestion != nil {
              Divider().overlay(RAIColors.divider)
            }
            if let value = restingSuggestion {
              VStack(alignment: .leading, spacing: 8) {
                Text("静息心率建议 · \(Int(value)) bpm")
                  .font(.headline)
                  .foregroundStyle(RAIColors.primary)
                Text("近期健康数据中有 \(observedRest?["sampleDays"].integer ?? 0) 天静息心率观测，数值较稳定。")
                  .font(.footnote)
                  .foregroundStyle(RAIColors.secondary)
                  .fixedSize(horizontal: false, vertical: true)
                Button("采用为静息心率") { resting = String(Int(value)); adoptedRest = value }
                  .buttonStyle(RAISecondaryButtonStyle())
                  .accessibilityIdentifier("hr-settings.use-resting-observed")
              }
            }
            Text("采用建议只会填入数值，点保存后生效。")
              .font(.caption)
              .foregroundStyle(RAIColors.secondary)
              .fixedSize(horizontal: false, vertical: true)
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
  private var maximumSuggestion: Double? {
    HRSettingDraft.maximumSuggestion(observedMax, current: Double(maximum))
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
    let (response, canWrite) = await model.loadHRSettingsV3()
    supported = canWrite
    loadFailed = response == nil
    guard let response else { loading = false; return }
    originalMax = nil; originalRest = nil; originalMode = "automatic"
    observedMax = response["observedMaxHR"]; observedRest = response["observedRestingHR"]
    if case .object = response["savedHRSettings"] {
      let saved = response["savedHRSettings"]
      if case .object = saved["maxHR"] { originalMax = saved["maxHR"] }
      originalMode = saved["restingHR"].string("mode").isEmpty ? "automatic" : saved["restingHR"].string("mode")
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
    adoptedMax = nil; adoptedRest = nil
    loading = false
  }
  private func save() {
    guard valid, let max = Double(maximum) else { return }
    let payload = HRSettingDraft.simplePatch(maximum: max, resting: Double(resting), originalMaximum: originalMax,
      originalResting: originalRest, originalMode: originalMode, suggestedMaximum: adoptedMax, suggestedResting: adoptedRest)
    guard !payload.isEmpty else { message = "设置没有变化。"; return }
    busy = true
    Task {
      message = await model.submitModelInput(kind: "hr_reference", payload: payload,
        effectiveFrom: Calendar.current.startOfDay(for: Date()), schemaVersion: "rai.hr_reference/3")
      busy = false
      if message == nil { dismiss() }
    }
  }
}
