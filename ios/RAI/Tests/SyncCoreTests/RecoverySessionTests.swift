import Foundation
import Testing
@testable import SyncCore

private func recoveryDescriptor() -> SyncSessionDescriptor {
    .init(datasetID: Wire.id(), serviceID: Wire.id(), datasetEpoch: Wire.id(), deviceID: Wire.id(), collectorEpoch: Wire.id(), baseURL: URL(string: "https://synthetic.invalid")!)
}
private func recoveryHello(_ d: SyncSessionDescriptor) -> JSON {
    .object(["protocolVersion": .int(3), "datasetID": .string(d.datasetID), "serviceID": .string(d.serviceID), "datasetEpoch": .string(d.datasetEpoch), "deviceID": .string(d.deviceID), "collectorEpoch": .string(d.collectorEpoch), "datasetStatus": .string("active"), "capabilities": .object(["workoutPayloadVersion": .int(6), "workoutUUIDIngestVersion": .int(1)])])
}
@Suite struct RecoverySessionTests {
    @Test func OldSessionBecomesRecoveryRequiredAndOnlyExplicitIdentityProofTriggersIt() async throws {
        let root = FileManager.default.temporaryDirectory.appendingPathComponent(Wire.id())
        defer { try? FileManager.default.removeItem(at: root) }
        let keys = SyntheticSessionCredentials(), a = recoveryDescriptor(), b = recoveryDescriptor()
        let sessions = try SyncSessionStore(root: root, credentials: keys)
        _ = try await sessions.prepare(a, token: "synthetic-A"); try await sessions.activate(a.sessionID, handshake: recoveryHello(a))
        await #expect(throws: (any Error).self) { try await sessions.validateActiveHandshake(a.sessionID, handshake: recoveryHello(b)) }
        let m = try await sessions.snapshot()
        #expect(m.activeSessionID == nil && m.sessions[a.sessionID]?.status == .recoveryRequired)
        await #expect(throws: (any Error).self) { try await sessions.activate(a.sessionID, handshake: recoveryHello(a)) }
        _ = try await sessions.prepare(b, token: "synthetic-B", recovery: true)
        try await sessions.activate(b.sessionID, handshake: recoveryHello(b))
        #expect(try await sessions.snapshot().sessions[a.sessionID]?.status == .retired)
    }
    @Test func ServerIdentityChangeIsFollowedWithTheSameAddressAndToken() async throws {
        let root = FileManager.default.temporaryDirectory.appendingPathComponent(Wire.id())
        defer { try? FileManager.default.removeItem(at: root) }
        let keys = SyntheticSessionCredentials(), a = recoveryDescriptor()
        let sessions = try SyncSessionStore(root: root, credentials: keys)
        try await sessions.connect(a, token: "synthetic-fixed", handshake: recoveryHello(a))
        #expect(try await sessions.followCandidate() == nil)

        // Compatibility problems never park the session.
        var retired = recoveryHello(a)
        if case .object(var o) = retired { o["datasetStatus"] = .string("retired"); retired = .object(o) }
        await #expect(throws: SyncFailure.invalid("dataset_retired")) { try await sessions.validateActiveHandshake(a.sessionID, handshake: retired) }
        #expect(try await sessions.snapshot().activeSessionID == a.sessionID)

        // The database was replaced: same address and token, new identity.
        let b = SyncSessionDescriptor(datasetID: Wire.id(), serviceID: Wire.id(), datasetEpoch: Wire.id(), deviceID: Wire.id(), collectorEpoch: Wire.id(), baseURL: a.baseURL)
        await #expect(throws: SyncFailure.invalid("session_identity_changed:dataset,epoch,service,device,collector")) { try await sessions.validateActiveHandshake(a.sessionID, handshake: recoveryHello(b)) }
        let parked = try #require(try await sessions.followCandidate())
        #expect(parked.sessionID == a.sessionID)
        let token = try #require(try keys.load(sessionID: parked.sessionID))
        let followed = try await sessions.connect(b, token: token, handshake: recoveryHello(b))
        let m = try await sessions.snapshot()
        #expect(m.activeSessionID == followed.sessionID && followed.datasetID == b.datasetID)
        #expect(m.sessions[a.sessionID]?.status == .retired)
        #expect(try keys.load(sessionID: followed.sessionID) == "synthetic-fixed")
        #expect(try await sessions.followCandidate() == nil)
    }
    @Test func PendingRecoveryImportIsNotRetiredByFollowingTheSessionItParked() async throws {
        let root = FileManager.default.temporaryDirectory.appendingPathComponent(Wire.id())
        defer { try? FileManager.default.removeItem(at: root) }
        let keys = SyntheticSessionCredentials(), a = recoveryDescriptor()
        let sessions = try SyncSessionStore(root: root, credentials: keys)
        try await sessions.connect(a, token: "synthetic-fixed", handshake: recoveryHello(a))
        // Import parks the active session; its first handshake then fails (offline).
        let imported = SyncSessionDescriptor(datasetID: Wire.id(), serviceID: Wire.id(), datasetEpoch: Wire.id(), deviceID: Wire.id(), collectorEpoch: Wire.id(), baseURL: URL(string: "https://new.synthetic.invalid")!)
        _ = try await sessions.prepare(imported, token: "synthetic-import", recovery: true)
        var m = try await sessions.snapshot()
        #expect(m.activeSessionID == nil && m.sessions[a.sessionID]?.status == .recoveryRequired)
        // The parked session is not followed while the import waits.
        #expect(try await sessions.followCandidate() == nil)
        #expect(try await sessions.retireLeftoverPrepared().isEmpty)
        try await sessions.activate(imported.sessionID, handshake: recoveryHello(imported))
        m = try await sessions.snapshot()
        #expect(m.activeSessionID == imported.sessionID && m.sessions[a.sessionID]?.status == .retired)
    }
    @Test func LeftoverPreparedSessionForAnOldServerIsRetiredAndNeverBlocksTheActiveOne() async throws {
        let root = FileManager.default.temporaryDirectory.appendingPathComponent(Wire.id())
        defer { try? FileManager.default.removeItem(at: root) }
        let keys = SyntheticSessionCredentials()
        let sessions = try SyncSessionStore(root: root, credentials: keys)
        // Old address, prepared and never activated.
        let old = SyncSessionDescriptor(datasetID: Wire.id(), serviceID: Wire.id(), datasetEpoch: Wire.id(), deviceID: Wire.id(), collectorEpoch: Wire.id(), baseURL: URL(string: "https://old.synthetic.invalid")!)
        _ = try await sessions.prepare(old, token: "synthetic-old", recovery: true)
        #expect(try await sessions.retireLeftoverPrepared().isEmpty) // nothing active: it may still activate
        // The user connects to the new address.
        let current = SyncSessionDescriptor(datasetID: Wire.id(), serviceID: Wire.id(), datasetEpoch: Wire.id(), deviceID: Wire.id(), collectorEpoch: Wire.id(), baseURL: URL(string: "https://www.synthetic.invalid")!)
        let active = try await sessions.connect(current, token: "synthetic-fixed", handshake: recoveryHello(current))
        var m = try await sessions.snapshot()
        #expect(m.activeSessionID == active.sessionID && m.sessions[old.sessionID]?.status == .retired)

        // A manifest from an older build can still hold active + prepared.
        let stale = SyncSessionDescriptor(datasetID: Wire.id(), serviceID: Wire.id(), datasetEpoch: Wire.id(), deviceID: Wire.id(), collectorEpoch: Wire.id(), baseURL: URL(string: "https://old.synthetic.invalid")!)
        _ = try await sessions.prepare(stale, token: "synthetic-stale")
        let retired = try await sessions.retireLeftoverPrepared()
        #expect(retired.map(\.sessionID) == [stale.sessionID])
        m = try await sessions.snapshot()
        #expect(m.activeSessionID == active.sessionID && m.sessions[stale.sessionID]?.status == .retired)
        #expect(try await sessions.retireLeftoverPrepared().isEmpty)
    }
    @Test func RecoverySessionDoesNotReuseOldACKOutboxDeletedSetOrKeychainAccountAndCanRepeat() async throws {
        let root = FileManager.default.temporaryDirectory.appendingPathComponent(Wire.id())
        defer { try? FileManager.default.removeItem(at: root) }
        let keys = SyntheticSessionCredentials(), descriptors = [recoveryDescriptor(), recoveryDescriptor(), recoveryDescriptor()]
        let sessions = try SyncSessionStore(root: root, credentials: keys)
        let query = DiscoveryQuery(type: "HKWorkoutTypeIdentifier"), workout = Wire.id()
        var previous: [(URL, Data)] = []
        for (index, d) in descriptors.enumerated() {
            _ = try await sessions.prepare(d, token: "synthetic-\(index)", recovery: index > 0)
            if index > 0 {
                #expect(try await sessions.snapshot().activeSessionID == nil)
                #expect(try await sessions.snapshot().sessions[descriptors[index-1].sessionID]?.status == .recoveryRequired)
            }
            let restarted = try SyncSessionStore(root: root, credentials: keys) // Kill B / C
            try d.validateHandshake(recoveryHello(d)) // completed handshake, pointer still uncommitted
            #expect(try await restarted.snapshot().sessions[d.sessionID]?.status == .prepared)
            try await restarted.activate(d.sessionID, handshake: recoveryHello(d))
            let again = try SyncSessionStore(root: root, credentials: keys) // Kill D
            #expect(try await again.requireActive(d.sessionID).sessionID == d.sessionID)
            let directory = try SyncSessionStore.directory(root: root, sessionID: d.sessionID)
            let store = try OutboxStore(directory: directory)
            let state = await store.snapshot()
            #expect(state.receipts.isEmpty && state.deletedWorkouts.isEmpty && state.tombstones.isEmpty && state.localAnchors.isEmpty && state.tasks == nil)
            #expect(try await store.discoveryFlow(query).anchor == nil)
            for (path, bytes) in previous { #expect(try Data(contentsOf: path) == bytes) }
            // The same currently visible workout is rediscovered despite the old ACK/GC.
            let archive = try await store.savePayload(Data("synthetic-visible-workout".utf8))
            let event = DiscoveryEvent(type: query.type, uuid: workout, deleted: false, archiveFile: archive, archiveHash: Wire.hash(Data("synthetic-visible-workout".utf8)))
            let page = try await store.stageDiscovery(query, previousAnchor: nil, anchor: Data([UInt8(index+1)]), events: [event], hasMore: false)
            let reopened = try OutboxStore(directory: directory) // Kill E
            #expect(try await reopened.discoveryFlow(query).anchor == nil)
            try await reopened.promoteDiscovery(query, batchID: page)
            #expect(await reopened.discoverySnapshot().work[workout]?.generation == 1)
            var dirty = await reopened.snapshot(); dirty.receipts["synthetic"] = .string("ack"); dirty.deletedWorkouts = [workout]; dirty.tombstones = [workout]; dirty.localAnchors["synthetic"] = Data([99]); try await reopened.commit(dirty)
            let path = directory.appendingPathComponent("state.json"); previous.append((path, try Data(contentsOf: path)))
            #expect(try keys.load(sessionID: d.sessionID) == "synthetic-\(index)")
        }
        #expect(Set(descriptors.map(\.sessionID)).count == 3)
        #expect(try await sessions.snapshot().sessions.values.filter { $0.status == .retired }.count == 2)
        // A late archived callback changes only A's namespace; C is byte-for-byte stable.
        let currentPath = previous[2].0, currentBytes = try Data(contentsOf: currentPath)
        let old = try #require(try await sessions.resolveBackground(descriptors[0].backgroundIdentifier))
        let oldDir = try SyncSessionStore.directory(root: root, sessionID: old.sessionID)
        try OutboxStore.write(Data("late callback".utf8), to: oldDir.appendingPathComponent("old.transfer.json"))
        #expect(try Data(contentsOf: currentPath) == currentBytes)
    }
    @Test func RecoverySessionRequiresEveryHandshakeFieldAndActivationIsAtomic() async throws {
        let root = FileManager.default.temporaryDirectory.appendingPathComponent(Wire.id())
        defer { try? FileManager.default.removeItem(at: root) }
        let keys = SyntheticSessionCredentials(), a = recoveryDescriptor(), b = recoveryDescriptor()
        let sessions = try SyncSessionStore(root: root, credentials: keys)
        _ = try await sessions.prepare(a, token: "A"); try await sessions.activate(a.sessionID, handshake: recoveryHello(a))
        _ = try await sessions.prepare(b, token: "B", recovery: true)
        for field in ["protocolVersion", "datasetID", "datasetEpoch", "deviceID", "collectorEpoch", "serviceID", "datasetStatus"] {
            guard case .object(var fields) = recoveryHello(b) else { throw SyncFailure.invalid("fixture") }; fields[field] = .null
            await #expect(throws: (any Error).self) { try await sessions.activate(b.sessionID, handshake: .object(fields)) }
            #expect(try await sessions.snapshot().sessions[b.sessionID]?.status == .prepared)
        }
        try FileManager.default.setAttributes([.posixPermissions: 0o500], ofItemAtPath: root.path)
        await #expect(throws: (any Error).self) { try await sessions.activate(b.sessionID, handshake: recoveryHello(b)) }
        try FileManager.default.setAttributes([.posixPermissions: 0o700], ofItemAtPath: root.path)
        let m = try SyncSessionStore.read(root: root)
        #expect(m.activeSessionID == nil && m.sessions[a.sessionID]?.status == .recoveryRequired && m.sessions[b.sessionID]?.status == .prepared)
        try await sessions.activate(b.sessionID, handshake: recoveryHello(b))
        #expect(try SyncSessionStore.read(root: root).activeSessionID == b.sessionID)
    }
}
