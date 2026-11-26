import Foundation
import Testing
import SyncCore
@testable import ProductCore

struct HeartRateReferenceTests {
  @Test func simpleFormPreservesUnchangedDatesAndSavesNewValuesWithoutInventingDates() {
    let date = Date(timeIntervalSince1970: 1_700_000_000)
    let max = HRSettingDraft.value(190, method: "field_max_test", basis: "measured", measuredAt: date)
    let rest = HRSettingDraft.value(50, method: "user_entered", basis: "measured", measuredAt: date)
    let patch = HRSettingDraft.simplePatch(maximum: 195, resting: 50, originalMaximum: max, originalResting: rest, originalMode: "manual", suggestedMaximum: 195)
    #expect(patch["restingHR"] == nil)
    #expect(patch["maxHR"]?["measuredAt"] == .null)
    #expect(patch["maxHR"]?.string("basis") == "user_setting")
    #expect(patch["maxHR"]?.string("method") == "wearable_estimate")
    #expect(HRSettingDraft.simplePatch(maximum: 190, resting: 50, originalMaximum: max, originalResting: rest, originalMode: "manual").isEmpty)
  }
  @Test func filledRestingValueIsFixedAndClearingReturnsToAutomatic() {
    let max = HRSettingDraft.value(190, method: "user_entered", basis: "user_setting", measuredAt: nil)
    let rest = HRSettingDraft.value(50, method: "user_entered", basis: "user_setting", measuredAt: nil)
    // A value typed in automatic mode (no saved backup) becomes a fixed value.
    let fixed = HRSettingDraft.simplePatch(maximum: 190, resting: 50, originalMaximum: max, originalResting: nil, originalMode: "automatic")
    #expect(fixed["restingHR"]?.string("mode") == "manual")
    let clear = HRSettingDraft.simplePatch(maximum: 190, resting: nil, originalMaximum: max, originalResting: rest, originalMode: "manual")
    #expect(clear["restingHR"]?.string("mode") == "automatic")
    #expect(clear["restingHR"]?["manualValue"] == .null)
    #expect(clear["maxHR"] == nil)
  }
  @Test func suggestionsNeverLowerMaximumOrRepeatInsignificantRestingChanges() {
    let value = JSON.object(["value": .int(190)])
    #expect(HRSettingDraft.maximumSuggestion(value, current: 195) == nil)
    #expect(HRSettingDraft.maximumSuggestion(value, current: 190) == nil)
    #expect(HRSettingDraft.maximumSuggestion(value, current: 185) == 190)
    let resting = JSON.object(["value": .int(52)])
    #expect(HRSettingDraft.restingSuggestion(resting, current: 50, maximum: 190) == nil)
    #expect(HRSettingDraft.restingSuggestion(resting, current: 55, maximum: 190) == 52)
    #expect(HRSettingDraft.restingSuggestion(resting, current: nil, maximum: 50) == nil)
    // Automatic mode (empty field) never suggests a fixed resting value.
    #expect(HRSettingDraft.restingSuggestion(resting, current: nil, maximum: 190) == nil)
    #expect(HRSettingDraft.maximumSuggestion(.object(["value": .number(220)]), current: nil) == nil)
  }
  @Test func maximumOnlyChangeDoesNotResubmitRestingMeasurement() {
    let date = Date(timeIntervalSince1970: 1_700_000_000)
    let max = HRSettingDraft.value(190, method: "user_entered", basis: "user_setting", measuredAt: nil)
    let rest = HRSettingDraft.value(50, method: "user_entered", basis: "measured", measuredAt: date)
    let update = HRSettingDraft.value(195, method: "user_entered", basis: "user_setting", measuredAt: nil)
    let patch = HRSettingDraft.patch(maximum: update, resting: rest, mode: "manual", originalMaximum: max, originalResting: rest, originalMode: "manual")
    #expect(patch["maxHR"] == update)
    #expect(patch["restingHR"] == nil)
    #expect(rest["measuredAt"].text != nil)
  }
  @Test func automaticAndExplicitClearAreRetained() {
    let max = HRSettingDraft.value(190, method: "user_entered", basis: "user_setting", measuredAt: nil)
    let rest = HRSettingDraft.value(50, method: "user_entered", basis: "user_setting", measuredAt: nil)
    let patch = HRSettingDraft.patch(maximum: max, resting: nil, mode: "automatic", originalMaximum: max, originalResting: rest, originalMode: "manual")
    #expect(patch["maxHR"] == nil)
    #expect(patch["restingHR"]?["mode"] == .string("automatic"))
    #expect(patch["restingHR"]?["manualValue"] == .null)
    #expect(max["measuredAt"] == .null)
  }
  @Test func decodedIntegerValuesDoNotCauseAnUnrelatedUpdate() throws {
    let original = try JSON.decode(Data(#"{"value":190,"basis":"user_setting","method":"user_entered","unit":"bpm"}"#.utf8))
    let value = HRSettingDraft.value(190, method: "user_entered", basis: "user_setting", measuredAt: nil)
    #expect(HRSettingDraft.patch(maximum: value, resting: nil, mode: "automatic", originalMaximum: original, originalResting: nil, originalMode: "automatic").isEmpty)
  }
  @Test func adoptedPeakSavedUnchangedIsAMeasurementAndTypedValueIsNot() {
    let peakAt = Date(timeIntervalSince1970: 1_790_000_000)
    let max = HRSettingDraft.value(185, method: "user_entered", basis: "user_setting", measuredAt: nil)
    let adopted = HRSettingDraft.simplePatch(maximum: 194, resting: nil, originalMaximum: max, originalResting: nil, originalMode: "automatic",
      suggestedMaximum: 194, suggestedMaximumObservedAt: peakAt)
    #expect(adopted["maxHR"]?.string("basis") == "measured")
    #expect(adopted["maxHR"]?.string("method") == "wearable_estimate")
    #expect(adopted["maxHR"]?["measuredAt"].text.flatMap(HRSettingDraft.date) == peakAt)
    #expect(adopted["restingHR"] == nil)
    let edited = HRSettingDraft.simplePatch(maximum: 193, resting: nil, originalMaximum: max, originalResting: nil, originalMode: "automatic",
      suggestedMaximum: 194, suggestedMaximumObservedAt: peakAt)
    #expect(edited["maxHR"]?.string("basis") == "user_setting")
    #expect(edited["maxHR"]?["measuredAt"] == .null)
    // Without an observation time the adopted value stays a setting.
    let undated = HRSettingDraft.simplePatch(maximum: 194, resting: nil, originalMaximum: max, originalResting: nil, originalMode: "automatic", suggestedMaximum: 194)
    #expect(undated["maxHR"]?.string("basis") == "user_setting")
  }
  @Test func legacyValuesCanBeConfirmedUnchangedWithoutTheirOldDate() {
    let date = Date(timeIntervalSince1970: 1_700_000_000)
    let legacyMax = HRSettingDraft.value(190, method: "field_max_test", basis: "user_setting", measuredAt: date)
    let legacyRest = HRSettingDraft.value(52, method: "user_entered", basis: "user_setting", measuredAt: nil)
    #expect(HRSettingDraft.simplePatch(maximum: 190, resting: 52, originalMaximum: legacyMax, originalResting: legacyRest, originalMode: "manual").isEmpty)
    let confirmed = HRSettingDraft.simplePatch(maximum: 190, resting: 52, originalMaximum: legacyMax, originalResting: legacyRest, originalMode: "manual",
      confirmLegacyMaximum: true, confirmLegacyResting: true)
    #expect(confirmed["maxHR"]?.number("value") == 190)
    #expect(confirmed["maxHR"]?.string("basis") == "user_setting")
    #expect(confirmed["maxHR"]?.string("method") == "field_max_test")
    #expect(confirmed["maxHR"]?["measuredAt"] == .null)
    #expect(confirmed["restingHR"]?.string("mode") == "manual")
    #expect(confirmed["restingHR"]?["manualValue"].number("value") == 52)
    // Confirming the maximum while clearing resting switches resting to automatic.
    let automatic = HRSettingDraft.simplePatch(maximum: 190, resting: nil, originalMaximum: legacyMax, originalResting: legacyRest, originalMode: "manual",
      confirmLegacyMaximum: true, confirmLegacyResting: true)
    #expect(automatic["maxHR"] != nil)
    #expect(automatic["restingHR"]?.string("mode") == "automatic")
    #expect(automatic["restingHR"]?["manualValue"] == .null)
  }
  @Test func untouchedAutomaticBackupStaysAutomatic() {
    let max = HRSettingDraft.value(185, method: "user_entered", basis: "user_setting", measuredAt: nil)
    let backup = HRSettingDraft.value(52, method: "user_entered", basis: "user_setting", measuredAt: nil)
    // Only the maximum changes: resting is not rewritten to manual.
    let onlyMax = HRSettingDraft.simplePatch(maximum: 190, resting: 52, originalMaximum: max, originalResting: backup, originalMode: "automatic")
    #expect(onlyMax["maxHR"] != nil)
    #expect(onlyMax["restingHR"] == nil)
    // Changing the backup value makes it a fixed setting.
    let changed = HRSettingDraft.simplePatch(maximum: 185, resting: 55, originalMaximum: max, originalResting: backup, originalMode: "automatic")
    #expect(changed["restingHR"]?.string("mode") == "manual")
    // A manual value stays manual.
    let manual = HRSettingDraft.simplePatch(maximum: 190, resting: 52, originalMaximum: max, originalResting: backup, originalMode: "manual")
    #expect(manual["restingHR"] == nil)
  }
  @Test func effectiveFromUsesTheDatasetCalendar() throws {
    let shanghai = try #require(TimeZone(identifier: "Asia/Shanghai"))
    // 2026-11-25 20:30 in New York is 2026-11-26 09:30 in Shanghai.
    let now = try #require(ISO8601DateFormatter().date(from: "2026-11-26T01:30:00Z"))
    #expect(HRSettingDraft.effectiveFrom(now: now, timeZone: shanghai) == ISO8601DateFormatter().date(from: "2026-11-25T16:00:00Z"))
    let newYork = try #require(TimeZone(identifier: "America/New_York"))
    #expect(HRSettingDraft.effectiveFrom(now: now, timeZone: newYork) == ISO8601DateFormatter().date(from: "2026-11-25T05:00:00Z"))
    // DST start day in New York: midnight is still 05:00Z (EST).
    let dst = try #require(ISO8601DateFormatter().date(from: "2026-03-08T20:00:00Z"))
    #expect(HRSettingDraft.effectiveFrom(now: dst, timeZone: newYork) == ISO8601DateFormatter().date(from: "2026-03-08T05:00:00Z"))
  }
  @Test func maximumSuggestionFromAWorkoutNeverOpensAnEmptyPage() throws {
    let now = try #require(ISO8601DateFormatter().date(from: "2026-11-25T12:00:00Z"))
    let shanghai = TimeZone(identifier: "Asia/Shanghai")
    let observed = JSON.object(["value": .int(190), "date": .string("2026-11-20"), "observedAt": .string("2026-11-19T23:30:00Z"), "policyVersion": .string("rai.hr_suggestions/1")])
    let serverAt = ISO8601DateFormatter().date(from: "2026-11-19T23:30:00Z")
    func state(_ observed: JSON?, _ entry: HRSuggestionEntry?, saved: Double?, draft: Double?, adopted: Double? = nil) -> MaximumSuggestionState {
      HRSettingDraft.maximumSuggestionState(observed, entry: entry, saved: saved, draft: draft, adopted: adopted, now: now, timeZone: shanghai)
    }
    #expect(state(observed, nil, saved: 185, draft: 185) == .suggest(value: 190, observedAt: serverAt, day: "2026-11-20"))
    #expect(state(observed, nil, saved: 190, draft: 190) == .none)
    #expect(state(observed, nil, saved: nil, draft: nil) == .suggest(value: 190, observedAt: serverAt, day: "2026-11-20"))
    // The run's own peak wins when higher (for example before its feature is cached).
    let runAt = try #require(ISO8601DateFormatter().date(from: "2026-11-24T22:00:00Z"))
    let entry = HRSuggestionEntry(value: 193, workoutID: "run", startedAt: runAt)
    #expect(state(observed, entry, saved: 185, draft: 185) == .suggest(value: 193, observedAt: runAt, day: "2026-11-25"))
    // Adopted but not saved: keep the reminder, never claim it is covered.
    #expect(state(observed, entry, saved: 185, draft: 193, adopted: 193) == .adopted(value: 193))
    #expect(state(observed, entry, saved: 185, draft: 193, adopted: 193).awaitsSave)
    #expect(state(observed, nil, saved: 185, draft: 190, adopted: 190) == .adopted(value: 190))
    // Typing the exact suggested value by hand keeps the adopt button available,
    // while saving directly without clicking it remains a user setting.
    #expect(state(observed, entry, saved: 185, draft: 193, adopted: nil) == .suggest(value: 193, observedAt: runAt, day: "2026-11-25"))
    #expect(state(observed, nil, saved: 185, draft: 190, adopted: nil) == .suggest(value: 190, observedAt: serverAt, day: "2026-11-20"))
    // Editing away from an adopted suggestion offers the suggestion again.
    #expect(state(observed, entry, saved: 185, draft: 191, adopted: 193) == .suggest(value: 193, observedAt: runAt, day: "2026-11-25"))
    // The user typed past the suggestion: nothing to suggest.
    #expect(state(observed, entry, saved: 185, draft: 200) == .none)
    // The saved setting was raised since: explain instead of an empty card.
    #expect(state(observed, entry, saved: 195, draft: 195) == .covered(peak: 193))
    #expect(!state(observed, entry, saved: 195, draft: 195).awaitsSave)
    // A run older than a year is neither offered nor claimed covered.
    let old = HRSuggestionEntry(value: 199, workoutID: "old", startedAt: now.addingTimeInterval(-400 * 86_400))
    #expect(state(nil, old, saved: 185, draft: 185) == .none)
    #expect(state(nil, old, saved: 205, draft: 205) == .none)
  }
  @Test func automaticRestingStatusFollowsTheResolvedSource() {
    #expect(HeartRateReferenceText.automaticResting(.null) == nil)
    let standard = JSON.object(["source": .string("baseline_28d"), "value": .number(51.5), "sampleDays": .int(20), "status": .string("complete")])
    #expect(HeartRateReferenceText.automaticResting(standard)?.contains("28 天基线 52 bpm（20 天记录）") == true)
    let sparse = JSON.object(["source": .string("baseline_sparse"), "value": .int(53), "sampleDays": .int(5)])
    #expect(HeartRateReferenceText.automaticResting(sparse)?.contains("稀疏") == true)
    let none = JSON.object(["source": .string("unavailable"), "value": .null])
    #expect(HeartRateReferenceText.automaticResting(none)?.contains("不足 3 天") == true)
    #expect(HRSettingDraft.isLegacy(.object(["reasonCodes": .array([.string("legacy_date_semantics")])])))
    #expect(!HRSettingDraft.isLegacy(.object(["reasonCodes": .array([])])))
  }
}
