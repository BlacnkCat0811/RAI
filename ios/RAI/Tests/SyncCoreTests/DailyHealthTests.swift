import Foundation
import Synchronization
import Testing
@testable import SyncCore

private func dailyACK(_ raw: Data) throws -> JSON {
    let body = try JSON.decode(raw)
    var fields: [String: JSON] = ["version": .int(1), "requestSHA256": .string(Wire.hash(raw)), "ingestStatus": .string("committed"), "commitRevision": .int(1)]
    fields["analysisStatus"] = .string("awaiting_model_implementation"); fields["deleteStatus"] = .string("none")
    fields["counts"] = .object(Dictionary(uniqueKeysWithValues: ["inserted", "unchanged", "deleted", "tombstoned", "suppressed"].map { ($0, JSON.int(0)) }))
    for key in ["batchID", "datasetID", "datasetEpoch", "collectorEpoch", "streamID", "clientSeq"] { fields[key] = body[key] }
    return .object(fields)
}
final class DailyUploader: FileUploader, Sendable {
    enum Mode: Sendable { case success, offline, lostACK, internalError, wrongACK }
    struct State { var mode: Mode = .success; var hashes: [String] = []; var discarded: [String] = [] }
    let state = Mutex(State())
    func response(_ request: URLRequest, file: URL, identity: String) async throws -> UploadResponse {
        let raw = try Data(contentsOf: file)
        let mode = state.withLock { value in value.hashes.append(Wire.hash(raw)); return value.mode }
        switch mode {
        case .offline, .lostACK: throw URLError(.networkConnectionLost)
        case .internalError: return UploadResponse(data: Data("{\"code\":\"internal_error\"}".utf8), status: 500, contentType: "application/json")
        case .wrongACK: return UploadResponse(data: try JSON.object(["ingestStatus": .string("committed")]).data(), status: 200, contentType: "application/json")
        case .success: return UploadResponse(data: try dailyACK(raw).data(), status: 200, contentType: "application/json")
        }
    }
    func upload(_ request: URLRequest, file: URL, identity: String) async throws -> (Data, Int, TimeInterval?) { let r = try await response(request, file: file, identity: identity); return (r.data, r.status, r.retryAfter) }
    func discardCachedResult(_ identity: String) { state.withLock { $0.discarded.append(identity) } }
}
private func dailyFixture() async throws -> (OutboxStore, URL) {
    let directory = FileManager.default.temporaryDirectory.appendingPathComponent("rai-daily-" + Wire.id())
    let store = try OutboxStore(directory: directory)
    try await store.bind(Scope(serviceID: Wire.id(), datasetID: Wire.id(), datasetEpoch: Wire.id(), collectorEpoch: Wire.id()))
    return (store, directory)
}

@Suite struct DailyHealthTests {
    @Test func interruptedBodyReadAndDatabaseTimeoutsAreTransient() {
        for code in ["body_read_failed", "database_lock_timeout", "database_statement_timeout_or_cancel", "database_transaction_timeout", "request_timeout"] {
            #expect(DailyHealth.isTransient(code))
        }
        for code in ["unsupported_payload", "dataset_retired", "invalid_receipt"] {
            #expect(!DailyHealth.isTransient(code))
        }
    }
    @Test func perTypeAnchorsPendingAndDeletesSurviveRestart() async throws {
        let (store, directory) = try await dailyFixture(); defer { try? FileManager.default.removeItem(at: directory) }
        for (index,type) in DailyHealth.types.enumerated() {
            _ = try await store.dailyFlow(type)
            try await store.stageDaily(type: type, previousAnchor: nil, candidateAnchor: Data([UInt8(index)]), facts: [], deleted: [Wire.id()], observedAt: Date(), hasMore: false)
            #expect(try await store.dailyFlow(type).anchor == nil)
        }
        let restored = try OutboxStore(directory: directory)
        let uploader = DailyUploader(), api = RAIAPIClient(baseURL: URL(string: "https://synthetic.invalid")!, token: "synthetic", uploader: uploader)
        for (index,type) in DailyHealth.types.enumerated() {
            let pending = try #require(try await restored.dailyFlow(type).pending)
            let raw = try Data(contentsOf: await restored.fileURL(pending.file)), body = try JSON.decode(raw)
            #expect(body["deletedUUIDs"].list.count == 1 && body["facts"].list.isEmpty)
            #expect(body["version"].integer == 1 && body["protocolVersion"] == .null)
            #expect(try await DailyHealthDelivery(store: restored, api: api).deliver(type))
            #expect(try await restored.dailyFlow(type).anchor == Data([UInt8(index)]))
            #expect(try await restored.dailyFlow(type).bootstrapComplete)
        }
        let reopened = try OutboxStore(directory: directory)
        #expect(try await reopened.dailyFlow(DailyHealth.hrv).sequence == 2)
        #expect(try await reopened.dailyFlow(DailyHealth.sleep).lastReceipt != nil)
    }
    @Test(arguments: [DailyUploader.Mode.offline, .lostACK, .internalError, .wrongACK])
    func failedUploadAndLostACKKeepExactBytes(_ mode: DailyUploader.Mode) async throws {
        let (store, directory) = try await dailyFixture(); defer { try? FileManager.default.removeItem(at: directory) }
        let type = DailyHealth.hrv; _ = try await store.dailyFlow(type)
        try await store.stageDaily(type: type, previousAnchor: nil, candidateAnchor: Data([42]), facts: [], deleted: [], observedAt: Date(), hasMore: true)
        let pending = try #require(try await store.dailyFlow(type).pending)
        let uploader = DailyUploader(); uploader.state.withLock { $0.mode = mode }
        let api = RAIAPIClient(baseURL: URL(string: "https://synthetic.invalid")!, token: "synthetic", uploader: uploader)
        do { _ = try await DailyHealthDelivery(store: store, api: api).deliver(type); Issue.record("uncertain ACK accepted") } catch { }
        #expect(try await store.dailyFlow(type).anchor == nil)
        let reopened = try OutboxStore(directory: directory)
        #expect(try await reopened.dailyFlow(type).pending?.hash == pending.hash)
        // Only a 200 that failed receipt validation drops its cached response.
        #expect(uploader.state.withLock { $0.discarded } == (mode == .wrongACK ? [pending.batchID] : []))
        if mode == .wrongACK { #expect(try await reopened.dailyFlow(type).error == "invalid_receipt") }
        uploader.state.withLock { $0.mode = .success }
        #expect(try await DailyHealthDelivery(store: reopened, api: api).deliver(type, now: .distantFuture))
        #expect(try await reopened.dailyFlow(type).anchor == Data([42]))
        #expect(uploader.state.withLock { Set($0.hashes).count == 1 && $0.hashes.count == 2 })
    }
    @Test func killAfterServerCommitAndFailedAnchorSaveRecoverOldOrNewState() async throws {
        let (store, directory) = try await dailyFixture(); defer { try? FileManager.default.removeItem(at: directory) }
        let type = DailyHealth.rhr; _ = try await store.dailyFlow(type)
        try await store.stageDaily(type: type, previousAnchor: nil, candidateAnchor: Data([7]), facts: [], deleted: [], observedAt: Date(), hasMore: false)
        let pending = try #require(try await store.dailyFlow(type).pending)
        let raw = try Data(contentsOf: await store.fileURL(pending.file)), receipt = try dailyACK(raw)
        // The exact durable server ACK exists, but no local anchor transition.
        let restart = try OutboxStore(directory: directory)
        #expect(try await restart.dailyFlow(type).anchor == nil)
        let stateURL = directory.appendingPathComponent("state.json"), saved = directory.appendingPathComponent("old-state.json")
        try FileManager.default.moveItem(at: stateURL, to: saved)
        try FileManager.default.createDirectory(at: stateURL, withIntermediateDirectories: false)
        do { try await restart.acknowledgeDaily(type: type, receipt: receipt); Issue.record("failed atomic save succeeded") } catch { }
        #expect(try await restart.dailyFlow(type).anchor == nil)
        try FileManager.default.removeItem(at: stateURL); try FileManager.default.moveItem(at: saved, to: stateURL)
        let afterFailure = try OutboxStore(directory: directory)
        try await afterFailure.acknowledgeDaily(type: type, receipt: receipt)
        let final = try OutboxStore(directory: directory)
        #expect(try await final.dailyFlow(type).anchor == Data([7]))
        #expect(try await final.dailyFlow(type).pending == nil)
    }
    /// An existing install extends resting-HR history through a separate
    /// bounded flow: the forward flow keeps its stream, anchor and sequence,
    /// nothing is re-uploaded, and the history window is fixed at creation.
    @Test func restingHRHistoryFlowExtendsWithoutTouchingForwardFlow() async throws {
        let (store, directory) = try await dailyFixture(); defer { try? FileManager.default.removeItem(at: directory) }
        let type = DailyHealth.rhr, created = Date().addingTimeInterval(-30 * 86_400)
        _ = try await store.dailyFlow(type, now: created)
        try await store.stageDaily(type: type, previousAnchor: nil, candidateAnchor: Data([7]), facts: [], deleted: [], observedAt: Date(), hasMore: false)
        let page = try #require(try await store.dailyFlow(type).pending)
        try await store.acknowledgeDaily(type: type, receipt: dailyACK(Data(contentsOf: await store.fileURL(page.file))))
        // Reopen as an upgraded App would: the saved forward flow has no window end.
        let reopened = try OutboxStore(directory: directory)
        let forward = try await reopened.dailyFlow(type)
        #expect(forward.queryEndUs == nil && !forward.isHistory && forward.anchor == Data([7]) && forward.sequence == 2)
        let now = Date()
        let key = try #require(try await reopened.ensureDailyHistory(type, now: now))
        #expect(key == DailyHealth.historyKey(type) && DailyHealth.sampleType(forKey: key) == type)
        let history = try await reopened.dailyFlow(key)
        let expectedStart = Int64(now.timeIntervalSince1970 * 1_000_000) - Int64(DailyHealth.historyLookbackDays) * 86_400_000_000
        #expect(history.queryEndUs == forward.bootstrapStartUs && abs(history.bootstrapStartUs - expectedStart) < 1_000_000)
        #expect(history.anchor == nil && history.streamID != forward.streamID && history.fingerprint != forward.fingerprint)
        #expect(history.fingerprint == DailyHealth.historyFingerprint(type: type, startUs: history.bootstrapStartUs, endUs: forward.bootstrapStartUs))
        let after = try await reopened.dailyFlow(type)
        #expect(after.streamID == forward.streamID && after.anchor == forward.anchor && after.sequence == forward.sequence && after.fingerprint == forward.fingerprint)
        // Idempotent: a later sync keeps the same window and stream.
        _ = try await reopened.ensureDailyHistory(type, now: now.addingTimeInterval(86_400))
        let again = try await reopened.dailyFlow(key)
        #expect(again.streamID == history.streamID && again.bootstrapStartUs == history.bootstrapStartUs)
        #expect(await reopened.healthDeliveryOrder().contains(key))
        // The page carries the window and its own chain.
        try await reopened.stageDaily(type: key, previousAnchor: nil, candidateAnchor: Data([9]), facts: [], deleted: [], observedAt: now, hasMore: false)
        let pending = try #require(try await reopened.dailyFlow(key).pending)
        let raw = try Data(contentsOf: await reopened.fileURL(pending.file)), body = try JSON.decode(raw)
        #expect(body["queryEndUs"].integer == forward.bootstrapStartUs && body["bootstrapStartUs"].integer == history.bootstrapStartUs)
        #expect(body["sampleType"].text == type && body["streamID"].text == history.streamID && body["clientSeq"].integer == 1)
        #expect(body["queryFingerprint"].text == history.fingerprint)
        try await reopened.acknowledgeDaily(type: key, receipt: dailyACK(raw))
        #expect(try await reopened.dailyFlow(key).anchor == Data([9]))
        #expect(try await reopened.dailyFlow(type).anchor == Data([7]))
        // A closed window needs no coverage heartbeat once caught up.
        #expect(try await reopened.skipEmptyDaily(type: key, previousAnchor: Data([9]), observedAt: now.addingTimeInterval(DailyHealth.heartbeatInterval * 4), wakeGeneration: 0))
        // A forward body never carries a window end.
        try await reopened.stageDaily(type: type, previousAnchor: Data([7]), candidateAnchor: Data([8]), facts: [], deleted: [], observedAt: now, hasMore: false)
        let forwardPage = try #require(try await reopened.dailyFlow(type).pending)
        #expect(try JSON.decode(Data(contentsOf: await reopened.fileURL(forwardPage.file)))["queryEndUs"] == .null)
    }
    @Test func historyFlowWithMorePagesIsDeliveryWorkUntilPermanentlyFailed() async throws {
        let (store, directory) = try await dailyFixture(); defer { try? FileManager.default.removeItem(at: directory) }
        let type = DailyHealth.rhr
        _ = try await store.dailyFlow(type, now: Date().addingTimeInterval(-30 * 86_400))
        try await store.stageDaily(type: type, previousAnchor: nil, candidateAnchor: Data([1]), facts: [], deleted: [], observedAt: Date(), hasMore: false)
        let page = try #require(try await store.dailyFlow(type).pending)
        #expect(DailyHealth.hasDeliveryWork(await store.snapshot()))
        try await store.acknowledgeDaily(type: type, receipt: dailyACK(Data(contentsOf: await store.fileURL(page.file))))
        #expect(!DailyHealth.hasDeliveryWork(await store.snapshot()))
        // A round that hits its deadline right after a history ACK leaves more
        // pages and none staged. The foreground scan only discovers forward
        // flows, so this must still start a round.
        let key = try #require(try await store.ensureDailyHistory(type))
        try await store.stageDaily(type: key, previousAnchor: nil, candidateAnchor: Data([2]), facts: [], deleted: [], observedAt: Date(), hasMore: true)
        let first = try #require(try await store.dailyFlow(key).pending)
        try await store.acknowledgeDaily(type: key, receipt: dailyACK(Data(contentsOf: await store.fileURL(first.file))))
        let history = try await store.dailyFlow(key)
        #expect(history.pending == nil && history.hasMore)
        #expect(DailyHealth.hasDeliveryWork(await store.snapshot()))
        // A server without history: the permanent code stops both the round
        // and the fast rescan for it.
        try await store.dailyFailure(key, code: "unsupported_capability")
        #expect(!DailyHealth.hasDeliveryWork(await store.snapshot()))
        #expect(try await store.dailyFlow(key).nextOpportunity(now: Date(), wakeGeneration: await store.snapshot().dailyWakeGeneration ?? 0) == nil)
        // Staging the next page once history is accepted again clears it.
        try await store.stageDaily(type: key, previousAnchor: Data([2]), candidateAnchor: Data([3]), facts: [], deleted: [], observedAt: Date(), hasMore: false)
        #expect(try await store.dailyFlow(key).error == nil)
        #expect(DailyHealth.hasDeliveryWork(await store.snapshot()))
    }
    @Test func noHistoryFlowWhenForwardFlowAlreadyReachesBack() async throws {
        let (store, directory) = try await dailyFixture(); defer { try? FileManager.default.removeItem(at: directory) }
        _ = try await store.dailyFlow(DailyHealth.rhr, now: Date().addingTimeInterval(-Double(DailyHealth.historyLookbackDays) * 86_400))
        #expect(try await store.ensureDailyHistory(DailyHealth.rhr) == nil)
        #expect(await store.snapshot().daily?[DailyHealth.historyKey(DailyHealth.rhr)] == nil)
        do { _ = try await store.ensureDailyHistory(DailyHealth.hrv); Issue.record("HRV history created") } catch { }
        do { _ = try await store.dailyFlow(DailyHealth.historyKey(DailyHealth.rhr)); Issue.record("missing history flow created implicitly") } catch { }
    }
    @Test func boundedBodyAndImmutablePending() async throws {
        let (store, directory) = try await dailyFixture(); defer { try? FileManager.default.removeItem(at: directory) }
        let type = DailyHealth.sleep, flow = try await store.dailyFlow(type)
        #expect(flow.bootstrapStartUs < Int64(Date().timeIntervalSince1970 * 1_000_000))
        do { try await store.stageDaily(type: type, previousAnchor: nil, candidateAnchor: Data(), facts: [], deleted: (0...DailyHealth.maxChanges).map { _ in Wire.id() }, observedAt: Date(), hasMore: false); Issue.record("oversize accepted") } catch { }
        #expect(try await store.dailyFlow(type).pending == nil)
        try await store.stageDaily(type: type, previousAnchor: nil, candidateAnchor: Data([1]), facts: [], deleted: [], observedAt: Date(), hasMore: false)
        do { try await store.stageDaily(type: type, previousAnchor: nil, candidateAnchor: Data([2]), facts: [], deleted: [], observedAt: Date(), hasMore: false); Issue.record("pending overwritten") } catch { }
        #expect(try await store.dailyFlow(type).pending?.candidateAnchor == Data([1]))
    }
    @Test func pendingSleepGetsCapacityBeforeFreshEmptyQueries() async throws {
        let (store, directory) = try await dailyFixture(); defer { try? FileManager.default.removeItem(at: directory) }
        let now = Date()
        for type in DailyHealth.types {
            _ = try await store.dailyFlow(type)
            try await store.stageDaily(type: type, previousAnchor: nil, candidateAnchor: Data([1]), facts: [], deleted: [], observedAt: now, hasMore: false)
            if type != DailyHealth.sleep {
                let pending = try #require(try await store.dailyFlow(type).pending)
                let raw = try Data(contentsOf: await store.fileURL(pending.file))
                try await store.acknowledgeDaily(type: type, receipt: dailyACK(raw))
            } else { try await store.dailyFailure(type, code: "device_rate_exceeded", retryAfter: 2) }
        }
        let reopened = try OutboxStore(directory: directory)
        #expect(await reopened.dailyDeliveryOrder().first == DailyHealth.sleep)
        #expect(try await !reopened.dailyFlow(DailyHealth.hrv).discoveryDue(now: now.addingTimeInterval(2), wakeGeneration: 0))
        #expect(try await !reopened.dailyFlow(DailyHealth.rhr).discoveryDue(now: now.addingTimeInterval(2), wakeGeneration: 0))
        #expect(try await reopened.dailyFlow(DailyHealth.hrv).discoveryDue(now: now.addingTimeInterval(901), wakeGeneration: 0))
    }
    @Test func observerDuringQueryRetainsNewerWakeGeneration() async throws {
        let (store, directory) = try await dailyFixture(); defer { try? FileManager.default.removeItem(at: directory) }
        for type in DailyHealth.types {
            _ = try await store.dailyFlow(type)
            try await store.stageDaily(type: type, previousAnchor: nil, candidateAnchor: Data([1]), facts: [], deleted: [], observedAt: Date(), hasMore: false, wakeGeneration: 0)
        }
        try await store.markDailyWake()
        for type in DailyHealth.types {
            let pending = try #require(try await store.dailyFlow(type).pending)
            try await store.acknowledgeDaily(type: type, receipt: dailyACK(Data(contentsOf: await store.fileURL(pending.file))))
        }
        try await store.finishDailyWakeIfCaughtUp()
        #expect(await store.snapshot().dailyWakePending == true)
        let reopened = try OutboxStore(directory: directory)
        #expect(try await reopened.dailyFlow(DailyHealth.sleep).discoveryDue(wakeGeneration: 1))
    }
    @Test func offlineHandshakeDefersDailyAlongsideExistingRecovery() async throws {
        let (store, directory) = try await dailyFixture(); defer { try? FileManager.default.removeItem(at: directory) }
        let now = Date(), type = DailyHealth.hrv
        _ = try await store.dailyFlow(type)
        try await store.stageDaily(type: type, previousAnchor: nil, candidateAnchor: Data([1]), facts: [], deleted: [], observedAt: now, hasMore: false)
        let pending = try #require(try await store.dailyFlow(type).pending)
        let reopened = try OutboxStore(directory: directory), deferred = try await reopened.dailyFlow(type)
        #expect(deferred.anchor == nil && deferred.pending?.hash == pending.hash)
        try await reopened.deferDailyRecovery(UploadError(code: "offline"), now: now.addingTimeInterval(1))
        #expect(try await reopened.dailyFlow(type).pending?.attempt == 1)
    }
    @Test func rateLimitedPageResumesAtRetryAfterNotFifteenMinutes() async throws {
        let (store, directory) = try await dailyFixture(); defer { try? FileManager.default.removeItem(at: directory) }
        let type = DailyHealth.sleep; _ = try await store.dailyFlow(type)
        try await store.stageDaily(type: type, previousAnchor: nil, candidateAnchor: Data([1]), facts: [], deleted: [], observedAt: Date(), hasMore: true)
        let before = Date()
        try await store.dailyFailure(type, code: "device_rate_exceeded", retryAfter: 2)
        let limited = try await store.dailyFlow(type)
        let next = try #require(limited.nextOpportunity(now: before, wakeGeneration: 0))
        #expect(next.timeIntervalSince(before) >= 2 && next.timeIntervalSince(before) < 3)
        for code in ["dataset_rate_exceeded", "network_-1009", "request_timeout", "database_lock_timeout", "temporarily_unavailable"] { #expect(DailyHealth.isTransient(code)) }
        // A permanent rejection is left to the regular 15-minute scan.
        try await store.dailyFailure(type, code: "invalid_payload")
        #expect(try await store.dailyFlow(type).nextOpportunity(now: Date(), wakeGeneration: 0) == nil)
        // A caught-up wake is not held open by a transient error.
        let rhr = DailyHealth.rhr; _ = try await store.dailyFlow(rhr)
        try await store.markDailyWake()
        for t in DailyHealth.types where t != type {
            _ = try await store.dailyFlow(t)
            try await store.stageDaily(type: t, previousAnchor: nil, candidateAnchor: Data([2]), facts: [], deleted: [], observedAt: Date(), hasMore: false)
            let pending = try #require(try await store.dailyFlow(t).pending)
            try await store.acknowledgeDaily(type: t, receipt: dailyACK(Data(contentsOf: await store.fileURL(pending.file))))
        }
        let pending = try #require(try await store.dailyFlow(type).pending)
        try await store.acknowledgeDaily(type: type, receipt: dailyACK(Data(contentsOf: await store.fileURL(pending.file))))
        try await store.stageDaily(type: type, previousAnchor: Data([1]), candidateAnchor: Data([3]), facts: [], deleted: [], observedAt: Date(), hasMore: false)
        let last = try #require(try await store.dailyFlow(type).pending)
        try await store.acknowledgeDaily(type: type, receipt: dailyACK(Data(contentsOf: await store.fileURL(last.file))))
        try await store.dailyFailure(type, code: "device_rate_exceeded", retryAfter: 1)
        try await store.finishDailyWakeIfCaughtUp()
        #expect(await store.snapshot().dailyWakePending == false)
    }
    @Test func pageSizeFollowsTheServerHandshake() async throws {
        let (store, directory) = try await dailyFixture(); defer { try? FileManager.default.removeItem(at: directory) }
        let type = DailyHealth.hrv; _ = try await store.dailyFlow(type)
        // No handshake yet: an older server only accepts 128.
        #expect(await store.dailyPageLimit() == DailyHealth.defaultMaxChanges)
        do { try await store.stageDaily(type: type, previousAnchor: nil, candidateAnchor: Data([1]), facts: [], deleted: (0..<129).map { _ in Wire.id() }, observedAt: Date(), hasMore: true); Issue.record("129 accepted before negotiation") } catch { }
        try await store.setDailyMaxChanges(500)
        let reopened = try OutboxStore(directory: directory)
        #expect(await reopened.dailyPageLimit() == 500)
        try await reopened.stageDaily(type: type, previousAnchor: nil, candidateAnchor: Data([1]), facts: [], deleted: (0..<500).map { _ in Wire.id() }, observedAt: Date(), hasMore: true)
        #expect(try await reopened.dailyFlow(type).pending != nil)
        try await reopened.setDailyMaxChanges(10_000)
        #expect(await reopened.dailyPageLimit() == DailyHealth.maxChanges)
        try await reopened.setDailyMaxChanges(nil)
        #expect(await reopened.dailyPageLimit() == DailyHealth.defaultMaxChanges)
    }
    @Test func emptyCaughtUpQueryOnlyUploadsTheCoverageHeartbeat() async throws {
        let (store, directory) = try await dailyFixture(); defer { try? FileManager.default.removeItem(at: directory) }
        let type = DailyHealth.rhr; _ = try await store.dailyFlow(type)
        // Bootstrap pages are always uploaded.
        #expect(try await !store.skipEmptyDaily(type: type, previousAnchor: nil, observedAt: Date(), wakeGeneration: 0))
        try await store.stageDaily(type: type, previousAnchor: nil, candidateAnchor: Data([1]), facts: [], deleted: [], observedAt: Date(), hasMore: false)
        let pending = try #require(try await store.dailyFlow(type).pending)
        try await store.acknowledgeDaily(type: type, receipt: dailyACK(Data(contentsOf: await store.fileURL(pending.file))))
        let now = Date()
        #expect(try await store.skipEmptyDaily(type: type, previousAnchor: Data([1]), observedAt: now.addingTimeInterval(60), wakeGeneration: 3))
        let skipped = try await store.dailyFlow(type)
        #expect(skipped.pending == nil && skipped.anchor == Data([1]) && skipped.discoveryGeneration == 3)
        #expect(!skipped.discoveryDue(now: now.addingTimeInterval(120), wakeGeneration: 3))
        // Once the heartbeat is due the empty page goes to the server again.
        #expect(try await !store.skipEmptyDaily(type: type, previousAnchor: Data([1]), observedAt: now.addingTimeInterval(DailyHealth.heartbeatInterval + 1), wakeGeneration: 3))
        // A stale anchor is never skipped over.
        #expect(try await !store.skipEmptyDaily(type: type, previousAnchor: nil, observedAt: now.addingTimeInterval(60), wakeGeneration: 3))
    }
    @Test func pacerMatchesTheServerBudgetAndRetryAfter() async throws {
        let budget = UploadPacer.budget(handshake: .object(["limits": .object(["requests": .object(["upload": .object(["device": .object(["perMinute": .int(30), "burst": .int(2)])])])])]))
        #expect(budget.perMinute == 30 && budget.burst == 2)
        #expect(UploadPacer.budget(handshake: .null) == (UploadPacer.defaultPerMinute, UploadPacer.defaultBurst))
        let pacer = UploadPacer(perMinute: budget.perMinute, burst: budget.burst), now = Date()
        #expect(await pacer.reserve(now: now) == 0)
        #expect(await pacer.reserve(now: now) == 0)
        let third = await pacer.reserve(now: now)
        #expect(third >= 2 && third < 2.2)
        // A 429 pushes the next slot past its Retry-After.
        let later = UploadPacer(perMinute: 120, burst: 12)
        await later.penalize(until: now.addingTimeInterval(5))
        let delay = await later.reserve(now: now)
        #expect(delay >= 5 && delay < 5.5)
    }
}
