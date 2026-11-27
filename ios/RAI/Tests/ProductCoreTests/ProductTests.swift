import Foundation
import ProductCore
import SyncCore
import Testing

struct ProductTests {
  @Test func pendingIntentIncludesTheEntireSemanticPayload() {
    let baseline = ProcessInfo.processInfo.environment["RAI_MAINTENANCE_BASELINE"] == "1"
    let original = ProductCommand(
      path: "/v2/training/plans/p/overrides",
      body: .object([
        "commandID": .string("original"), "overrideID": .string("override"),
        "operation": .string("edit"), "sessionID": .string("s"), "path": .string("distanceM"),
        "value": .int(5000), "expectedOverrideRevision": .int(0),
      ]))
    #expect(original.hasSameIntent(as: original))
    for (key, value) in [
      ("value", JSON.int(8000)), ("targetOverrideID", .string("other")),
      (
        "session",
        .object(["distanceM": .int(8000), "date": .string("2026-10-30"), "type": .string("LONG")])
      ),
    ] {
      var changed = original.body.fields
      changed[key] = value
      let proposal = ProductCommand(path: original.path, body: .object(changed))
      #expect(original.hasSameIntent(as: proposal) == baseline)
    }
    for (operation, key, old, new) in [
      ("move", "value", JSON.string("2026-10-29"), JSON.string("2026-10-30")),
      ("revoke", "targetOverrideID", .string("X"), .string("Y")),
      ("add", "session", .object(["distanceM": .int(5000)]), .object(["distanceM": .int(8000)])),
    ] {
      var a = original.body.fields
      a["operation"] = .string(operation)
      a[key] = old
      var b = a
      b[key] = new
      #expect(
        ProductCommand(path: original.path, body: .object(a)).hasSameIntent(
          as:
            ProductCommand(path: original.path, body: .object(b))) == baseline)
    }
  }
  @Test func pendingSubmissionRequiresTheExactOriginalIdentity() async throws {
    let dir = FileManager.default.temporaryDirectory.appendingPathComponent(UUID().uuidString)
    defer { try? FileManager.default.removeItem(at: dir) }
    let original = ProductCommand(
      path: "/v2/training/plans/p/overrides",
      body: .object([
        "commandID": .string(Wire.id()), "overrideID": .string(Wire.id()),
        "operation": .string("edit"), "sessionID": .string("s"), "path": .string("distanceM"),
        "value": .int(5000), "expectedOverrideRevision": .int(0),
      ]))
    let journal = try ProductJournal(directory: dir)
    try await journal.stage(original)
    let reopened = try ProductJournal(directory: dir)
    let pending = await reopened.pending()
    #expect(try original.resolvingPending(pending) == original)
    var draft = original.body.fields
    draft["commandID"] = .string(Wire.id())
    draft["overrideID"] = .string(Wire.id())
    draft["value"] = .number(5000)
    let sameIntent = ProductCommand(path: original.path, body: .object(draft))
    #expect(original.hasSameIntent(as: sameIntent))
    #expect(throws: SyncFailure.self) { try sameIntent.resolvingPending(pending) }
    draft["value"] = .int(8000)
    let changed = ProductCommand(path: original.path, body: .object(draft))
    #expect(throws: SyncFailure.self) { try changed.resolvingPending(pending) }
    #expect(await reopened.pending() == original)
    // Confirming the old receipt releases the pending identity. A new draft
    // remains a separate command, even after restart or a definitive rejection.
    try await reopened.finish(original, result: .object([:]))
    #expect(try changed.resolvingPending(await reopened.pending()) == changed)
    #expect(changed.id != original.id && changed.body["value"] == .int(8000))
    try await reopened.stage(changed)
    try await reopened.discardRejected()
    #expect(changed.body["value"] == .int(8000))
  }
  @Test func manualAndCreateDraftChangesAreDistinct() {
    let manual: JSON = .object([
      "distanceM": .int(5000), "type": .string("EASY"), "date": .string("2026-10-29"),
    ])
    let add = ProductCommand(
      path: "/p/overrides", body: .object(["operation": .string("add"), "session": manual]))
    for (key, value) in [
      ("distanceM", JSON.int(8000)), ("type", .string("LONG")), ("date", .string("2026-10-30")),
    ] {
      var session = manual.fields
      session[key] = value
      var body = add.body.fields
      body["session"] = .object(session)
      let changed = ProductCommand(path: add.path, body: .object(body))
      #expect(!add.hasSameIntent(as: changed))
      #expect(throws: SyncFailure.self) { try changed.resolvingPending(add) }
    }
    let create = ProductCommand(
      path: "/v2/training/plans", body: .object(["config": .object(["weeks": .int(8)])]))
    let changed = ProductCommand(
      path: create.path, body: .object(["config": .object(["weeks": .int(12)])]))
    #expect(!create.hasSameIntent(as: changed))
    #expect(throws: SyncFailure.self) { try changed.resolvingPending(create) }
  }
  @Test func missingAndQualityAreNotZero() {
    var state = ProductSnapshot()
    #expect(state.metric("readiness") == nil)
    state.state = .object([
      "metrics": .array([
        .object([
          "metric": .string("readiness"), "value": .int(0), "quality": .string("partial"),
          "algorithmVersion": .string("v1"),
        ])
      ])
    ])
    #expect(state.metric("readiness") == 0)
    state.state = .object([
      "metrics": .array([
        .object([
          "metric": .string("readiness"), "value": .int(72), "quality": .string("insufficient"),
          "algorithmVersion": .string("v1"),
        ])
      ])
    ])
    #expect(state.metric("readiness") == nil)
    #expect(ProductFormat.distance(nil) == "--")
    #expect(ProductFormat.pace(nil) == "--")
    #expect(ProductFormat.pace(0.3) == "5′00″")
  }
  @Test func effectivePresentationUsesServerFields() {
    let raw: JSON = .object([
      "sessionID": .string("slot"), "type": .string("EASY"), "distanceM": .int(7000),
      "durationS": .int(0), "status": .string("scheduled"), "modifiedByUser": .bool(true),
    ])
    let session = ProductSession(raw)
    #expect(session.runnable && session.modified)
    #expect(session.distance == 7000 && session.duration == 0)
    var snapshot = ProductSnapshot()
    snapshot.plan = .object(["effective": .object(["sessions": .array([raw])])])
    #expect(snapshot.sessions == [session])
  }
  @Test func immutableCommandSurvivesReopenAndLostACK() async throws {
    let dir = FileManager.default.temporaryDirectory.appendingPathComponent(UUID().uuidString)
    defer { try? FileManager.default.removeItem(at: dir) }
    let store = try ProductJournal(directory: dir)
    try await store.bind("synthetic-dataset")
    let cmd = ProductCommand(
      path: "/v2/training/plans/p/overrides",
      body: .object([
        "commandID": .string(Wire.id()), "overrideID": .string(Wire.id()), "value": .int(7000),
      ]), observedEffectiveID: "v2")
    try await store.stage(cmd)
    let reopened = try ProductJournal(directory: dir)
    #expect(await reopened.pending() == cmd)
    try await reopened.stage(cmd)
    await #expect(throws: SyncFailure.self) {
      try await reopened.stage(
        ProductCommand(path: cmd.path, body: .object(["commandID": .string(Wire.id())])))
    }
    await #expect(throws: SyncFailure.self) { try await reopened.bind("other-dataset") }
    try await reopened.finish(cmd, result: .object(["executionID": .string("synthetic-execution")]))
    let final = try ProductJournal(directory: dir)
    #expect(await final.pending() == nil)
    #expect(await final.executionIDs() == ["synthetic-execution"])
  }
  @Test func journalKeepsAWeekOfFinishedSessions() async throws {
    let dir = FileManager.default.temporaryDirectory.appendingPathComponent(UUID().uuidString)
    defer { try? FileManager.default.removeItem(at: dir) }
    // A journal written before finishedSessions existed still opens.
    try FileManager.default.createDirectory(at: dir, withIntermediateDirectories: true)
    try Data(#"{"binding":"synthetic-dataset","executions":["e0"]}"#.utf8)
      .write(to: dir.appendingPathComponent("product-commands.json"))
    let store = try ProductJournal(directory: dir)
    #expect(await store.executionIDs() == ["e0"])
    #expect(await store.finishedSessionIDs().isEmpty)
    func finish(_ execution: String, session: String, date: String, status: String) async throws {
      let cmd = ProductCommand(path: "/v2/training/executions/\(execution)/changes", body: .object(["commandID": .string(Wire.id())]))
      try await store.stage(cmd)
      try await store.finish(cmd, result: .object([
        "executionID": .string(execution), "sessionID": .string(session), "status": .string(status),
        "snapshot": .object(["sessionID": .string(session), "date": .string(date)]),
      ]))
    }
    try await finish("e1", session: "old", date: "2026-11-17", status: "completed")
    try await finish("e2", session: "skip", date: "2026-11-24", status: "skipped")
    try await finish("e3", session: "started", date: "2026-11-25", status: "started")
    #expect(await store.finishedSessionIDs() == ["old", "skip"])
    // A later start on another session keeps the finished ones; anything older
    // than a week before the newest record is dropped.
    try await finish("e4", session: "today", date: "2026-11-25", status: "completed")
    let reopened = try ProductJournal(directory: dir)
    #expect(await reopened.finishedSessionIDs() == ["skip", "today"])
    #expect(await reopened.executionIDs() == ["e0", "e1", "e2", "e3", "e4"])
  }
  @Test func journalBindMigratesLegacyBaseURLPrefixForSameDataset() async throws {
    let dir = FileManager.default.temporaryDirectory.appendingPathComponent(UUID().uuidString)
    defer { try? FileManager.default.removeItem(at: dir) }
    let datasetSuffix = "svc:ds:ep"
    let store = try ProductJournal(directory: dir)
    try await store.bind("https://a.synthetic.invalid:" + datasetSuffix)
    try await store.bind(datasetSuffix, matchingDataset: datasetSuffix)
    try await store.bind(datasetSuffix, matchingDataset: datasetSuffix)
    await #expect(throws: SyncFailure.self) {
      try await store.bind("svc:other:ep", matchingDataset: "svc:other:ep")
    }
  }
  @Test func rejectedCommandRetainsDraftUntilExplicitReview() async throws {
    let dir = FileManager.default.temporaryDirectory.appendingPathComponent(UUID().uuidString)
    defer { try? FileManager.default.removeItem(at: dir) }
    let store = try ProductJournal(directory: dir)
    let cmd = ProductCommand(
      path: "/v2/training/plans/p/overrides",
      body: .object([
        "commandID": .string(Wire.id()), "expectedOverrideRevision": .int(2), "value": .int(7000),
      ]), observedEffectiveID: "v2")
    try await store.stage(cmd)
    #expect(await store.pending()?.body["value"] == .int(7000))
    try await store.discardRejected()
    #expect(await store.pending() == nil)
  }
  @Test func commandReceiptCannotAcknowledgeAnotherExecution() throws {
    let eid = Wire.id()
    let sid = Wire.id()
    let version = Wire.id()
    let command = ProductCommand(
      path: "/v2/training/executions",
      body: .object([
        "executionID": .string(eid), "sessionID": .string(sid),
        "effectiveVersionID": .string(version),
      ]))
    let result: JSON = .object([
      "executionID": .string(eid), "sessionID": .string(sid),
      "effectiveVersionID": .string(version), "revision": .int(1), "status": .string("started"),
      "snapshot": .object(["sessionID": .string(sid)]),
    ])
    try command.validate(result)
    var wrong = result.fields
    wrong["sessionID"] = .string(Wire.id())
    #expect(throws: SyncFailure.receiptMismatch) { try command.validate(.object(wrong)) }
    wrong = result.fields
    wrong["revision"] = .int(2)
    #expect(throws: SyncFailure.receiptMismatch) { try command.validate(.object(wrong)) }
  }
  @Test func regeneratedEffectiveProjectionKeepsServerValues() {
    let monday: JSON = .object([
      "sessionID": .string("mon"), "type": .string("EASY"), "date": .string("2026-10-26"),
      "distanceM": .int(7000), "modifiedByUser": .bool(true),
    ])
    let saturday: JSON = .object([
      "sessionID": .string("sun"), "type": .string("LONG"), "date": .string("2026-10-31"),
      "distanceM": .int(10000), "modifiedByUser": .bool(true),
    ])
    var value = ProductSnapshot()
    value.plan = .object(["effective": .object(["sessions": .array([monday, saturday])])])
    #expect(value.sessions[0].distance == 7000)
    #expect(value.sessions[1].date == "2026-10-31" && value.sessions[1].distance == 10000)
  }

  @Test func malformedTransportResponseKeepsUnknownCommit() {
    #expect(
      !ProductWriteFailure.isDefinitiveRejection(UploadError(code: "invalid_response", status: 422))
    )
    #expect(
      !ProductWriteFailure.isDefinitiveRejection(
        UploadError(code: "oversized_response", status: 422)))
    #expect(
      ProductWriteFailure.isDefinitiveRejection(
        UploadError(code: "invalid_training_override", status: 422)))
    #expect(
      ProductWriteFailure.isDefinitiveRejection(
        UploadError(code: "training_request_too_large", status: 413)))
    #expect(
      ProductWriteFailure.isDefinitiveRejection(
        UploadError(code: "unsupported_media_type", status: 415)))
    #expect(
      ProductWriteFailure.isDefinitiveRejection(
        UploadError(code: "unsupported_content_encoding", status: 415)))
    #expect(
      !ProductWriteFailure.isDefinitiveRejection(
        UploadError(code: "training_response_requires_pagination", status: 413)))
  }

  @Test func staleSessionAndMissingPlanNeverLockTheWriteQueue() {
    // The session left the plan: the draft is a conflict the user reviews.
    let stale = UploadError(code: "training_session_not_found", status: 404)
    #expect(ProductWriteFailure.isConflict(stale) && !ProductWriteFailure.isDefinitiveRejection(stale))
    #expect(ProductWriteFailure.isConflict(UploadError(code: "override_revision_conflict", status: 409)))
    // The plan is gone: nothing to review, the write is dropped.
    let gone = UploadError(code: "training_not_found", status: 404)
    #expect(ProductWriteFailure.isDefinitiveRejection(gone) && !ProductWriteFailure.isConflict(gone))
    // An interrupted body read and unknown 404s stay queued and are resent.
    for error in [UploadError(code: "body_read_failed", status: 400), UploadError(code: "not_found", status: 404)] {
      #expect(!ProductWriteFailure.isConflict(error) && !ProductWriteFailure.isDefinitiveRejection(error))
    }
  }

  @Test func modelInputRejectionDropsRefusalsAndKeepsInterruptedReadsQueued() {
    for definitive in [
      UploadError(code: "model_input_subject_not_found", status: 404),
      UploadError(code: "model_input_not_found", status: 404),
      UploadError(code: "model_input_conflict", status: 409),
      UploadError(code: "workout_effort_already_confirmed", status: 409),
      UploadError(code: "model_input_too_large", status: 413),
      UploadError(code: "unsupported_media_type", status: 415),
      UploadError(code: "unsupported_content_encoding", status: 415),
      UploadError(code: "invalid_model_input", status: 422),
      UploadError(code: "tt30_main_incomplete", status: 422),
      // Route or proxy refusals would otherwise block every later input.
      UploadError(code: "not_found", status: 404),
      UploadError(code: "unexpected_http_status", status: 404),
      UploadError(code: "unexpected_http_status", status: 413),
      UploadError(code: "unexpected_http_status", status: 415),
    ] {
      #expect(ProductWriteFailure.isDefinitiveModelInputRejection(definitive))
    }
    for retryable in [
      UploadError(code: "body_read_failed", status: 400),
      UploadError(code: "unauthorized", status: 401),
      UploadError(code: "request_timeout", status: 408),
      UploadError(code: "invalid_response", status: 422),
      UploadError(code: "oversized_response", status: 422),
      UploadError(code: "invalid_http_response", status: 422),
      UploadError(code: "device_rate_exceeded", status: 429),
      UploadError(code: "database_lock_timeout", status: 503),
      UploadError(code: "network_-1005", status: 0),
    ] {
      #expect(!ProductWriteFailure.isDefinitiveModelInputRejection(retryable))
    }
  }

  @Test func successfulGenerationDoesNotShowAnErrorSentinel() {
    var data = ProductSnapshot()
    data.plan = .object([
      "generationState": .string("succeeded"), "lastErrorCode": .string("SUCCEEDED"),
    ])
    #expect(data.generationFailure == nil)
    data.plan = .object([
      "generationState": .string("queued"), "lastErrorCode": .string("old_failure"),
    ])
    #expect(data.generationFailure == nil)
    data.plan = .object([
      "generationState": .string("failed"), "lastErrorCode": .string("insufficient_context"),
    ])
    #expect(data.generationFailure == "insufficient_context")
  }

}

@Test func productFormattingAndReasonTextAreDeterministic() {
  #expect(ProductFormat.decimal(72.6, digits: 0) == "73")
  #expect(ProductFormat.decimal(51.46, digits: 1) == "51.5")
  #expect(ProductFormat.decimal(Double.infinity, digits: 1) == "--")
  #expect(ProductReasonText.text(for: "data_stale") == "近期没有新数据")
  #expect(ProductReasonText.text(for: "sensitivity_unbounded") == "数据还不够")
  #expect(ProductReasonText.text(for: nil, state: "collecting") == "积累中")
  #expect(ProductReasonText.independenceNotice.contains("独立来源"))
  #expect(!ProductReasonText.independenceNotice.contains("最大能力"))
  #expect(ProductReasonText.experimentalLabel == "实验")
}

@Suite struct QueuedOverrideRebaseTests {
  @Test func secondQueuedOverrideMovesOntoTheRevisionTheFirstProduced() {
    let path = "/v2/training/plans/plan-1/overrides"
    let first = ProductCommand(path: path, body: .object(["overrideID": .string("o1"), "expectedOverrideRevision": .int(3)]), observedEffectiveID: "e3")
    let second = ProductCommand(path: path, body: .object(["overrideID": .string("o2"), "expectedOverrideRevision": .int(3), "sessionID": .string("s2")]), observedEffectiveID: "e3")
    let plan = JSON.object(["overrideRevision": .int(4), "effective": .object(["effectiveVersionID": .string("e4")])])
    let rebased = second.rebased(after: first, plan: plan)
    #expect(rebased.body["expectedOverrideRevision"] == .int(4) && rebased.observedEffectiveID == "e4")
    #expect(rebased.body["sessionID"] == .string("s2") && rebased.id == second.id)
    // Another plan, or a non-override write, is left alone.
    let other = ProductCommand(path: "/v2/training/plans/plan-2/overrides", body: first.body)
    #expect(second.rebased(after: other, plan: plan) == second)
    let execution = ProductCommand(path: "/v2/training/executions", body: .object(["executionID": .string("x")]))
    #expect(execution.rebased(after: first, plan: plan) == execution)
  }
}
@Suite struct ReadinessLowNoticeTests {
  @Test func lowNoticeRequiresFiniteKnownLowValue() {
    #expect(ProductReasonText.lowReadinessNotice(score: nil) == nil)
    #expect(ProductReasonText.lowReadinessNotice(score: .nan) == nil)
    #expect(ProductReasonText.lowReadinessNotice(score: 50) == nil)
    #expect(ProductReasonText.lowReadinessNotice(score: 40)?.contains("不会自动改写") == true)
  }
}

@Suite struct RecoveryLevelTextTests {
  @Test func threeLevelsAndUnknown() {
    #expect(ProductReasonText.recoveryLevel("normal") == "与个人基线一致")
    #expect(ProductReasonText.recoveryLevel("mild_deviation") == "轻度偏离基线")
    #expect(ProductReasonText.recoveryLevel("marked_deviation") == "明显偏离基线")
    #expect(ProductReasonText.recoveryLevel(nil) == nil)
    #expect(ProductReasonText.recoveryLevel("other") == nil)
  }

  @Test func decodesOptionalDeviationLevel() throws {
    let base = #"{"score":82,"unit":"score_0_100","baselineState":"established","hrv":{"availability":"fresh","relativeToBaseline":"no_adverse_deviation"},"rhr":{"availability":"fresh","relativeToBaseline":"no_adverse_deviation"},"sleep":{"availability":"fresh","relativeToBaseline":"below_baseline"}"#
    let with = try JSONDecoder().decode(RecoveryValue.self, from: Data((base + #","deviationLevel":"mild_deviation"}"#).utf8))
    let without = try JSONDecoder().decode(RecoveryValue.self, from: Data((base + "}").utf8))
    #expect(with.deviationLevel == "mild_deviation")
    #expect(without.deviationLevel == nil)
  }

  @Test func mapsRecoveryComponentStatesAndFallbacks() throws {
    func state(_ avail: String, _ rel: String) throws -> RecoveryComponentState {
      let json = #"{"availability":"\#(avail)","relativeToBaseline":"\#(rel)"}"#
      return try JSONDecoder().decode(RecoveryComponentState.self, from: Data(json.utf8))
    }
    #expect(try ProductReasonText.recoveryComponent(key: "hrv", state: state("observed", "no_adverse_deviation"), compact: true) == RecoveryComponentDisplay(label: "正常", tone: .normal))
    #expect(try ProductReasonText.recoveryComponent(key: "hrv", state: state("observed", "below_baseline"), compact: true) == RecoveryComponentDisplay(label: "偏低", tone: .adverse))
    #expect(try ProductReasonText.recoveryComponent(key: "hrv", state: state("observed", "below_baseline"), compact: false) == RecoveryComponentDisplay(label: "低于基线", tone: .adverse))
    #expect(try ProductReasonText.recoveryComponent(key: "rhr", state: state("historical_mean", "above_baseline"), compact: true) == RecoveryComponentDisplay(label: "偏高", tone: .adverse))
    #expect(try ProductReasonText.recoveryComponent(key: "rhr", state: state("historical_mean", "above_baseline"), compact: false) == RecoveryComponentDisplay(label: "高于基线", tone: .adverse))
    #expect(try ProductReasonText.recoveryComponent(key: "sleep", state: state("observed", "below_baseline"), compact: true) == RecoveryComponentDisplay(label: "不足", tone: .adverse))
    #expect(try ProductReasonText.recoveryComponent(key: "sleep", state: state("observed", "below_baseline"), compact: false) == RecoveryComponentDisplay(label: "低于目标", tone: .adverse))
    #expect(try ProductReasonText.recoveryComponent(key: "hrv", state: state("default_baseline", "unknown"), compact: true) == RecoveryComponentDisplay(label: "缺失", tone: .neutral))
    #expect(try ProductReasonText.recoveryComponent(key: "hrv", state: state("missing_after_sync", "unknown"), compact: false) == RecoveryComponentDisplay(label: "缺失", tone: .neutral))
    #expect(try ProductReasonText.recoveryComponent(key: "rhr", state: state("user_entered", "unknown"), compact: true) == RecoveryComponentDisplay(label: "手填", tone: .neutral))
    #expect(try ProductReasonText.recoveryComponent(key: "rhr", state: state("user_entered", "unknown"), compact: false) == RecoveryComponentDisplay(label: "手填基准", tone: .neutral))
    #expect(try ProductReasonText.recoveryComponent(key: "hrv", state: state("observed", "unknown"), compact: true) == RecoveryComponentDisplay(label: "积累中", tone: .neutral))
    #expect(try ProductReasonText.recoveryComponent(key: "hrv", state: state("observed", "unknown"), compact: false) == RecoveryComponentDisplay(label: "基线积累中", tone: .neutral))
    #expect(try ProductReasonText.recoveryComponent(key: "hrv", state: state("sync_pending", "unknown"), compact: false) == RecoveryComponentDisplay(label: "同步中", tone: .neutral))
    #expect(try ProductReasonText.recoveryComponent(key: "hrv", state: state("conflict", "unknown"), compact: false) == RecoveryComponentDisplay(label: "来源冲突", tone: .neutral))
    #expect(try ProductReasonText.recoveryComponent(key: "hrv", state: state("", "unknown"), compact: false) == RecoveryComponentDisplay(label: "未知", tone: .neutral))
    #expect(try ProductReasonText.recoveryComponent(key: "hrv", state: state("observed", "future_code"), compact: false) == RecoveryComponentDisplay(label: "偏离基线", tone: .adverse))
  }
}

@Suite struct AthleteTrainingLoadHistoryTests {
  @Test func mapsAcuteValueAndComponents() throws {
    let raw = #"{"metric":"trainingLoad","view":"revised","points":[{"date":"2026-11-02","metric":"trainingLoad","state":"available","unit":"RAI_AU/day","modelVersion":"m","payloadVersion":"p","value":52,"reasonCodes":[],"components":{"chronic":55.5,"balance":3.5,"dailyLoad":60}},{"date":"2026-11-01","metric":"trainingLoad","state":"unavailable","unit":"RAI_AU/day","modelVersion":"m","payloadVersion":"p","value":null,"reasonCodes":[]}],"nextCursor":null,"assignment":{"stackID":"s","version":1}}"#
    struct Points: Decodable { let points: [AthleteHistoryPoint] }
    let page = try JSONDecoder().decode(Points.self, from: Data(raw.utf8))
    let points = TrainingLoadSeries.points(fromAthlete: page.points)
    #expect(points.map(\.day) == ["2026-11-01", "2026-11-02"])
    #expect(points[1].fatigue == 52 && points[1].fitness == 55.5 && points[1].balance == 3.5 && points[1].dailyLoad == 60)
    #expect(points[0].hasLoad == false)
    #expect(TrainingLoadSeries.latest(points)?.day == "2026-11-02")
  }
}
