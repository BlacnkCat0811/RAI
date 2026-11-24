import Foundation

public enum SyncSessionStatus: String, Codable, Sendable { case prepared, active, retired, recoveryRequired = "recovery_required" }
public struct SyncSessionDescriptor: Codable, Equatable, Sendable, Identifiable {
    public let sessionID: String
    public let datasetID: String
    public let serviceID: String
    public let datasetEpoch: String
    public let deviceID: String
    public let collectorEpoch: String
    public let protocolVersion: Int
    public let baseURL: URL
    public let createdAt: Date
    public var status: SyncSessionStatus
    public var id: String { sessionID }
    public var scope: Scope { Scope(serviceID: serviceID, datasetID: datasetID, datasetEpoch: datasetEpoch, collectorEpoch: collectorEpoch) }
    public var backgroundIdentifier: String { "com.rai.v2.sync." + sessionID }
    public init(sessionID: String = Wire.id(), datasetID: String, serviceID: String, datasetEpoch: String, deviceID: String, collectorEpoch: String, baseURL: URL, createdAt: Date = Date()) {
        self.sessionID = sessionID; self.datasetID = datasetID; self.serviceID = serviceID; self.datasetEpoch = datasetEpoch
        self.deviceID = deviceID; self.collectorEpoch = collectorEpoch; self.baseURL = baseURL; self.createdAt = createdAt
        protocolVersion = 3; status = .prepared
    }
    /// Compatibility first, then identity. Only an identity change means the
    /// server now holds a different dataset/device for the same address and
    /// token; the app then follows it instead of refusing the connection.
    public func validateHandshake(_ hello: JSON) throws {
        guard hello["protocolVersion"].integer == 3,
              hello["capabilities"]["workoutPayloadVersion"].integer == 6,
              hello["capabilities"]["workoutUUIDIngestVersion"].integer == 1 else {
            // The suffix names the values the server actually advertised so a
            // report can tell an old server from a broken response. Numbers
            // only: no identity and no health data.
            let detail = "protocol=\(hello["protocolVersion"].integer.map(String.init) ?? "-")"
                + ",payload=\(hello["capabilities"]["workoutPayloadVersion"].integer.map(String.init) ?? "-")"
                + ",uuid=\(hello["capabilities"]["workoutUUIDIngestVersion"].integer.map(String.init) ?? "-")"
            throw SyncFailure.invalid("unsupported_handshake:\(detail)")
        }
        guard hello["datasetStatus"].text == "active" else { throw SyncFailure.invalid("dataset_retired") }
        var mismatched: [String] = []
        if hello["datasetID"].text != datasetID { mismatched.append("dataset") }
        if hello["datasetEpoch"].text != datasetEpoch { mismatched.append("epoch") }
        if hello["serviceID"].text != serviceID { mismatched.append("service") }
        if hello["deviceID"].text != deviceID { mismatched.append("device") }
        if hello["collectorEpoch"].text != collectorEpoch { mismatched.append("collector") }
        guard mismatched.isEmpty else {
            throw SyncFailure.invalid("session_identity_changed:\(mismatched.joined(separator: ","))")
        }
    }
}
public protocol SessionCredentialStore: Sendable {
    func save(token: String, sessionID: String) throws
    func replace(token: String, sessionID: String) throws
    func load(sessionID: String) throws -> String?
}
public extension SessionCredentialStore {
    func replace(token: String, sessionID: String) throws { try save(token: token, sessionID: sessionID) }
}
public struct ConnectionInput: Equatable, Sendable {
    public let baseURL: URL
    public let token: String

    public init(baseURL: URL, token: String) {
        self.baseURL = baseURL
        self.token = token
    }

    public static func parse(
        address: String,
        token explicitToken: String = "",
        debugHTTPHost: String? = nil,
        isDebug: Bool = false
    ) throws -> ConnectionInput {
        try parse(address: address, token: explicitToken, debugHTTPHost: debugHTTPHost, isDebug: isDebug, allowConnectScheme: true)
    }

    private static func parse(
        address: String,
        token explicitToken: String,
        debugHTTPHost: String?,
        isDebug: Bool,
        allowConnectScheme: Bool
    ) throws -> ConnectionInput {
        let rawAddress = address.trimmingCharacters(in: .whitespacesAndNewlines)
        let rawExplicitToken = explicitToken.trimmingCharacters(in: .whitespacesAndNewlines)
        guard !rawAddress.isEmpty else { throw SyncFailure.invalid("invalid_api_origin") }

        if allowConnectScheme && rawAddress.lowercased().hasPrefix("rai://") {
            guard let link = URL(string: rawAddress),
                  let components = URLComponents(url: link, resolvingAgainstBaseURL: false),
                  components.scheme?.lowercased() == "rai",
                  components.host?.lowercased() == "connect",
                  components.user == nil, components.password == nil,
                  components.path.isEmpty || components.path == "/",
                  let items = components.queryItems else {
                throw SyncFailure.invalid("invalid_api_origin")
            }
            let urlItem = items.first { $0.name == "url" }?.value ?? ""
            let tokenItem = items.first { $0.name == "token" }?.value ?? ""
            let effectiveToken = rawExplicitToken.isEmpty ? tokenItem : rawExplicitToken
            return try parse(address: urlItem, token: effectiveToken, debugHTTPHost: debugHTTPHost, isDebug: isDebug, allowConnectScheme: false)
        }

        let normalizedAddress = rawAddress.contains("://") ? rawAddress : "https://" + rawAddress
        guard let url = URL(string: normalizedAddress),
              var components = URLComponents(url: url, resolvingAgainstBaseURL: false),
              components.user == nil, components.password == nil,
              components.path.isEmpty || components.path == "/",
              let host = components.host, !host.isEmpty else {
            throw SyncFailure.invalid("invalid_api_origin")
        }

        var queryToken: String?
        if let items = components.queryItems {
            for item in items {
                guard ["token", "epoch"].contains(item.name) || (item.name.isEmpty && (item.value ?? "").isEmpty) else {
                    throw SyncFailure.invalid("invalid_api_origin")
                }
            }
            if let value = items.first(where: { $0.name == "token" && !($0.value ?? "").isEmpty })?.value {
                queryToken = value
            }
        }

        var fragmentToken: String?
        if let fragment = components.fragment, !fragment.isEmpty {
            guard let fragmentComponents = URLComponents(string: "https://placeholder.invalid?" + fragment),
                  let items = fragmentComponents.queryItems,
                  items.contains(where: { $0.name == "token" }) else {
                throw SyncFailure.invalid("invalid_api_origin")
            }
            for item in items {
                guard ["token", "epoch"].contains(item.name) || (item.name.isEmpty && (item.value ?? "").isEmpty) else {
                    throw SyncFailure.invalid("invalid_api_origin")
                }
            }
            if let value = items.first(where: { $0.name == "token" && !($0.value ?? "").isEmpty })?.value {
                fragmentToken = value
            }
        }

        if let q = queryToken, let f = fragmentToken, q != f {
            throw SyncFailure.invalid("invalid_api_origin")
        }

        let embeddedToken = (queryToken ?? fragmentToken ?? "").trimmingCharacters(in: .whitespacesAndNewlines)
        let finalToken = rawExplicitToken.isEmpty ? embeddedToken : rawExplicitToken
        guard !finalToken.isEmpty else { throw SyncFailure.invalid("missing_device_token") }
        guard finalToken.rangeOfCharacter(from: .whitespacesAndNewlines) == nil else {
            throw SyncFailure.invalid("device_token_contains_whitespace")
        }

        let scheme = components.scheme?.lowercased()
        if scheme != "https" {
            if isDebug {
                guard scheme == "http", let debugHTTPHost, !debugHTTPHost.isEmpty, host == debugHTTPHost else {
                    throw SyncFailure.invalid("http_requires_configured_debug_host")
                }
            } else {
                throw SyncFailure.invalid("https_required")
            }
        }

        components.queryItems = nil
        components.query = nil
        components.fragment = nil
        components.path = ""
        guard let baseURL = components.url else { throw SyncFailure.invalid("invalid_api_origin") }
        return ConnectionInput(baseURL: baseURL, token: finalToken)
    }
}
public struct SyncSessionManifest: Codable, Sendable {
    public var version = 1
    public var activeSessionID: String?
    public var sessions: [String: SyncSessionDescriptor] = [:]
}
/// A single atomic manifest owns both the active pointer and all lifecycle states.
/// Outboxes and Keychain entries are immutable namespaces, never moved or cleared.
public actor SyncSessionStore {
    public nonisolated let root: URL
    private let credentials: any SessionCredentialStore
    private var activating = false
    public init(root: URL, credentials: any SessionCredentialStore) throws {
        self.root = root; self.credentials = credentials
        try FileManager.default.createDirectory(at: root.appendingPathComponent("sessions"), withIntermediateDirectories: true)
        _ = try Self.read(root: root)
    }
    public nonisolated static func read(root: URL) throws -> SyncSessionManifest {
        let file = root.appendingPathComponent("sessions.json")
        guard FileManager.default.fileExists(atPath: file.path) else { return SyncSessionManifest() }
        let m = try JSONDecoder().decode(SyncSessionManifest.self, from: Data(contentsOf: file))
        guard m.version == 1, m.sessions.allSatisfy({ $0.key == $0.value.sessionID }),
              m.sessions.values.filter({ $0.status == .active }).count == (m.activeSessionID == nil ? 0 : 1),
              m.activeSessionID == nil || m.sessions[m.activeSessionID!]?.status == .active else { throw SyncFailure.localState("invalid_session_manifest") }
        return m
    }
    public nonisolated static func directory(root: URL, sessionID: String) throws -> URL {
        guard UUID(uuidString: sessionID)?.uuidString.lowercased() == sessionID else { throw SyncFailure.invalid("invalid_session_id") }
        return root.appendingPathComponent("sessions", isDirectory: true).appendingPathComponent(sessionID, isDirectory: true)
    }
    private func persist(_ manifest: SyncSessionManifest) throws {
        try OutboxStore.write(JSONEncoder().encode(manifest), to: root.appendingPathComponent("sessions.json"))
    }
    public func snapshot() throws -> SyncSessionManifest { try Self.read(root: root) }
    @discardableResult public func prepare(_ descriptor: SyncSessionDescriptor, token: String, recovery: Bool = false) async throws -> SyncSessionDescriptor {
        var m = try Self.read(root: root)
        _ = try Self.directory(root: root, sessionID: descriptor.sessionID)
        for id in [descriptor.datasetID, descriptor.serviceID, descriptor.datasetEpoch, descriptor.deviceID, descriptor.collectorEpoch] {
            guard let uuid = UUID(uuidString: id), uuid.uuidString.lowercased() == id,
                  id != "00000000-0000-0000-0000-000000000000" else { throw SyncFailure.invalid("invalid_session_identity") }
        }
        let legacyFile = root.appendingPathComponent("state.json")
        if FileManager.default.fileExists(atPath: legacyFile.path) {
            let legacy = try JSONDecoder().decode(LocalState.self, from: Data(contentsOf: legacyFile))
            if let scope = legacy.scope {
                guard scope.datasetID != descriptor.datasetID, scope.datasetEpoch != descriptor.datasetEpoch,
                      scope.collectorEpoch != descriptor.collectorEpoch else { throw SyncFailure.invalid("legacy_session_identity_reused") }
            }
        }
        guard !token.isEmpty, descriptor.protocolVersion == 3, descriptor.status == .prepared else { throw SyncFailure.invalid("invalid_session_prepare") }
        if let existing = m.sessions[descriptor.sessionID] {
            guard existing.scope == descriptor.scope, existing.deviceID == descriptor.deviceID, existing.baseURL == descriptor.baseURL,
                  try credentials.load(sessionID: descriptor.sessionID) == token else { throw SyncFailure.localState("session_identity_conflict") }
            return existing
        }
        for existing in m.sessions.values {
            guard existing.datasetID != descriptor.datasetID, existing.datasetEpoch != descriptor.datasetEpoch,
                  existing.deviceID != descriptor.deviceID, existing.collectorEpoch != descriptor.collectorEpoch,
                  try credentials.load(sessionID: existing.sessionID) != token else { throw SyncFailure.invalid("session_identity_reused") }
        }
        // The durable descriptor precedes Outbox initialization; relaunch resumes it.
        try credentials.save(token: token, sessionID: descriptor.sessionID)
        if recovery, let old = m.activeSessionID {
            m.sessions[old]?.status = .recoveryRequired; m.activeSessionID = nil
        }
        m.sessions[descriptor.sessionID] = descriptor; try persist(m)
        let outbox = try OutboxStore(directory: Self.directory(root: root, sessionID: descriptor.sessionID))
        try await outbox.bind(descriptor.scope)
        return descriptor
    }
    public func activate(_ sessionID: String, handshake: JSON) async throws {
        guard !activating else { throw SyncFailure.localState("session_activation_in_progress") }
        activating = true; defer { activating = false }
        var m = try Self.read(root: root)
        guard var descriptor = m.sessions[sessionID], [.prepared, .active].contains(descriptor.status),
              try credentials.load(sessionID: sessionID) != nil else { throw SyncFailure.localState("session_not_prepared") }
        try descriptor.validateHandshake(handshake)
        let store = try OutboxStore(directory: Self.directory(root: root, sessionID: sessionID))
        try await store.bind(descriptor.scope)
        // No await between the current manifest read and its atomic replacement.
        m = try Self.read(root: root)
        guard let current = m.sessions[sessionID], [.prepared, .active].contains(current.status) else { throw SyncFailure.localState("session_not_prepared") }
        for (id, old) in m.sessions where old.status == .recoveryRequired && id != sessionID { m.sessions[id]?.status = .retired }
        if let old = m.activeSessionID, old != sessionID { m.sessions[old]?.status = .retired }
        descriptor.status = .active; m.sessions[sessionID] = descriptor; m.activeSessionID = sessionID
        try persist(m)
    }
    @discardableResult
    public func connect(_ candidate: SyncSessionDescriptor, token: String, handshake: JSON) async throws -> SyncSessionDescriptor {
        guard !activating else { throw SyncFailure.localState("session_activation_in_progress") }
        activating = true; defer { activating = false }
        guard !token.isEmpty else { throw SyncFailure.invalid("missing_device_token") }
        for id in [candidate.datasetID, candidate.serviceID, candidate.datasetEpoch, candidate.deviceID, candidate.collectorEpoch] {
            guard let uuid = UUID(uuidString: id), uuid.uuidString.lowercased() == id,
                  id != "00000000-0000-0000-0000-000000000000" else { throw SyncFailure.invalid("invalid_session_identity") }
        }
        try candidate.validateHandshake(handshake)
        var m = try Self.read(root: root)
        var target: SyncSessionDescriptor
        if let existing = m.sessions.values
            .filter({ $0.scope == candidate.scope && $0.deviceID == candidate.deviceID })
            .sorted(by: { ($0.status == .active ? 1 : 0, $0.createdAt) > ($1.status == .active ? 1 : 0, $1.createdAt) })
            .first {
            target = SyncSessionDescriptor(
                sessionID: existing.sessionID,
                datasetID: existing.datasetID,
                serviceID: existing.serviceID,
                datasetEpoch: existing.datasetEpoch,
                deviceID: existing.deviceID,
                collectorEpoch: existing.collectorEpoch,
                baseURL: candidate.baseURL,
                createdAt: existing.createdAt
            )
        } else {
            target = candidate
        }
        let directory = try Self.directory(root: root, sessionID: target.sessionID)
        let store = try OutboxStore(directory: directory)
        try await store.bind(target.scope)
        try credentials.replace(token: token, sessionID: target.sessionID)
        // No await between the current manifest read and its atomic replacement.
        m = try Self.read(root: root)
        // A connection the user confirmed replaces every other session,
        // including a prepared one left over from an older server.
        for (id, old) in m.sessions where id != target.sessionID && old.status != .retired {
            m.sessions[id]?.status = .retired
        }
        target.status = .active
        m.sessions[target.sessionID] = target
        m.activeSessionID = target.sessionID
        try persist(m)
        return target
    }
    /// Only an explicit operator declaration or validated identity mismatch calls this.
    /// HTTP status, timeout and connectivity errors never enter this transition.
    public func declareRecoveryRequired(_ sessionID: String) throws {
        var m = try Self.read(root: root)
        guard let d = m.sessions[sessionID], [.active, .recoveryRequired].contains(d.status) else { throw SyncFailure.localState("session_not_active") }
        m.sessions[sessionID]?.status = .recoveryRequired
        if m.activeSessionID == sessionID { m.activeSessionID = nil }
        try persist(m)
    }
    /// An identity change parks the session as recovery-required so the next
    /// round reconnects to the server's current identity with the same
    /// address and token. Compatibility errors leave the session untouched.
    public func validateActiveHandshake(_ sessionID: String, handshake: JSON) throws {
        let d = try requireActive(sessionID)
        do { try d.validateHandshake(handshake) }
        catch let SyncFailure.invalid(code) where code == "session_identity_changed" || code.hasPrefix("session_identity_changed:") {
            // The code carries the changed field names for diagnostics.
            try declareRecoveryRequired(sessionID); throw SyncFailure.invalid(code)
        }
    }
    /// Drops a leftover session that can never be used again, for example one
    /// prepared against a server that no longer speaks this protocol. The
    /// active session is never retired here.
    public func retire(_ sessionID: String) throws {
        var m = try Self.read(root: root)
        guard let d = m.sessions[sessionID], d.status != .active else { return }
        m.sessions[sessionID]?.status = .retired
        if m.activeSessionID == sessionID { m.activeSessionID = nil }
        try persist(m)
    }
    /// A prepared session only waits for activation while nothing is active
    /// (recovery import clears the active pointer first). Next to an active
    /// session it is a leftover, e.g. from an older server, and is retired.
    @discardableResult
    public func retireLeftoverPrepared() throws -> [SyncSessionDescriptor] {
        var m = try Self.read(root: root)
        guard m.activeSessionID != nil else { return [] }
        let leftovers = m.sessions.values.filter { $0.status == .prepared }
        guard !leftovers.isEmpty else { return [] }
        for d in leftovers { m.sessions[d.sessionID]?.status = .retired }
        try persist(m)
        return leftovers
    }
    /// The newest parked session whose address and token can follow the server.
    /// A prepared session waiting for activation (a recovery import that parked
    /// the old one) outranks following: following would connect the parked
    /// session and retire the import before it ever handshakes.
    public func followCandidate() throws -> SyncSessionDescriptor? {
        let m = try Self.read(root: root)
        guard m.activeSessionID == nil, !m.sessions.values.contains(where: { $0.status == .prepared }) else { return nil }
        return m.sessions.values.filter { $0.status == .recoveryRequired }.max { $0.createdAt < $1.createdAt }
    }
    public func requireActive(_ sessionID: String) throws -> SyncSessionDescriptor {
        let m = try Self.read(root: root)
        guard m.activeSessionID == sessionID, let d = m.sessions[sessionID], d.status == .active else { throw SyncFailure.localState("session_not_active") }
        return d
    }
    /// Resolve a late callback using its immutable identifier, never the active pointer.
    public func resolveBackground(_ identifier: String) throws -> SyncSessionDescriptor? {
        try Self.read(root: root).sessions.values.first { $0.backgroundIdentifier == identifier }
    }
}

/// Operator private JSON package. Token is consumed only by the session Keychain.
public struct RecoveryCredentialPackage: Decodable, Sendable {
    public struct Identity: Decodable, Sendable {
        public let datasetID, datasetEpoch, deviceID, collectorEpoch, serviceID, token: String
    }
    public let operationID, operationType, baseURL: String
    public let protocolVersion: Int
    public let enrollment: Identity
    public func descriptor() throws -> SyncSessionDescriptor {
        guard operationType == "disaster_recovery", protocolVersion == 3,
              UUID(uuidString: operationID)?.uuidString.lowercased() == operationID,
              let url = URL(string: baseURL), url.host != nil, url.user == nil, url.password == nil,
              url.query == nil, url.fragment == nil, url.path.isEmpty || url.path == "/",
              url.scheme == "https" || (url.scheme == "http" && ["127.0.0.1", "localhost"].contains(url.host!)),
              !enrollment.token.isEmpty else { throw SyncFailure.invalid("invalid_recovery_package") }
        return SyncSessionDescriptor(sessionID: operationID, datasetID: enrollment.datasetID, serviceID: enrollment.serviceID,
            datasetEpoch: enrollment.datasetEpoch, deviceID: enrollment.deviceID, collectorEpoch: enrollment.collectorEpoch, baseURL: url)
    }
}
