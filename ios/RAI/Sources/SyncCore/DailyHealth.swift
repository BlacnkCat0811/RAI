import Foundation

public enum DailyHealth {
    public static let extendedVersion = 2
    public static let hrv = "HKQuantityTypeIdentifierHeartRateVariabilitySDNN"
    public static let rhr = "HKQuantityTypeIdentifierRestingHeartRate"
    public static let sleep = "HKCategoryTypeIdentifierSleepAnalysis"
    public static let types = [hrv, rhr, sleep]
    /// Client upper bound on one page. The page actually used is the server's
    /// handshake `dailyMaxChanges`, persisted so observer wakes without a
    /// handshake stage pages the server accepts; an older server keeps 128.
    public static let maxChanges = 500
    public static let defaultMaxChanges = 128
    public static let maxBytes = 512 * 1024
    /// 90 days, not the recovery window: recovery history and the resting-HR
    /// fallback for older Workouts read beyond 30 days.
    public static let lookbackDays = 90
    /// Resting HR is also read through one bounded history stream,
    /// [now - historyLookbackDays, forward bootstrap start], so Workouts in
    /// the 365-day backfill get a measured 28-day resting baseline. The
    /// forward stream and its anchor are untouched; nothing is re-uploaded.
    /// HRV and sleep stay at 90 days. The server limits the fixed query span
    /// to 430 days independently of when the first page is discovered.
    public static let historyLookbackDays = 400
    public static let historyTypes = [rhr]
    public static func historyKey(_ type: String) -> String { "history:" + type }
    /// Local flow keys: one forward flow per type plus the history flows.
    public static let flowKeys = types + historyTypes.map(historyKey)
    public static func sampleType(forKey key: String) -> String? {
        if types.contains(key) { return key }
        return historyTypes.first { historyKey($0) == key }
    }
    /// An empty, fully caught-up query is uploaded only to keep server coverage
    /// fresh (recovery needs coverage within 24 h); between these heartbeats it
    /// is recorded locally and spends no upload budget.
    public static let heartbeatInterval: TimeInterval = 6 * 3600
    public static func pageLimit(advertised: Int?) -> Int { min(max(advertised ?? defaultMaxChanges, 1), maxChanges) }
    /// Failures that only mean "not now": rate limits, capacity, timeouts and
    /// the network. They delay the page by its Retry-After/backoff but never
    /// stop the fast resume; anything else waits for the 15-minute scan. No
    /// failure (nil) also counts as transient.
    public static func isTransient(_ code: String?) -> Bool {
        guard let code else { return true }
        return code.hasPrefix("network_") || [
            "device_rate_exceeded", "dataset_rate_exceeded", "device_upload_capacity_exceeded",
            "dataset_upload_capacity_exceeded", "upload_capacity_exceeded", "body_read_failed",
            "request_timeout", "request_cancelled",
            // 503s from a busy database (a Workout import holding the dataset
            // row, a slow statement): retried after Retry-After.
            "temporarily_unavailable", "database_lock_timeout", "database_statement_timeout_or_cancel",
            "database_transaction_timeout",
        ].contains(code)
    }
    /// Whether a delivery round has Daily work: a staged page, or a history
    /// flow with more pages. The foreground scan only discovers forward flows;
    /// the next history page is staged inside the round. Without the second
    /// half, a history flow left with `hasMore` and no page between rounds
    /// keeps asking for a 2-second rescan that never starts a round.
    public static func hasDeliveryWork(_ state: LocalState) -> Bool {
        (state.daily ?? [:]).values.contains { flow in
            flow.pending != nil || (flow.isHistory && flow.hasMore && isTransient(flow.error))
        }
    }
    public static func fingerprint(type: String, startUs: Int64) -> String {
        "sha256:" + Wire.hash(Data("daily-v1|\(type)|\(startUs)".utf8))
    }
    public static func historyFingerprint(type: String, startUs: Int64, endUs: Int64) -> String {
        "sha256:" + Wire.hash(Data("daily-history-v1|\(type)|\(startUs)|\(endUs)".utf8))
    }
    /// The history window behind a forward flow, or nil when the forward
    /// flow already reaches back far enough.
    public static func historyWindow(forwardStartUs: Int64, now: Date) -> (startUs: Int64, endUs: Int64)? {
        let start = Int64((now.timeIntervalSince1970 * 1_000_000).rounded()) - Int64(historyLookbackDays) * 86_400_000_000
        return start < forwardStartUs ? (start, forwardStartUs) : nil
    }
}

public struct DailyPending: Codable, Sendable {
    public let batchID: String, file: String, hash: String
    public let candidateAnchor: Data
    public let hasMore: Bool
    public var attempt = 0
    public var nextAttempt = Date.distantPast
}
public struct DailyFlow: Codable, Sendable {
    public let streamID: String, type: String
    public let bootstrapStartUs: Int64
    /// History flows only: the fixed end of the overlap query.
    public let queryEndUs: Int64?
    public var anchor: Data?
    public var sequence: Int64 = 1
    public var previousBatchID: String?
    public var pending: DailyPending?
    public var bootstrapComplete = false
    public var hasMore = true
    public var lastDiscovery: Date?
    public var lastSync: Date?
    public var error: String?
    public var lastReceipt: JSON?
    public var discoveryGeneration: Int64?
    public func discoveryDue(now: Date = Date(), wakeGeneration: Int64) -> Bool {
        guard pending == nil else { return false }
        return hasMore || discoveryGeneration != wakeGeneration || lastDiscovery == nil || now.timeIntervalSince(lastDiscovery!) >= 900
    }
    /// When this flow next has work: a pending page at its nextAttempt (the
    /// server's Retry-After), or a due discovery shortly. A non-transient error
    /// returns nil and leaves the flow to the regular 15-minute scan.
    public func nextOpportunity(now: Date = Date(), wakeGeneration: Int64) -> Date? {
        guard DailyHealth.isTransient(error) else { return nil }
        if let pending { return pending.nextAttempt }
        return discoveryDue(now: now, wakeGeneration: wakeGeneration) ? now.addingTimeInterval(2) : nil
    }
    public var fingerprint: String {
        if let queryEndUs { return DailyHealth.historyFingerprint(type: type, startUs: bootstrapStartUs, endUs: queryEndUs) }
        return DailyHealth.fingerprint(type: type, startUs: bootstrapStartUs)
    }
    public var isHistory: Bool { queryEndUs != nil }
    public init(type: String, now: Date) {
        streamID = Wire.id(); self.type = type; queryEndUs = nil
        bootstrapStartUs = Int64((now.timeIntervalSince1970 * 1_000_000).rounded()) - Int64(DailyHealth.lookbackDays) * 86_400_000_000
    }
    public init(historyOf type: String, startUs: Int64, endUs: Int64) {
        streamID = Wire.id(); self.type = type; bootstrapStartUs = startUs; queryEndUs = endUs
    }
    public func body(scope: Scope, facts: [JSON], deleted: [String], observedAt: Date, hasMore: Bool, batchID: String, maxChanges: Int = DailyHealth.defaultMaxChanges, version: Int = 1) throws -> Data {
        guard DailyHealth.types.contains(type), facts.count + deleted.count <= min(maxChanges, DailyHealth.maxChanges) else { throw SyncFailure.invalid("batch_too_large") }
        var fields = scope.bundleFields
        fields.removeValue(forKey: "protocolVersion")
        fields["version"] = .int(Int64(version)); fields["streamID"] = .string(streamID); fields["batchID"] = .string(batchID)
        fields["clientSeq"] = .int(sequence); fields["previousBatchID"] = previousBatchID.map(JSON.string) ?? .null
        fields["sampleType"] = .string(type); fields["queryFingerprint"] = .string(fingerprint)
        fields["bootstrapStartUs"] = .int(bootstrapStartUs)
        if let queryEndUs { fields["queryEndUs"] = .int(queryEndUs) }
        fields["observedAtUs"] = .int(Int64((observedAt.timeIntervalSince1970 * 1_000_000).rounded()))
        fields["hasMore"] = .bool(hasMore); fields["facts"] = .array(facts); fields["deletedUUIDs"] = .array(deleted.map(JSON.string))
        let raw = try JSON.object(fields).data()
        guard raw.count <= DailyHealth.maxBytes else { throw SyncFailure.invalid("batch_too_large") }
        return raw
    }
}

extension OutboxStore {
    static func deferDaily(_ next: inout LocalState, error: any Error, now: Date) {
        let failure = error as? UploadError
        for (type, var flow) in next.daily ?? [:] {
            guard var pending = flow.pending, pending.nextAttempt <= now else { continue }
            pending.attempt += 1
            pending.nextAttempt = now.addingTimeInterval(max(UploadError.backoff(pending.attempt), failure?.retryAfter ?? 0))
            flow.pending = pending; flow.error = failure?.code ?? "daily_context_unavailable"; next.daily?[type] = flow
        }
    }
    public func deferDailyRecovery(_ error: any Error, now: Date = Date()) throws {
        var next = state; Self.deferDaily(&next, error: error, now: now); try commit(next)
    }
    public func markDailyWake() throws {
        var next = state; next.dailyWakePending = true; next.dailyWakeGeneration = (next.dailyWakeGeneration ?? 0) + 1; try commit(next)
    }
    /// Pending work and the oldest acknowledged type get the next shared
    /// upload opportunity. A busy HRV stream cannot starve Sleep under 429.
    public func dailyDeliveryOrder() -> [String] {
        DailyHealth.types.sorted { a, b in
            let left = state.daily?[a], right = state.daily?[b]
            let leftRank = left?.pending != nil ? 0 : left?.hasMore != false ? 1 : 2
            let rightRank = right?.pending != nil ? 0 : right?.hasMore != false ? 1 : 2
            if leftRank != rightRank { return leftRank < rightRank }
            let leftDate = left?.lastSync ?? .distantPast, rightDate = right?.lastSync ?? .distantPast
            if leftDate != rightDate { return leftDate < rightDate }
            return DailyHealth.types.firstIndex(of: a)! < DailyHealth.types.firstIndex(of: b)!
        }
    }
    public func finishDailyWakeIfCaughtUp() throws {
        guard DailyHealth.types.allSatisfy({ state.daily?[$0].map { $0.pending == nil && !$0.hasMore && DailyHealth.isTransient($0.error) && $0.discoveryGeneration == (state.dailyWakeGeneration ?? 0) } == true }) else { return }
        var next = state; next.dailyWakePending = false; try commit(next)
    }
    /// Page size the server accepts, from the last handshake.
    public func dailyPageLimit() -> Int { DailyHealth.pageLimit(advertised: state.dailyMaxChanges) }
    public func setDailyMaxChanges(_ advertised: Int?) throws {
        let value = advertised.map { DailyHealth.pageLimit(advertised: $0) }
        guard state.dailyMaxChanges != value else { return }
        var next = state; next.dailyMaxChanges = value; try commit(next)
    }
    public func setDailyFactsMaxVersion(_ advertised: Int64?) throws {
        let version = (advertised ?? 1) >= Int64(DailyHealth.extendedVersion) ? DailyHealth.extendedVersion : nil
        guard state.dailyFactsVersion != version else { return }
        var next = state; next.dailyFactsVersion = version; try commit(next)
    }
    /// Records an empty, caught-up query without staging an upload while the
    /// last server ACK is younger than the heartbeat interval. The committed
    /// anchor stays; the next query simply starts from it again. Returns false
    /// when the page must be uploaded (bootstrap, more pages, or heartbeat due).
    /// A closed history window carries no coverage, so it never uploads an
    /// empty heartbeat page once caught up.
    public func skipEmptyDaily(type: String, previousAnchor: Data?, observedAt: Date, wakeGeneration: Int64) throws -> Bool {
        guard var flow = state.daily?[type], flow.anchor == previousAnchor, flow.pending == nil, flow.bootstrapComplete, !flow.hasMore,
              let lastSync = flow.lastSync, flow.isHistory || observedAt.timeIntervalSince(lastSync) < DailyHealth.heartbeatInterval else { return false }
        flow.lastDiscovery = observedAt; flow.discoveryGeneration = wakeGeneration; flow.error = nil
        var next = state; next.daily?[type] = flow; try commit(next); return true
    }
    public func dailyFlow(_ type: String, now: Date = Date()) throws -> DailyFlow {
        guard DailyHealth.types.contains(type) else {
            if DailyHealth.flowKeys.contains(type), let flow = state.daily?[type] { return flow }
            throw SyncFailure.invalid("unsupported_type")
        }
        if let flow = state.daily?[type] { return flow }
        var next = state
        if next.daily == nil { next.daily = [:] }
        let flow = DailyFlow(type: type, now: now); next.daily?[type] = flow; try commit(next); return flow
    }
    /// Creates the history flow behind the forward flow of `type` once, with
    /// a window fixed at creation. Returns its key, or nil when the forward
    /// flow already reaches back `historyLookbackDays`. Never touches the
    /// forward flow's anchor or pages.
    @discardableResult public func ensureDailyHistory(_ type: String, now: Date = Date()) throws -> String? {
        guard DailyHealth.historyTypes.contains(type) else { throw SyncFailure.invalid("unsupported_type") }
        let key = DailyHealth.historyKey(type)
        if state.daily?[key] != nil { return key }
        let forward = try dailyFlow(type, now: now)
        guard let window = DailyHealth.historyWindow(forwardStartUs: forward.bootstrapStartUs, now: now) else { return nil }
        var next = state
        next.daily?[key] = DailyFlow(historyOf: type, startUs: window.startUs, endUs: window.endUs)
        try commit(next); return key
    }
    /// Write immutable body before publishing the candidate anchor. A pending
    /// page blocks another query of this type; committed anchors never move here.
    public func stageDaily(type: String, previousAnchor: Data?, candidateAnchor: Data, facts: [JSON], deleted: [String], observedAt: Date, hasMore: Bool, wakeGeneration: Int64? = nil, version: Int = 1) throws {
        guard var flow = state.daily?[type], flow.anchor == previousAnchor, flow.pending == nil, let scope = state.scope else { throw SyncFailure.localState("daily_state_conflict") }
        let batchID = Wire.id()
        let raw = try flow.body(scope: scope, facts: facts, deleted: deleted, observedAt: observedAt, hasMore: hasMore, batchID: batchID, maxChanges: dailyPageLimit(), version: version)
        let file = try savePayload(raw, suffix: "daily.json")
        flow.pending = DailyPending(batchID: batchID, file: file, hash: Wire.hash(raw), candidateAnchor: candidateAnchor, hasMore: hasMore)
        flow.lastDiscovery = observedAt; flow.discoveryGeneration = wakeGeneration ?? state.dailyWakeGeneration ?? 0; flow.error = nil
        var next = state; next.daily?[type] = flow; try commit(next)
    }
    public func dailyFailure(_ type: String, code: String, retryAfter: TimeInterval? = nil) throws {
        guard var flow = state.daily?[type] else { return }
        flow.error = code
        if var pending = flow.pending {
            pending.attempt += 1; pending.nextAttempt = Date().addingTimeInterval(retryAfter ?? UploadError.backoff(pending.attempt))
            flow.pending = pending
        }
        var next = state; next.daily?[type] = flow; try commit(next)
    }
    public func acknowledgeDaily(type: String, receipt: JSON) throws {
        guard var flow = state.daily?[type], let pending = flow.pending, let scope = state.scope else { throw SyncFailure.localState("daily_pending_missing") }
        guard receipt["version"].integer == 1, receipt["batchID"].text == pending.batchID,
              receipt["datasetID"].text == scope.datasetID, receipt["datasetEpoch"].text == scope.datasetEpoch,
              receipt["collectorEpoch"].text == scope.collectorEpoch, receipt["streamID"].text == flow.streamID,
              receipt["clientSeq"].integer == flow.sequence, receipt["requestSHA256"].text == pending.hash,
              receipt["ingestStatus"].text == "committed", let rev = receipt["commitRevision"].integer, rev > 0,
              receipt["analysisStatus"].text == "awaiting_model_implementation",
              ["none", "deleted_precedence"].contains(receipt["deleteStatus"].text ?? ""),
              ["inserted", "unchanged", "deleted", "tombstoned", "suppressed"].allSatisfy({ (receipt["counts"][$0].integer ?? -1) >= 0 }) else { throw SyncFailure.receiptMismatch }
        // Anchor + ACK + stream chain + pending removal share one atomic state
        // replacement. A kill on either side leaves a recoverable old/new state.
        flow.anchor = pending.candidateAnchor; flow.previousBatchID = pending.batchID; flow.sequence += 1
        flow.bootstrapComplete = flow.bootstrapComplete || !pending.hasMore; flow.hasMore = pending.hasMore
        flow.pending = nil; flow.lastReceipt = receipt; flow.lastSync = Date(); flow.error = nil
        var next = state; next.daily?[type] = flow
        next.reclaimFiles = Array(Set((next.reclaimFiles ?? []) + [pending.file])).sorted()
        try commit(next)
    }
}

public struct DailyHealthDelivery: Sendable {
    let store: OutboxStore
    let api: RAIAPIClient
    public init(store: OutboxStore, api: RAIAPIClient) { self.store = store; self.api = api }
    @discardableResult public func deliver(_ type: String, now: Date = Date()) async throws -> Bool {
        let flow = try await store.dailyFlow(type)
        guard let pending = flow.pending else { return true }
        guard pending.nextAttempt <= now else { return false }
        do {
            try Task.checkCancellation()
            let file = try await store.fileURL(pending.file)
            guard try Wire.hash(Data(contentsOf: file)) == pending.hash else { throw SyncFailure.localState("daily_payload_corrupt") }
            let receipt = try await api.call("POST", "/v2/sync/daily-facts", file: file, identity: pending.batchID)
            try await store.acknowledgeDaily(type: type, receipt: receipt)
            api.discardUploadResult(pending.batchID)
            return true
        } catch {
            if error is CancellationError || Task.isCancelled { throw CancellationError() }
            let code: String
            if case SyncFailure.receiptMismatch = error {
                // A cached 200 that failed receipt validation is not an
                // authority, and the transfer cache would hand it back on
                // every retry. Drop that response only; the same body and
                // identity let the server replay its durable receipt.
                api.discardUploadResult(pending.batchID)
                code = "invalid_receipt"
            } else {
                code = (error as? UploadError)?.code ?? "daily_delivery_failed"
            }
            try await store.dailyFailure(type, code: code, retryAfter: (error as? UploadError)?.retryAfter)
            throw error
        }
    }
}
