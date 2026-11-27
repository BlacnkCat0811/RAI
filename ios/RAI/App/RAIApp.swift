import SwiftUI
import UIKit
import SyncCore
import UniformTypeIdentifiers
#if DEBUG
import HealthKit
#endif

/// The last few sync failures, kept on the device so a report can name the
/// stage that failed without a debugger. Only failure codes, capability
/// numbers and session states are recorded: no health values, no tokens, no
/// server responses.
enum SyncDiagnostics {
  struct Entry: Codable, Sendable {
    var at: Date
    var stage: String
    var code: String
    var detail: String
  }

  private static let key = "syncDiagnostics.entries"
  private static let limit = 6

  /// A stable, value-free code for logs and the diagnostics list: the
  /// server's error code (suffix dropped, it can carry a metadata key), the
  /// local failure code, or else only the error's type name.
  static func code(_ error: any Error) -> String {
    if let upload = error as? UploadError {
      let code = UserFacingText.stableCode(upload.code)
      return code.isEmpty ? "http_\(upload.status)" : code
    }
    guard let failure = error as? SyncFailure else { return String(describing: type(of: error)) }
    switch failure {
    case .invalid(let code), .localState(let code): return code
    case .receiptMismatch: return "receipt_mismatch"
    }
  }

  static func record(stage: String, code: String, detail: String = "") {
    var entries = load()
    entries.append(Entry(at: Date(), stage: stage, code: code, detail: detail))
    if entries.count > limit { entries.removeFirst(entries.count - limit) }
    guard let data = try? JSONEncoder().encode(entries) else { return }
    UserDefaults.standard.set(data, forKey: key)
  }

  static func record(stage: String, error: any Error, detail: String = "") {
    record(stage: stage, code: code(error), detail: detail)
  }

  static func load() -> [Entry] {
    guard let data = UserDefaults.standard.data(forKey: key),
          let entries = try? JSONDecoder().decode([Entry].self, from: data) else { return [] }
    return entries
  }

  static func clear() { UserDefaults.standard.removeObject(forKey: key) }

  static func text() -> String {
    load().map { entry in
      // Entries survive app updates; the date shows whether one is stale.
      let time = entry.at.formatted(.dateTime.month(.twoDigits).day(.twoDigits).hour(.twoDigits(amPM: .omitted)).minute(.twoDigits).second(.twoDigits))
      return entry.detail.isEmpty
        ? "\(time) \(entry.stage) \(entry.code)"
        : "\(time) \(entry.stage) \(entry.code) [\(entry.detail)]"
    }.joined(separator: "\n")
  }
}

/// Shown at the bottom of the connection and workout-sync screens. A sync that
/// never leaves the phone leaves no server log line, so the last local failure
/// has to be readable here.
struct SyncDiagnosticsCard: View {
  @State private var text = SyncDiagnostics.text()

  var body: some View {
    VStack(alignment: .leading, spacing: 8) {
      HStack {
        Text("同步诊断").font(.footnote.weight(.semibold)).foregroundStyle(RAIColors.primary)
        Spacer()
        Button("清除") {
          SyncDiagnostics.clear()
          text = ""
        }
        .font(.caption)
        .frame(minWidth: 44, minHeight: 44, alignment: .trailing)
        .contentShape(Rectangle())
      }
      Text(text.isEmpty ? "暂无记录" : text)
        .font(.caption2.monospaced())
        .foregroundStyle(RAIColors.secondary)
        .textSelection(.enabled)
        .fixedSize(horizontal: false, vertical: true)
    }
    .padding(12)
    .frame(maxWidth: .infinity, alignment: .leading)
    .raiGlass()
    .onAppear { text = SyncDiagnostics.text() }
  }
}

/// The release build's view of the diagnostics: one line naming the newest
/// local sync problem of the last week, in user words, with a way to dismiss
/// it. Cleanup notes are housekeeping, not problems, and are left out. The
/// full list stays behind the developer options of a debug build.
struct SyncIssueLine: View {
  @State private var issue = SyncIssueLine.latest()

  static func latest(now: Date = Date()) -> SyncDiagnostics.Entry? {
    SyncDiagnostics.load().last { $0.stage != "cleanup" && now.timeIntervalSince($0.at) <= 7 * 86_400 }
  }

  var body: some View {
    Group {
      if let issue {
        HStack(alignment: .firstTextBaseline, spacing: 8) {
          Text("最近同步问题：\(issue.at.formatted(.dateTime.month().day().hour().minute())) · \(UserFacingText.error(issue.code))")
            .font(.caption)
            .foregroundStyle(RAIColors.secondary)
            .fixedSize(horizontal: false, vertical: true)
          Spacer(minLength: 0)
          Button("清除") {
            SyncDiagnostics.clear()
            self.issue = nil
          }
          .font(.caption)
          .frame(minWidth: 44, minHeight: 44, alignment: .trailing)
          .contentShape(Rectangle())
        }
        .accessibilityElement(children: .combine)
        .accessibilityIdentifier("sync.lastIssue")
      }
    }
    .onAppear { issue = Self.latest() }
  }
}

/// One Workout's result in the current manual upload round. Only `succeeded`
/// and `failed` are final; intermediate states exist while the batch runs.
struct WorkoutUploadResult: Sendable, Equatable {
    enum State: String, Sendable, Equatable { case pending, uploading, succeeded, failed }
    var state: State
    var acceptedAt: Date?
    var errorCode: String?
    var reason: String?
    var isFinished: Bool { state == .succeeded || state == .failed }
}

/// The exact user-selected set for one foreground round. Its summary counts
/// the whole selection, including records never started after an interruption.
struct WorkoutBatch: Sendable, Equatable {
    let ids: [String]
    let startedAt: Date
    var finishedAt: Date?
    var duration: TimeInterval? { finishedAt.map { $0.timeIntervalSince(startedAt) } }
}

@MainActor @Observable
final class SyncModel {
    static let shared = SyncModel()
    static let workoutPageSize = 100
    var authorization = UserDefaults.standard.bool(forKey: "healthAuthorizationRequested") ? "已请求读取权限；数据是否可用由系统管理" : "尚未请求"
    var status = "空闲"
    var pendingChanges = 0
    /// One line per daily type: backfilling / synced, with the last page time.
    var dailyProgress: [String] = []
    var error: String?
    private var operationBusy = false
    /// Daily health (HRV, resting HR, sleep, VO2): automatic scans and the
    /// manual "同步日常健康" round.
    let syncScheduler: ForegroundSyncScheduler
    /// Workout upload batches. A separate lane, so a new run never waits for a
    /// daily backfill round and a Workout batch never stops daily delivery.
    let workoutScheduler: ForegroundSyncScheduler
    /// Anything in flight. Session switches and authorization wait for this.
    var busy: Bool {
        get { operationBusy || syncScheduler.isRunning || workoutScheduler.isRunning }
        set { operationBusy = newValue }
    }
    /// The Workout list and its selection only wait for Workout work.
    var workoutBusy: Bool { operationBusy || workoutScheduler.isRunning }
    var canStartWorkoutSync: Bool { !operationBusy && workoutScheduler.mode != .manual }
    var canStartDailySync: Bool { !operationBusy && syncScheduler.mode != .manual }
    var workouts: [HealthWorkoutSummary] = []
    var selected: Set<String> = []
    var loadingWorkouts = false
    var loadingMoreWorkouts = false
    var hasMoreWorkouts = false
    var workoutResults: [String: WorkoutUploadResult] = [:]
    var batch: WorkoutBatch?
    var currentWorkoutID: String?
    var workoutsRefreshedAt: Date?
    /// Last server acceptance of a Workout. The per-round results above live in
    /// memory only, so without this a relaunch would claim "尚未同步" even
    /// though the server already holds the record.
    private(set) var lastUploadAt: Date? = UserDefaults.standard.object(forKey: SyncModel.lastUploadKey) as? Date
    private static let lastUploadKey = "workoutLastUploadAt"
    private var workoutCursor: Date?
    private var pageWorkoutIDs: [String] = []
    private var workoutUploadOwner: UUID?
    /// Workouts the server has accepted, persisted per session so the list and
    /// its filters survive a relaunch. `workoutResults` is seeded from this.
    private var acceptedWorkouts: [String: Date] = [:]
    private var acceptedWorkoutsFile: URL?
    private static let acceptedWorkoutsName = "accepted-workouts.json"
    private var repeatedWorkoutsFile: URL?
    private static let repeatedWorkoutsName = "repeated-workouts.json"
    /// Keeps a running Workout upload alive for the short grace period iOS gives
    /// a backgrounded app, instead of cancelling it the moment the app leaves.
    private var backgroundUploadTask: UIBackgroundTaskIdentifier = .invalid
    var canLoadMoreWorkouts: Bool { hasMoreWorkouts && !loadingMoreWorkouts && !workoutBusy && !loadingWorkouts }
    #if DEBUG
    var dailyRDIsolated = false
    var inspectionStatus: String?
    #endif
    private(set) var activeSessionID: String?
    private(set) var activeServerHost: String?
    private(set) var connectionRevision = 0
    var sessions: SyncSessionStore?
    var transferRegistry: [String: BackgroundTransfers] = [:]
    private(set) var transfers: BackgroundTransfers?
    var coordinator: SyncCoordinator?
    var store: OutboxStore?
    /// Today's training session on Apple Watch. Lives here, not in a page, so
    /// HealthKit background wakes reconcile the watch too.
    let watchSchedule = WatchScheduleService()
    var task: Task<Void, Never>?
    #if DEBUG
    var localAcceptanceProduct: ProductModel?
    var localAcceptanceOriginalManifestSHA: String?
    #endif
    init(syncScheduler: ForegroundSyncScheduler = ForegroundSyncScheduler(),
         workoutScheduler: ForegroundSyncScheduler = ForegroundSyncScheduler()) {
        self.syncScheduler = syncScheduler
        self.workoutScheduler = workoutScheduler
        #if DEBUG
        if ProcessInfo.processInfo.environment["RAI_LOCAL_DEVICE_ACCEPTANCE"] == "1" { return }
        #endif
        do {
            let directory = try ClientConfiguration.sessionRoot()
            let sessions = try SyncSessionStore(root: directory, credentials: SessionKeychain())
            self.sessions = sessions
            if let descriptor = try ClientConfiguration.activeDescriptor() {
                try install(descriptor)
            } else {
                // Preserve the pre-session Outbox at its original path. It is never uploaded or discovered.
                self.store = try OutboxStore(directory: directory)
            }
            #if DEBUG
            // Device-acceptance bootstrap only. The value is supplied through
            // the launch environment by the local acceptance runner and is
            // never written to logs, source, build settings or evidence.
            if let raw = ProcessInfo.processInfo.environment["RAI_ACCEPTANCE_CONFIG_JSON"],
               let data = raw.data(using: .utf8),
               let value = try? JSONDecoder().decode(AcceptanceConfig.self, from: data) {
                Task {
                    await waitUntilIdle()
                    try? await bindNewSession(baseURL: value.baseURL, collectorEpoch: value.collectorEpoch, token: value.token)
                }
            }
            #endif
        } catch { self.error = "本地状态不可用，现有文件已保留。" }
    }
    private func install(_ descriptor: SyncSessionDescriptor) throws {
        guard let sessions else { throw SyncFailure.localState("session_store_unavailable") }
        // A recheck scheduled under the previous session belongs to that
        // session only; do not let it wake an upload on the new server.
        workoutRecheck?.cancel(); workoutRecheck = nil
        ClientConfiguration.invalidateCache()
        let directory = try SyncSessionStore.directory(root: sessions.root, sessionID: descriptor.sessionID)
        let store = try OutboxStore(directory: directory)
        let transfers = transferRegistry[descriptor.backgroundIdentifier] ?? BackgroundTransfers(directory: directory, identifier: descriptor.backgroundIdentifier, sessionID: descriptor.sessionID)
        transferRegistry[descriptor.backgroundIdentifier] = transfers
        let previousCoordinator = self.coordinator
        workoutObserverInstalled = false
        if let previousCoordinator {
            Task { await previousCoordinator.stopObservers() }
        }
        self.store = store; self.transfers = transfers
        self.coordinator = SyncCoordinator(store: store, sessionStore: sessions, sessionID: descriptor.sessionID)
        activeSessionID = descriptor.sessionID
        activeServerHost = descriptor.baseURL.host
        // Leaving a session clears its workouts from the watch first.
        watchSchedule.bind(namespace: descriptor.sessionID)
        connectionRevision += 1
        acceptedWorkoutsFile = directory.appendingPathComponent(Self.acceptedWorkoutsName)
        acceptedWorkouts = Self.readAcceptedWorkouts(acceptedWorkoutsFile)
        repeatedWorkoutsFile = directory.appendingPathComponent(Self.repeatedWorkoutsName)
        repeatedWorkouts = Self.readAcceptedWorkouts(repeatedWorkoutsFile)
        // Server answers and upload times belong to the session they came from.
        remoteRejected = [:]; remoteImported = []
        lastUploadAt = UserDefaults.standard.object(forKey: Self.sessionUploadKey(descriptor.sessionID)) as? Date
            ?? acceptedWorkouts.values.max()
        workouts = []; selected = []; batch = nil; currentWorkoutID = nil
        workoutResults = acceptedWorkouts.mapValues { WorkoutUploadResult(state: .succeeded, acceptedAt: $0) }
        workoutCursor = nil; pageWorkoutIDs = []; hasMoreWorkouts = false; pendingChanges = 0
    }
    /// A user-started switch to another server or a recovery session waits
    /// for Workout uploads to end: a round's results are written to the active
    /// session's ledger, and after a switch that is the new server's. Identity
    /// following inside a round (same address and token) is not blocked here.
    private var sessionSwitchBlocked: Bool {
        busy || loadingWorkouts || workoutUploadOwner != nil || autoSyncRunning
    }
    func bindNewSession(address: String, token: String = "", expectedCollectorEpoch: String? = nil) async throws {
        guard !sessionSwitchBlocked, let sessions else { throw SyncFailure.localState("session_switch_busy") }
        busy = true; defer { busy = false }
        recoveryWake?.cancel()
        let connection = try ClientConfiguration.validatedConnection(address: address, token: token)
        var normalizedExpectedEpoch: String?
        if let expected = expectedCollectorEpoch?.trimmingCharacters(in: .whitespacesAndNewlines), !expected.isEmpty {
            guard let uuid = UUID(uuidString: expected), uuid.uuidString != "00000000-0000-0000-0000-000000000000" else {
                throw SyncFailure.invalid("invalid_collector_epoch")
            }
            normalizedExpectedEpoch = uuid.uuidString.lowercased()
        }
        let api = RAIAPIClient(baseURL: connection.baseURL, token: connection.token)
        // Probe supplies operator-enrolled identity; it never creates a dataset.
        let hello = try await api.call("GET", "/v2/handshake")
        guard let dataset = hello["datasetID"].text, let epoch = hello["datasetEpoch"].text,
              let service = hello["serviceID"].text, let device = hello["deviceID"].text,
              let collectorEpoch = hello["collectorEpoch"].text else {
            throw SyncFailure.invalid("unsupported_handshake:\(Self.handshakeIdentityDetail(hello))")
        }
        if let normalizedExpectedEpoch, collectorEpoch != normalizedExpectedEpoch {
            throw SyncFailure.invalid("session_handshake_mismatch")
        }
        let candidate = SyncSessionDescriptor(datasetID: dataset, serviceID: service, datasetEpoch: epoch, deviceID: device,
            collectorEpoch: collectorEpoch, baseURL: connection.baseURL)
        let active = try await sessions.connect(candidate, token: connection.token, handshake: hello)
        try install(active)
        // A confirmed connection starts clean: earlier failures belong to
        // sessions that were just retired.
        SyncDiagnostics.clear()
        apply(await store!.snapshot()); status = "已连接，等待同步"
    }
    func bindNewSession(baseURL: String, collectorEpoch: String, token: String) async throws {
        try await bindNewSession(address: baseURL, token: token, expectedCollectorEpoch: collectorEpoch)
    }
    /// A `rai://connect?url=…&token=…` link or pasted URL with token only
    /// proposes a server; the user confirms it by name before anything is stored.
    struct PendingConnection: Equatable {
        let baseURL: String, token: String
        var host: String { URL(string: baseURL)?.host ?? baseURL }
    }
    var pendingConnection: PendingConnection?
    func receiveConnectLink(_ link: URL) {
        guard link.scheme?.lowercased() == "rai", link.host?.lowercased() == "connect" else { return }
        receiveConnectionText(link.absoluteString)
    }
    func receiveConnectionText(_ text: String) {
        guard let parsed = try? ClientConfiguration.validatedConnection(address: text) else {
            connectionNotice = "连接地址无效，请检查地址和访问令牌。"; return
        }
        pendingConnection = PendingConnection(baseURL: parsed.baseURL.absoluteString, token: parsed.token)
    }
    /// Result of the last connection attempt, shown as an alert wherever the
    /// user happens to be: a link can arrive on any screen.
    var connectionNotice: String?
    /// A foreground scan or automatic upload started at launch holds a sync
    /// flag for a moment; a connection confirmed right then waits for it
    /// instead of failing with session_switch_busy.
    func waitUntilIdle() async {
        for _ in 0..<100 where sessionSwitchBlocked {
            try? await Task.sleep(for: .milliseconds(100))
        }
    }
    func confirmPendingConnection() async {
        guard let pending = pendingConnection else { return }
        pendingConnection = nil
        await waitUntilIdle()
        do {
            try await bindNewSession(address: pending.baseURL, token: pending.token)
            error = nil
            status = "已连接到 \(pending.host)"
            connectionNotice = UserDefaults.standard.bool(forKey: "healthAuthorizationRequested")
                ? "已连接到 \(pending.host)。"
                : "已连接到 \(pending.host)。下一步：在「我的 → 服务器与健康授权」中授权读取健康数据。"
        } catch {
            SyncDiagnostics.record(stage: "connect_link", error: error)
            connectionNotice = UserFacingText.connectionFailure(error, prefix: "连接未保存：")
        }
    }
    func importRecoverySession(_ data: Data) async throws {
        guard !sessionSwitchBlocked, let sessions else { throw SyncFailure.localState("session_switch_busy") }
        let package = try JSONDecoder().decode(RecoveryCredentialPackage.self, from: data)
        let descriptor = try package.descriptor()
        _ = try ClientConfiguration.validatedSecret(baseURL: package.baseURL, collectorEpoch: descriptor.collectorEpoch, token: package.enrollment.token)
        busy = true; defer { busy = false }
        recoveryWake?.cancel()
        _ = try await sessions.prepare(descriptor, token: package.enrollment.token, recovery: true)
        let previousCoordinator = self.coordinator
        workoutObserverInstalled = false
        activeSessionID = nil; activeServerHost = nil; coordinator = nil; transfers = nil
        await previousCoordinator?.stopObservers()
        let hello = try await RAIAPIClient(baseURL: descriptor.baseURL, token: package.enrollment.token).call("GET", "/v2/handshake")
        try await sessions.activate(descriptor.sessionID, handshake: hello)
        try install(try await sessions.requireActive(descriptor.sessionID))
        apply(await store!.snapshot()); status = "恢复会话已启用；将从当前可见健康历史重新发现"
    }
    /// Both lanes call this before they touch the session; the second caller
    /// waits for the first instead of activating the same session twice.
    private var sessionResume: Task<Void, any Error>?
    private func resumePreparedSession() async throws {
        if let running = sessionResume { try await running.value; return }
        let task = Task { try await self.activatePreparedSession() }
        sessionResume = task
        defer { sessionResume = nil }
        try await task.value
    }
    private func activatePreparedSession() async throws {
        guard let sessions else { return }
        do {
            if try await followServerIdentity() { return }
        } catch {
            // A parked session for a server that no longer speaks this
            // protocol cannot be followed; it must not block the session that
            // already works.
            SyncDiagnostics.record(stage: "follow", error: error)
            if Self.isIncompatible(error), let parked = try? await sessions.followCandidate() {
                try? await sessions.retire(parked.sessionID)
            }
        }
        // With an active session, a prepared one is never handshaken: it is a
        // leftover (for example one pointing at an old server address).
        for leftover in try await sessions.retireLeftoverPrepared() {
            SyncDiagnostics.record(stage: "cleanup", code: "retired_prepared_session",
                                   detail: "host=\(leftover.baseURL.host ?? "-")")
        }
        let manifest = try await sessions.snapshot()
        guard manifest.activeSessionID == nil else { return }
        let prepared = manifest.sessions.values.filter { $0.status == .prepared }
        guard prepared.count == 1, let descriptor = prepared.first,
              let secret = try ClientConfiguration.load(sessionID: descriptor.sessionID) else { return }
        let hello: JSON
        do {
            hello = try await RAIAPIClient(baseURL: descriptor.baseURL, token: secret.token).call("GET", "/v2/handshake")
            try await sessions.activate(descriptor.sessionID, handshake: hello)
        } catch {
            SyncDiagnostics.record(stage: "prepared", error: error,
                                   detail: "host=\(descriptor.baseURL.host ?? "-")")
            if Self.isIncompatible(error) {
                // Left over from an older server. Retire it and keep the
                // session the manifest already points at, so the next round
                // does not fail on it again.
                try? await sessions.retire(descriptor.sessionID)
                try await installActiveSession()
            } else if Self.isStalePrepared(error),
                      manifest.sessions.values.contains(where: { $0.status == .recoveryRequired }) {
                // Its token is refused or it names another identity, so it can
                // never activate; while it exists, the parked session cannot
                // follow the server either. Retire it and follow instead.
                try? await sessions.retire(descriptor.sessionID)
                SyncDiagnostics.record(stage: "cleanup", code: "retired_stale_prepared",
                                       detail: "host=\(descriptor.baseURL.host ?? "-")")
                _ = try await followServerIdentity()
            }
            return
        }
        try install(try await sessions.requireActive(descriptor.sessionID))
    }
    /// Installs the session the manifest already points at, if it is usable.
    private func installActiveSession() async throws {
        guard let sessions, let manifest = try? await sessions.snapshot(),
              let activeID = manifest.activeSessionID,
              let descriptor = manifest.sessions[activeID], descriptor.status == .active else { return }
        try install(descriptor)
    }
    /// A prepared session the server will not activate: its token is refused
    /// or the server now serves another identity. Network errors may recover.
    private static func isStalePrepared(_ error: any Error) -> Bool {
        if let upload = error as? UploadError {
            return upload.status == 401 || UserFacingText.stableCode(upload.code) == "authentication_required"
        }
        guard let failure = error as? SyncFailure, case .invalid(let code) = failure else { return false }
        return UserFacingText.stableCode(code) == "session_identity_changed"
    }
    /// The server no longer speaks this protocol at all. Network and
    /// authentication errors are not incompatibility: they may recover.
    private static func isIncompatible(_ error: any Error) -> Bool {
        guard let failure = error as? SyncFailure, case .invalid(let code) = failure else { return false }
        let base = UserFacingText.stableCode(code)
        return base == "unsupported_handshake" || base == "dataset_retired"
    }
    /// The server is identified by address + token only. When its dataset,
    /// epoch or device changed (a rebuilt database or a new dataset), the
    /// parked session reconnects to the current identity with the same address
    /// and token; nothing is asked of the user.
    private func followServerIdentity() async throws -> Bool {
        guard let sessions, let parked = try await sessions.followCandidate(),
              let secret = try ClientConfiguration.load(sessionID: parked.sessionID) else { return false }
        let hello = try await RAIAPIClient(baseURL: parked.baseURL, token: secret.token).call("GET", "/v2/handshake")
        guard let dataset = hello["datasetID"].text, let epoch = hello["datasetEpoch"].text,
              let service = hello["serviceID"].text, let device = hello["deviceID"].text,
              let collectorEpoch = hello["collectorEpoch"].text else {
            throw SyncFailure.invalid("unsupported_handshake:\(Self.handshakeIdentityDetail(hello))")
        }
        let candidate = SyncSessionDescriptor(datasetID: dataset, serviceID: service, datasetEpoch: epoch, deviceID: device,
            collectorEpoch: collectorEpoch, baseURL: parked.baseURL)
        let active = try await sessions.connect(candidate, token: secret.token, handshake: hello)
        try install(active)
        return true
    }
    /// An identity change found mid-round parks the session; one reconnect
    /// and retry lets the same round finish against the new identity.
    private static func isIdentityChange(_ error: any Error) -> Bool { SyncCoordinator.sessionMoved(error) }
    func backgroundTransfers(identifier: String) async -> BackgroundTransfers? {
        if let transfer = transferRegistry[identifier] { return transfer }
        guard let sessions else { return nil }
        if identifier == BackgroundTransfers.identifier {
            // The fixed legacy identifier always resolves to the original directory.
            let transfer = BackgroundTransfers(directory: sessions.root)
            transferRegistry[identifier] = transfer; return transfer
        }
        guard let descriptor = try? await sessions.resolveBackground(identifier),
              let directory = try? SyncSessionStore.directory(root: sessions.root, sessionID: descriptor.sessionID) else { return nil }
        let transfer = BackgroundTransfers(directory: directory, identifier: identifier, sessionID: descriptor.sessionID)
        transferRegistry[identifier] = transfer; return transfer
    }
    func reconcileWorkoutTransfers(identifier: String? = nil) async {
        guard let coordinator, let transfers,
              identifier == nil || identifier == transfersIdentifier else { return }
        let owner = activeSessionID
        guard let outcomes = try? await coordinator.reconcileWorkoutUploads(transfers: transfers),
              activeSessionID == owner else { return }
        for outcome in outcomes {
            if let accepted = outcome.acceptedAt, acceptedWorkouts[outcome.workoutID].map({ $0 >= accepted }) == true { continue }
            applyUploadOutcome(outcome)
        }
    }
    private var transfersIdentifier: String? {
        transferRegistry.first { $0.value === transfers }?.key
    }
    func authorize() {
        #if DEBUG
        if DailyDeviceDiagnostics.enabled, !dailyRDIsolated { status = "请先完成独立验收会话连接"; return }
        #endif
        guard !busy, let coordinator else { return }
        busy = true
        task = Task {
            defer { busy = false }
            do {
                try await coordinator.authorize()
                authorization = "已请求读取权限；数据是否可用由系统管理"
                UserDefaults.standard.set(true, forKey: "healthAuthorizationRequested")
                // Observers only mark local discovery work. They never start an
                // upload; a Workout is sent only by the explicit sync button.
                await installObservers()
            } catch { self.error = "健康数据授权请求失败。" }
        }
    }
    func loadWorkouts() async {
        #if DEBUG
        if DailyDeviceDiagnostics.enabled { return }
        #endif
        guard !loadingWorkouts, !workoutBusy else { return }
        guard let coordinator else {
            // Nothing is connected, so no request can be made; say so instead
            // of leaving an older message on screen.
            error = "尚未连接服务器：请在「服务器与健康授权」查看连接状态。"
            SyncDiagnostics.record(stage: "workouts", code: "no_coordinator", detail: await Self.sessionDetail(sessions))
            return
        }
        loadingWorkouts = true; defer { loadingWorkouts = false }
        do {
            if let store { apply(await store.snapshot()) }
            let page = try await coordinator.workoutPage(before: nil, limit: Self.workoutPageSize)
            workouts = page
            workoutCursor = page.last?.start
            pageWorkoutIDs = page.map(\.id)
            hasMoreWorkouts = page.count >= Self.workoutPageSize
            selected = selected.intersection(Set(page.map(\.id)))
            workoutsRefreshedAt = Date()
            // One request settles every row (also after a reinstall or a new phone).
            let visible = page.map(\.id)
            Task { await refreshRemoteStatuses(visible) }
            if !workoutBusy {
                if workouts.isEmpty { status = "健康 App 中还没有可读取的跑步记录" }
                error = nil
            }
        } catch is CancellationError {
            // Leaving the page cancels the read; that is not a failure.
        } catch let failure as SyncFailure {
            error = UserFacingText.syncFailure(failure)
            SyncDiagnostics.record(stage: "workouts", error: failure)
        } catch {
            self.error = "健康记录列表读取失败，请检查授权。"
            SyncDiagnostics.record(stage: "workouts", error: error)
        }
    }
    /// Session states as one short string, for the diagnostics card.
    static func sessionDetail(_ sessions: SyncSessionStore?) async -> String {
        guard let sessions, let manifest = try? await sessions.snapshot() else { return "session=none" }
        let states = manifest.sessions.values.filter { $0.status != .retired }
            .map { "\($0.status.rawValue)@\($0.baseURL.host ?? "-")" }.sorted()
        return states.isEmpty ? "sessions=empty" : "sessions=\(states.joined(separator: "|"))"
    }
    /// Which identity fields the handshake left out. Field names only.
    static func handshakeIdentityDetail(_ hello: JSON) -> String {
        var missing: [String] = []
        if hello["datasetID"].text == nil { missing.append("dataset") }
        if hello["datasetEpoch"].text == nil { missing.append("epoch") }
        if hello["serviceID"].text == nil { missing.append("service") }
        if hello["deviceID"].text == nil { missing.append("device") }
        if hello["collectorEpoch"].text == nil { missing.append("collector") }
        return "identity-missing=\(missing.joined(separator: "|"))"
    }
    /// Appends one older page without touching the current selection. The
    /// cursor is the last loaded start date, so pages never overlap.
    func loadMoreWorkouts() async {
        guard canLoadMoreWorkouts, let coordinator else { return }
        loadingMoreWorkouts = true; defer { loadingMoreWorkouts = false }
        do {
            let page = try await coordinator.workoutPage(before: workoutCursor, limit: Self.workoutPageSize)
            let loaded = Set(workouts.map(\.id))
            workouts.append(contentsOf: page.filter { !loaded.contains($0.id) })
            let advanced = page.last.map { $0.start != workoutCursor } ?? false
            if let last = page.last?.start { workoutCursor = last }
            pageWorkoutIDs = page.map(\.id)
            hasMoreWorkouts = page.count >= Self.workoutPageSize && advanced
            error = nil
        } catch let failure as SyncFailure {
            error = UserFacingText.syncFailure(failure)
        } catch {
            self.error = "更早的健康记录读取失败，请稍后重试。"
        }
    }
    /// Reads the whole visible history page by page, then uploads every eligible
    /// record the server does not have yet (or rejected), oldest last.
    func backfillUnsyncedWorkouts() async {
        guard !loadingWorkouts, !loadingMoreWorkouts, !workoutBusy, let coordinator else { return }
        loadingMoreWorkouts = true
        do {
            while hasMoreWorkouts {
                let page = try await coordinator.workoutPage(before: workoutCursor, limit: Self.workoutPageSize)
                let loaded = Set(workouts.map(\.id))
                workouts.append(contentsOf: page.filter { !loaded.contains($0.id) })
                guard let last = page.last?.start, last != workoutCursor, page.count >= Self.workoutPageSize else {
                    hasMoreWorkouts = false
                    break
                }
                workoutCursor = last
            }
            error = nil
        } catch let failure as SyncFailure {
            loadingMoreWorkouts = false
            error = UserFacingText.syncFailure(failure); return
        } catch {
            loadingMoreWorkouts = false
            self.error = "未能读取全部历史记录。"; return
        }
        loadingMoreWorkouts = false
        await refreshRemoteStatuses(workouts.filter(\.isEligible).map(\.id))
        // A content rejection would only come back as the same 409; a server
        // processing failure is queued again for the same bytes.
        let ids = workouts.filter { workout in
            workout.isEligible && workoutResults[workout.id]?.state != .succeeded
                && (remoteRejected[workout.id] == nil || WorkoutRemoteStatus.retryableRejection(remoteRejected[workout.id]))
        }.map(\.id)
        guard !ids.isEmpty else { status = "所有符合条件的记录都已同步"; return }
        syncWorkouts(ids)
    }
    func syncWorkouts(_ ids: [String]) {
        guard canStartWorkoutSync else { return }
        let eligible = Set(workouts.filter(\.isEligible).map(\.id))
        var seen = Set<String>(), ordered: [String] = []
        for id in ids where eligible.contains(id) && seen.insert(id).inserted { ordered.append(id) }
        guard !ordered.isEmpty else { return }
        startBatch(ordered)
    }
    private func startBatch(_ ordered: [String]) {
        // The token only lets a stale round ignore progress that is not its own.
        let owner = UUID()
        // Reserve the selection before the round starts, so even a page closed
        // right away gets final results. Daily delivery keeps running on its
        // own lane and its continuation timer is left alone.
        workoutUploadOwner = owner
        batch = WorkoutBatch(ids: ordered, startedAt: Date())
        for id in ordered { workoutResults[id] = WorkoutUploadResult(state: .pending) }
        workoutScheduler.startManual { await self.runWorkoutBatch(ordered, owner: owner) }
    }
    func cancelWorkoutSync() {
        guard workoutUploadOwner != nil else { return }
        workoutScheduler.cancel()
        if let batch { finishBatch(batch.ids, interrupted: true) }
        currentWorkoutID = nil
        workoutUploadOwner = nil
    }
    /// Cached negotiation, then bounded file builds and background uploads.
    /// A per-record failure does not stop the batch. Any selected
    /// record without a final outcome after cancellation counts as failed.
    private func runWorkoutBatch(_ ids: [String], owner: UUID) async {
        let round = batch ?? WorkoutBatch(ids: ids, startedAt: Date())
        defer {
            if workoutUploadOwner == owner { workoutUploadOwner = nil }
            endBackgroundUploadTask()
        }
        error = nil; currentWorkoutID = nil
        var interrupted = false
        do {
            try Task.checkCancellation()
            // A prepared session install resets per-round UI state, so it must
            // happen before this round's results are initialized.
            try await resumePreparedSession()
            guard !Task.isCancelled else { throw CancellationError() }
            if batch == nil { batch = round }
            for id in ids { workoutResults[id] = WorkoutUploadResult(state: .pending) }
            UIApplication.shared.isIdleTimerDisabled = true
            defer {
                currentWorkoutID = nil
                UIApplication.shared.isIdleTimerDisabled = false
            }
            guard let coordinator, let transfers else {
                markBatchFailed(ids, code: "sync_unavailable", reason: "同步尚未准备完成。")
                finishBatch(ids, interrupted: false)
                return
            }
            guard let secret = try? ClientConfiguration.load() else {
                markBatchFailed(ids, code: "configure_development_api_first",
                                reason: UserFacingText.error("configure_development_api_first"))
                finishBatch(ids, interrupted: false)
                return
            }
            let total = ids.count
            status = total > 1 ? "正在上传 0/\(total)" : "正在上传跑步记录"
            let upload = { (coordinator: SyncCoordinator, secret: ClientConfiguration.Secret, transfers: BackgroundTransfers) in
                _ = try await coordinator.uploadWorkouts(ids, secret: secret, transfers: transfers,
                    started: { [weak self] id in
                        guard let self, self.workoutUploadOwner == owner else { return }
                        self.markUploading(id)
                    },
                    progress: { [weak self] outcome in
                        guard let self, self.workoutUploadOwner == owner else { return }
                        self.applyUploadOutcome(outcome)
                    })
            }
            do { try await upload(coordinator, secret, transfers) }
            catch where Self.isIdentityChange(error) {
                try await resumePreparedSession()
                guard let coordinator = self.coordinator, let transfers = self.transfers,
                      let secret = try ClientConfiguration.load() else { throw error }
                if batch == nil { batch = round }
                for id in ids { workoutResults[id] = WorkoutUploadResult(state: .pending) }
                try await upload(coordinator, secret, transfers)
            }
        } catch is CancellationError {
            interrupted = true
        } catch {
            let code = Self.uploadCode(error)
            markBatchFailed(ids, code: code, reason: UserFacingText.error(code))
        }
        if batch == nil { batch = round }
        finishBatch(ids, interrupted: interrupted || Task.isCancelled)
        scheduleStatusChecks(ids.filter { workoutResults[$0]?.state == .succeeded })
        if let store { apply(await store.snapshot()) }
    }
    private func markUploading(_ id: String) {
        currentWorkoutID = id
        workoutResults[id] = WorkoutUploadResult(state: .uploading)
        if let batch {
            let done = batch.ids.filter { workoutResults[$0]?.isFinished == true }.count
            status = "正在上传 \(min(done + 1, batch.ids.count))/\(batch.ids.count)"
        }
    }
    private func applyUploadOutcome(_ outcome: WorkoutUploadOutcome) {
        if currentWorkoutID == outcome.workoutID {
            currentWorkoutID = batch?.ids.first { $0 != outcome.workoutID && workoutResults[$0]?.state == .uploading }
        }
        if outcome.succeeded {
            workoutResults[outcome.workoutID] = WorkoutUploadResult(state: .succeeded, acceptedAt: outcome.acceptedAt)
            if acceptedWorkouts[outcome.workoutID] != nil { recordRepeatedWorkout(outcome.workoutID) }
            recordUpload(at: outcome.acceptedAt ?? Date())
            recordAcceptedWorkout(outcome.workoutID, at: outcome.acceptedAt ?? Date())
        } else if remoteImported.contains(outcome.workoutID), outcome.errorCode != "workout_deleted" {
            // The run is already on the server; only this later copy failed
            // (for example the same refused bytes answered with 409 again).
            // A deletion means the server no longer holds it, so that stays a
            // failure.
            let code = outcome.errorCode ?? "sync_failed"
            workoutResults[outcome.workoutID] = WorkoutUploadResult(state: .succeeded,
                acceptedAt: acceptedWorkouts[outcome.workoutID], errorCode: code,
                reason: UserFacingText.supplementRejected(code))
        } else {
            let code = outcome.errorCode ?? "sync_failed"
            workoutResults[outcome.workoutID] = WorkoutUploadResult(state: .failed, errorCode: code,
                                                                   reason: UserFacingText.error(code))
        }
    }
    /// Persists the newest server acceptance so the home badge still reads
    /// "已上传" after a relaunch. Never moves backwards: a replay of an older
    /// receipt keeps the later time.
    private func recordUpload(at date: Date) {
        if let current = lastUploadAt, current >= date { return }
        lastUploadAt = date
        UserDefaults.standard.set(date, forKey: activeSessionID.map(Self.sessionUploadKey) ?? Self.lastUploadKey)
    }
    private static func sessionUploadKey(_ sessionID: String) -> String { lastUploadKey + "." + sessionID }
    /// Persisted so a relaunch inside the second-copy window does not read
    /// HealthKit and send the copy again. Entries past the policy's look-back
    /// can never be due again and are dropped.
    private func recordRepeatedWorkout(_ id: String) {
        let now = Date()
        repeatedWorkouts[id] = now
        repeatedWorkouts = repeatedWorkouts.filter { now.timeIntervalSince($0.value) <= autoPolicy.lookBack }
        Self.persistDates(repeatedWorkouts, to: repeatedWorkoutsFile)
    }
    private func recordAcceptedWorkout(_ id: String, at date: Date) {
        acceptedWorkouts[id] = date
        remoteRejected[id] = nil
        // Best effort: losing this file only makes old rows read "未上传" again.
        persistAcceptedWorkouts()
    }
    private static func readAcceptedWorkouts(_ file: URL?) -> [String: Date] {
        guard let file, let data = try? Data(contentsOf: file) else { return [:] }
        let decoder = JSONDecoder()
        decoder.dateDecodingStrategy = .iso8601
        return (try? decoder.decode([String: Date].self, from: data)) ?? [:]
    }
    // MARK: Server status and automatic sync

    /// Server-side parse failures by Workout, refreshed from the batch status
    /// endpoint. Automatic sync never resends these by itself.
    private var remoteRejected: [String: String] = [:]
    /// Workouts whose facts the server holds, whatever happened to their
    /// latest snapshot. A failed later copy of one of these stays "已上传".
    private var remoteImported: Set<String> = []
    private var autoSyncRunning = false
    private var lastAutoSyncAt: Date?
    private var workoutObserverInstalled = false
    private let autoPolicy = WorkoutAutoSyncPolicy()
    /// One-shot timer for a run that is still settling or waiting for its
    /// second copy; without it the next look would be the 15-minute scan.
    private var workoutRecheck: Task<Void, Never>?
    /// Workouts sent again after an earlier acceptance. The server replays the
    /// original receipt (and its time) for identical bytes, so the acceptance
    /// time alone cannot tell that the second copy has already gone out.
    private var repeatedWorkouts: [String: Date] = [:]

    /// Folds one batch of server answers into the local picture. The server is
    /// authoritative: a record it does not know is not "uploaded", whatever the
    /// local file says, and a record it rejected is shown as retryable. The
    /// answer is read for the whole Workout: when only a later copy of an
    /// uploaded run was rejected, the run stays "已上传" with a note and is not
    /// put back on the upload list.
    func applyRemoteStatuses(_ remote: [String: WorkoutRemoteStatus]) {
        var changed = false
        for (id, status) in remote {
            let settled = workoutResults[id]?.state != .uploading && workoutResults[id]?.state != .pending
            if status.imported { remoteImported.insert(id) } else { remoteImported.remove(id) }
            switch status.verdict {
            case .uploaded:
                remoteRejected[id] = nil
                let at = status.acceptedAt ?? acceptedWorkouts[id] ?? Date()
                if acceptedWorkouts[id] != at { acceptedWorkouts[id] = at; changed = true }
                if settled { workoutResults[id] = WorkoutUploadResult(state: .succeeded, acceptedAt: at) }
            case .uploadedSupplementRejected(let code):
                // Kept out of automatic sync like any rejection, but the run
                // itself counts as uploaded.
                remoteRejected[id] = code
                let at = status.acceptedAt ?? acceptedWorkouts[id] ?? Date()
                if acceptedWorkouts[id] != at { acceptedWorkouts[id] = at; changed = true }
                if settled {
                    workoutResults[id] = WorkoutUploadResult(state: .succeeded, acceptedAt: at, errorCode: code,
                                                            reason: UserFacingText.supplementRejected(code))
                }
            case .rejected(let code):
                remoteRejected[id] = code
                if acceptedWorkouts.removeValue(forKey: id) != nil { changed = true }
                if settled {
                    workoutResults[id] = WorkoutUploadResult(state: .failed, errorCode: code,
                                                            reason: UserFacingText.error(code))
                }
            case .notFound:
                remoteRejected[id] = nil
                if acceptedWorkouts.removeValue(forKey: id) != nil { changed = true }
                if workoutResults[id]?.state == .succeeded { workoutResults[id] = nil }
            case .deleted:
                break
            }
        }
        if changed { persistAcceptedWorkouts() }
    }
    /// One request for the whole visible list; failures are silent because the
    /// local cache is still a fair guess.
    func refreshRemoteStatuses(_ ids: [String]) async {
        guard !ids.isEmpty, let coordinator, let transfers, let secret = try? ClientConfiguration.load() else { return }
        do { applyRemoteStatuses(try await coordinator.workoutStatuses(ids, secret: secret, transfers: transfers)) }
        catch { await followIdentityChange(error) }
    }
    /// The server parses an upload after it answers, so a rejection only shows
    /// up a little later. Look again twice to surface it.
    private func scheduleStatusChecks(_ ids: [String]) {
        guard !ids.isEmpty else { return }
        Task { [weak self] in
            for delay in [20, 90] {
                try? await Task.sleep(for: .seconds(delay))
                await self?.refreshRemoteStatuses(ids)
            }
        }
    }
    /// Sends the newest unsent Workouts without a tap: on launch, on return to
    /// the foreground and when HealthKit reports a new Workout. Old history is
    /// left to the manual backfill.
    ///
    /// `scheduled` marks the model's own timed re-check, which is exempt from
    /// the one-minute throttle that absorbs bursts of observer callbacks.
    func autoSyncWorkouts(fromBackground: Bool = false, scheduled: Bool = false) async {
        guard !autoSyncRunning, canStartWorkoutSync, let coordinator, let transfers,
              UserDefaults.standard.bool(forKey: "healthAuthorizationRequested"),
              let secret = try? ClientConfiguration.load() else { return }
        if !scheduled, let last = lastAutoSyncAt, Date().timeIntervalSince(last) < 60 { return }
        lastAutoSyncAt = Date()
        autoSyncRunning = true; defer { autoSyncRunning = false }
        if fromBackground { beginBackgroundUploadTask() }
        do {
            let page = try await coordinator.workoutPage(before: nil, limit: 30)
            let eligible = page.filter(\.isEligible)
            guard !eligible.isEmpty else { endBackgroundIfIdle(); return }
            let remote = try await coordinator.workoutStatuses(eligible.map(\.id), secret: secret, transfers: transfers)
            applyRemoteStatuses(remote)
            // A background wake cannot wait: it sends what HealthKit holds now
            // and leaves late data to the second copy.
            var policy = autoPolicy
            if fromBackground { policy.settle = 0 }
            let candidates = eligible.filter { repeatedWorkouts[$0.id] == nil }
                .map { WorkoutAutoSyncPolicy.Candidate(id: $0.id, end: $0.end) }
            let rejected = Set(remoteRejected.keys), now = Date()
            var due = policy.due(candidates: candidates, accepted: acceptedWorkouts, rejected: rejected, now: now)
            // The system only grants a short window to a background wake.
            if fromBackground { due = Array(due.prefix(2)) }
            // Everything in `due` is accepted (or failed) by the time the timer
            // could matter, so the next look is for what is not due yet.
            var expected = acceptedWorkouts
            for id in due { expected[id] = now }
            scheduleWorkoutRecheck(policy.nextCheck(candidates: candidates, accepted: expected, rejected: rejected, now: now))
            guard !due.isEmpty, canStartWorkoutSync else { endBackgroundIfIdle(); return }
            startBatch(due)
        } catch {
            endBackgroundIfIdle()
            await followIdentityChange(error)
        }
    }
    /// A request outside the daily round found the server's identity changed
    /// (the session is now parked as recovery-required). Follow it right away
    /// instead of waiting for the next daily scan. `install` bumps
    /// `connectionRevision`, which rebuilds the product model on the new
    /// dataset; a fresh scan then sends what the old session left.
    @discardableResult private func followIdentityChange(_ error: any Error) async -> Bool {
        guard Self.isIdentityChange(error) else { return false }
        let before = activeSessionID
        do { try await resumePreparedSession() }
        catch { SyncDiagnostics.record(stage: "follow", error: error); return false }
        guard store != nil, let after = activeSessionID, after != before else { return false }
        lastAutoSyncAt = nil
        scanHealthChanges()
        return true
    }
    /// The product lane read a handshake whose dataset differs from its local
    /// journal. Check it against the active session: an identity change parks
    /// the session, and following it rebuilds the product model. Returns
    /// whether the session moved to the server's current identity.
    func checkServerIdentity(_ hello: JSON) async -> Bool {
        guard let sessions, let activeID = activeSessionID else { return false }
        do { try await sessions.validateActiveHandshake(activeID, handshake: hello); return false }
        catch { return await followIdentityChange(error) }
    }
    /// Looks again when the next run has settled or its second copy is due.
    /// The timer only lives while the app runs; a later launch, foreground
    /// return or observer wake covers the rest.
    private func scheduleWorkoutRecheck(_ date: Date?) {
        workoutRecheck?.cancel()
        guard let date else { workoutRecheck = nil; return }
        workoutRecheck = Task { [weak self] in
            do { try await Task.sleep(for: .seconds(max(1, date.timeIntervalSinceNow) + 1)) }
            catch { return }
            await self?.workoutScheduler.waitForCompletion()
            await self?.autoSyncWorkouts(scheduled: true)
        }
    }
    private func endBackgroundIfIdle() {
        if workoutUploadOwner == nil, UIApplication.shared.applicationState != .active { endBackgroundUploadTask() }
    }
    /// HKObserverQuery registrations do not survive a relaunch, so they are
    /// re-created whenever read access has been requested.
    private func installObservers() async {
        guard let coordinator, UserDefaults.standard.bool(forKey: "healthAuthorizationRequested") else { return }
        // The observer's completion waits for the watch pass, so its
        // background time covers the reconcile, not only the scan's start.
        try? await coordinator.observeDaily { [weak self] in
            await self?.dailyWake()
            await self?.watchSchedule.request(.dailyWake)
        }
        guard !workoutObserverInstalled else { return }
        do {
            try await coordinator.observeWorkouts { [weak self] in
                // A run just synced from the watch: take today's workout off
                // the watch before the upload, without waiting for the server.
                await self?.watchSchedule.request(.workoutSynced)
                await self?.autoSyncWorkouts(fromBackground: UIApplication.shared.applicationState != .active)
            }
            workoutObserverInstalled = true
        } catch { workoutObserverInstalled = false }
    }
    private func persistAcceptedWorkouts() { Self.persistDates(acceptedWorkouts, to: acceptedWorkoutsFile) }
    private static func persistDates(_ dates: [String: Date], to file: URL?) {
        guard let file else { return }
        let encoder = JSONEncoder()
        encoder.dateEncodingStrategy = .iso8601
        encoder.outputFormatting = [.sortedKeys]
        if let data = try? encoder.encode(dates) { try? OutboxStore.write(data, to: file) }
    }
    private func beginBackgroundUploadTask() {
        guard backgroundUploadTask == .invalid else { return }
        backgroundUploadTask = UIApplication.shared.beginBackgroundTask(withName: "rai.workout-upload") { [weak self] in
            // Time is up: stop cleanly. Unfinished records are marked interrupted
            // and can be sent again from the list.
            MainActor.assumeIsolated {
                self?.cancelWorkoutSync()
                self?.endBackgroundUploadTask()
            }
        }
    }
    private func endBackgroundUploadTask() {
        guard backgroundUploadTask != .invalid else { return }
        UIApplication.shared.endBackgroundTask(backgroundUploadTask)
        backgroundUploadTask = .invalid
    }
    private func markBatchFailed(_ ids: [String], code: String, reason: String) {
        for id in ids where workoutResults[id]?.isFinished != true {
            workoutResults[id] = WorkoutUploadResult(state: .failed, errorCode: code, reason: reason)
        }
    }
    /// Counts the whole selection. Records never started because the round was
    /// interrupted are failures with the fixed interruption reason.
    private func finishBatch(_ ids: [String], interrupted: Bool) {
        markBatchFailed(ids, code: "interrupted", reason: "本次上传已中断")
        let succeeded = ids.filter { workoutResults[$0]?.state == .succeeded }.count
        let failed = ids.count - succeeded
        batch?.finishedAt = Date()
        status = functionalStatus(succeeded: succeeded, failed: failed, interrupted: interrupted)
        selected = Set(ids.filter { workoutResults[$0]?.state != .succeeded })
        error = failed > 0 ? "本次上传成功 \(succeeded) 条，失败 \(failed) 条；失败记录已保持选中，可再次点击同步。" : nil
    }
    private func functionalStatus(succeeded: Int, failed: Int, interrupted: Bool) -> String {
        let summary = "上传成功 \(succeeded) 条，上传失败 \(failed) 条"
        return interrupted ? "本次上传已中断；" + summary : summary
    }
    private static func uploadCode(_ error: any Error) -> String {
        if let failure = error as? SyncFailure {
            switch failure {
            case .invalid(let code), .localState(let code): return UserFacingText.stableCode(code)
            case .receiptMismatch: return "receipt_mismatch"
            }
        }
        if let failure = error as? UploadError { return UserFacingText.stableCode(failure.code) }
        return "sync_failed"
    }
    func apply(_ snapshot: LocalState) {
        // Workout files/receipts have their own journal; this badge counts the
        // daily pages in the Outbox.
        pendingChanges = (snapshot.daily ?? [:]).values.filter { $0.pending != nil }.count
        dailyProgress = Self.dailyProgress(snapshot)
    }
    static func dailyProgress(_ snapshot: LocalState) -> [String] {
        let names = [DailyHealth.hrv: "心率变异性", DailyHealth.rhr: "静息心率", DailyHealth.sleep: "睡眠", DailyHealth.historyKey(DailyHealth.rhr): "更早的静息心率"]
        let time = Date.FormatStyle(date: .omitted, time: .shortened)
        return DailyHealth.flowKeys.compactMap { type in
            guard let flow = snapshot.daily?[type], let name = names[type] else { return nil }
            let last = flow.lastSync.map { "，最近一页 " + $0.formatted(time) } ?? ""
            if flow.pending == nil && !flow.hasMore && flow.bootstrapComplete && flow.error == nil { return name + "：已同步" + last }
            var line = name + "：" + (flow.bootstrapComplete ? "等待交付" : "历史补传中") + last
            if let code = flow.error {
                line += DailyHealth.isTransient(code) ? "（稍后自动继续）" : "（" + UserFacingText.error(code) + "）"
            }
            return line
        }
    }
    /// Background wakes (HealthKit observers) get a short round; the
    /// foreground keeps going longer. Pages left over resume at nextAttempt.
    private var dailyRoundBudget: TimeInterval { UIApplication.shared.applicationState == .active ? 60 : 20 }
    /// Foreground discovery timer. It never starts an upload.
    var recoveryWake: Task<Void, Never>?
    func syncDailyNow() {
        #if DEBUG
        if DailyDeviceDiagnostics.enabled, !dailyRDIsolated { status = "请先完成独立验收会话连接"; return }
        #endif
        guard canStartDailySync else { return }
        syncScheduler.startManual {
            do { try await self.resumePreparedSession() }
            catch { SyncDiagnostics.record(stage: "daily_resume", error: error, detail: await Self.sessionDetail(self.sessions)) }
            guard let coordinator = self.coordinator, let store = self.store, let transfers = self.transfers else {
                self.error = "尚未连接服务器：请在「服务器与健康授权」查看连接状态。"
                SyncDiagnostics.record(stage: "daily", code: "no_coordinator", detail: await Self.sessionDetail(self.sessions))
                return
            }
            do {
                guard UserDefaults.standard.bool(forKey: "healthAuthorizationRequested"), let secret = try ClientConfiguration.load() else { self.error = "请先配置同步并请求健康数据读取权限。"; return }
                self.error = nil
                try await store.markDailyWake()
                try await coordinator.discoverDaily()
                try await coordinator.syncDaily(secret: secret, transfers: transfers)
                self.apply(await store.snapshot())
                self.status = self.pendingChanges > 0 ? "日常健康记录仍待交付；请稍后再次点击同步" : "日常健康同步完成"
                if self.pendingChanges > 0 { self.error = "日常健康同步尚未完成；可稍后再次点击同步。" }
            } catch is CancellationError { self.status = "已暂停；同步位置已保留" }
            catch where Self.isIdentityChange(error) {
                SyncDiagnostics.record(stage: "daily", error: error)
                self.error = await self.followIdentityChange(error)
                    ? "服务器数据已更换，已自动重新连接；请再次点击同步。"
                    : "服务器数据已更换，暂未能重新连接；请稍后再次点击同步。"
            }
            catch {
                SyncDiagnostics.record(stage: "daily", error: error)
                self.error = "日常健康同步尚未完成；请稍后再次点击同步。"
            }
            self.apply(await store.snapshot())
        }
    }
    /// Launch, foreground return and HealthKit observer callbacks scan local
    /// changes and then deliver pending daily health (HRV, resting HR, sleep),
    /// so recovery and readiness stay current without a manual sync.
    func scanHealthChanges(newWake: Bool = false) {
        #if DEBUG
        if DailyDeviceDiagnostics.enabled {
            // Same scheduler and Daily state machine, scoped to the verified
            // test identity. Acceptance must not discover unrelated Workouts.
            guard dailyRDIsolated, !busy else { return }
            syncScheduler.startAutomatic {
                guard let coordinator = self.coordinator, let store = self.store else { return }
                do {
                    if newWake { try await store.markDailyWake() }
                    try await DailyDeviceDiagnostics.shared.event("foreground_daily_opportunity", fields: ["newWake": .bool(newWake)])
                    try await coordinator.discoverDaily()
                } catch is CancellationError { return }
                catch { self.error = "日常健康变化扫描尚未完成；同步位置已保留。" }
                self.apply(await store.snapshot())
                try? await DailyDeviceDiagnostics.shared.snapshot("foreground_opportunity_completed", store: store)
            }
            return
        }
        #endif
        guard !operationBusy else { return }
        syncScheduler.startAutomatic {
            if newWake, let store = self.store { try? await store.markDailyWake() }
            await self.performForegroundScan()
        }
    }
    private func performForegroundScan() async {
        guard !Task.isCancelled else { return }
        do { try await resumePreparedSession() }
        catch {
            SyncDiagnostics.record(stage: "resume", error: error, detail: await Self.sessionDetail(sessions))
            dailyError("准备中的会话尚未通过握手；现有会话已保留。")
            return
        }
        guard let coordinator, let store else {
            SyncDiagnostics.record(stage: "scan", code: "no_coordinator", detail: await Self.sessionDetail(sessions))
            return
        }
        await reconcileWorkoutTransfers()
        dailyError(nil)
        apply(await store.snapshot())
        guard UserDefaults.standard.bool(forKey: "healthAuthorizationRequested") else { dailyStatus("尚未请求健康数据读取权限"); return }
        // New runs go out on the Workout lane right away, in parallel with the
        // daily scan below; a long daily backfill round does not hold them back.
        Task { [weak self] in
            await self?.installObservers()
            await self?.autoSyncWorkouts(fromBackground: UIApplication.shared.applicationState != .active)
        }
        var delivered = false
        do {
            dailyStatus("扫描健康变化")
            try await coordinator.discoverDaily()
            let scanned = await store.snapshot()
            apply(scanned)
            dailyStatus("健康变化已记录")
            let vo2Pending = scanned.vo2?.pending != nil
            if DailyHealth.hasDeliveryWork(scanned) || vo2Pending, let transfers, let secret = try ClientConfiguration.load() {
                delivered = true
                dailyStatus("同步日常健康")
                try await coordinator.syncDaily(secret: secret, transfers: transfers, budget: dailyRoundBudget)
                let synced = await store.snapshot()
                apply(synced)
                dailyStatus(DailyHealth.hasDeliveryWork(synced) ? "日常健康补传中，稍后自动继续" : "日常健康已同步")
            }
        } catch is CancellationError { dailyStatus("已暂停；同步位置已保留") }
        catch where Self.isIdentityChange(error) {
            // Only a session that actually moved counts: following can fail
            // without throwing (activatePreparedSession records and returns).
            // The followed session starts its own scan; otherwise this one
            // still schedules the next look below.
            if await followIdentityChange(error) {
                dailyStatus("服务器数据已更换，已自动重新连接"); return
            }
            dailyError("日常健康同步尚未完成；稍后自动重试。")
        }
        catch { dailyError("日常健康同步尚未完成；稍后自动重试。") }
        if !Task.isCancelled { scheduleDiscoveryScan(await store.snapshot(), idle: !delivered) }
    }
    /// The status line and error text are shared with the Workout lane. While a
    /// Workout batch is running they belong to it, so a daily scan finishing in
    /// the middle does not replace "正在上传 2/5" or clear its failure summary.
    private func dailyStatus(_ text: String) { if workoutUploadOwner == nil { status = text } }
    private func dailyError(_ text: String?) { if workoutUploadOwner == nil { error = text } }
    /// A HealthKit observer wake for HRV, resting HR or sleep: record it and
    /// run the same scan-and-deliver round as a foreground return.
    func dailyWake() {
        guard store != nil else { return }
        scanHealthChanges(newWake: true)
        // The observer then reconciles the watch with the new day's plan
        // (morning sleep/HRV wake), even if the App is never opened.
    }
    /// The next foreground scan: the earliest daily/VO2 opportunity (a pending
    /// page's nextAttempt, i.e. the server's Retry-After, or a due discovery),
    /// else the 15-minute scan. Rate limits never push a page to 15 minutes;
    /// only non-transient errors wait for the regular scan. No Workout is timed.
    ///
    /// `idle` marks a scan that started no delivery round. It has just run
    /// every due discovery, so a fast rescan could only repeat it: such a scan
    /// never schedules the next one sooner than `idleRescanFloor`.
    private static let idleRescanFloor: TimeInterval = 30
    private func scheduleDiscoveryScan(_ snapshot: LocalState, idle: Bool = false) {
        recoveryWake?.cancel()
        guard UserDefaults.standard.bool(forKey: "healthAuthorizationRequested") else { return }
        let now = Date()
        var dates = [now.addingTimeInterval(900)]
        for flow in (snapshot.daily ?? [:]).values {
            if let next = flow.nextOpportunity(now: now, wakeGeneration: snapshot.dailyWakeGeneration ?? 0) { dates.append(next) }
        }
        if let next = snapshot.vo2?.nextOpportunity(now: now, wakeGeneration: snapshot.vo2WakeGeneration ?? 0) { dates.append(next) }
        guard var earliest = dates.min() else { return }
        if idle { earliest = max(earliest, now.addingTimeInterval(Self.idleRescanFloor)) }
        let date = max(earliest, now.addingTimeInterval(1)).addingTimeInterval(Double.random(in: 0...0.5))
        recoveryWake = Task { [weak self] in
            do { try await Task.sleep(for: .seconds(max(1, date.timeIntervalSinceNow))) }
            catch { return }
            self?.scanHealthChanges()
        }
    }
    func suspendForegroundWork() {
        task?.cancel(); recoveryWake?.cancel(); workoutRecheck?.cancel()
        // A Workout upload in flight is not cancelled by leaving the app: ask
        // iOS for background time and let the current batch keep going.
        if workoutUploadOwner != nil { beginBackgroundUploadTask() }
        syncScheduler.cancel()
    }
}

@MainActor
final class AppDelegate: NSObject, UIApplicationDelegate {
    func application(_ application: UIApplication, handleEventsForBackgroundURLSession identifier: String, completionHandler: @escaping () -> Void) {
        Task { @MainActor in
            guard let transfers = await SyncModel.shared.backgroundTransfers(identifier: identifier) else { completionHandler(); return }
            transfers.handleEvents {
                Task { @MainActor in
                    await SyncModel.shared.reconcileWorkoutTransfers(identifier: identifier)
                    completionHandler()
                }
            }
        }
    }
}

@main
struct RAIApp: App {
    @UIApplicationDelegateAdaptor(AppDelegate.self) var delegate
    @State private var model = SyncModel.shared
    @Environment(\.scenePhase) private var phase
    init() {
        RAIAppAppearance.configure()
    }
    var body: some Scene {
        WindowGroup {
            RootContent(model: model)
                .environment(\.locale, Locale(identifier: "zh-Hans-CN"))
                .preferredColorScheme(.light)
                .onOpenURL { model.receiveConnectLink($0) }
                .alert("连接到这台服务器？", isPresented: Binding(
                    get: { model.pendingConnection != nil }, set: { if !$0 { model.pendingConnection = nil } })) {
                    Button("连接") { Task { await model.confirmPendingConnection() } }
                    Button("取消", role: .cancel) { model.pendingConnection = nil }
                } message: {
                    Text("你的跑步与健康数据会上传到 \(model.pendingConnection?.host ?? "")。只连接你自己部署的服务器。")
                }
                .alert("服务器连接", isPresented: Binding(
                    get: { model.connectionNotice != nil }, set: { if !$0 { model.connectionNotice = nil } })) {
                    Button("好") { model.connectionNotice = nil }
                } message: { Text(model.connectionNotice ?? "") }
                .tint(RAIColors.graphite)
                .symbolRenderingMode(.monochrome)
                .task {
                    if await model.runDebugAcceptanceIfRequested() { return }
                    model.scanHealthChanges(newWake: true)
                }
                .onChange(of: phase) { _, phase in
                    if phase == .active {
                        model.sceneBecameActive()
                        Task { await model.watchSchedule.request(.foreground) }
                    } else if phase == .background { model.sceneEnteredBackground() }
                }
                // Midnight while the App is open: yesterday's workout leaves
                // the watch and today's goes on, from the cached plan if offline.
                .onReceive(NotificationCenter.default.publisher(for: .NSCalendarDayChanged)) { _ in
                    Task { @MainActor in await model.watchSchedule.request(.dayChanged) }
                }
        }
    }
}

struct SyncView: View {
    @Bindable var model: SyncModel
    @Environment(\.dynamicTypeSize) private var typeSize
    @State private var apiURL = ""
    @State private var token = ""
    @State private var importingRecovery = false
    @State private var configurationStatus: String?
    @State private var manualExpanded = false
    @AppStorage("developerOptions") private var developerOptions = false
    @AppStorage("healthAuthorizationRequested") private var healthAuthorizationRequested = false
    private var serverHost: String? { model.activeServerHost }
    var body: some View {
        ScrollView {
            VStack(alignment: .leading, spacing: RAISpacing.cardGap) {
                serverCard
                authorizationCard
                dailyHealthCard
                NavigationLink {
                    WorkoutSyncView(model: model)
                } label: {
                    RAIRowLabel(
                        title: "跑步记录同步",
                        icon: "figure.run",
                        detail: "新的跑步会自动上传；更早的历史记录可在里面补传。",
                        level: .standard
                    )
                }.buttonStyle(RAIPressStyle())
                if let error = model.error {
                    RAINotice(text: error)
                }
                #if DEBUG
                if developerOptions {
                    SyncDiagnosticsCard()
                } else {
                    SyncIssueLine()
                }
                developerCard
                #else
                SyncIssueLine()
                #endif
            }.raiPagePadding()
        }
        .scrollDismissesKeyboard(.interactively)
        .raiKeyboardDoneToolbar()
        .tint(RAIColors.graphite)
        #if DEBUG
        .fileImporter(isPresented: $importingRecovery, allowedContentTypes: [.json]) { result in
            Task {
                do {
                    let url = try result.get()
                    let access = url.startAccessingSecurityScopedResource()
                    defer { if access { url.stopAccessingSecurityScopedResource() } }
                    try await model.importRecoverySession(Data(contentsOf: url))
                    model.error = nil
                } catch { model.error = "恢复会话未激活：请保留凭证包并检查身份与连接。" }
            }
        }
        #endif
        .navigationTitle("服务器与健康授权")
        .navigationBarTitleDisplayMode(.inline)
        .raiScreen(.forest)
    }
    private var serverCard: some View {
        let headerLayout = typeSize.isAccessibilitySize
            ? AnyLayout(VStackLayout(alignment: .leading, spacing: 6))
            : AnyLayout(HStackLayout(alignment: .center, spacing: 8))
        return VStack(alignment: .leading, spacing: 12) {
            headerLayout {
                CardHeading(title: "服务器", icon: "server.rack")
                if !typeSize.isAccessibilitySize { Spacer(minLength: 8) }
                RAITag(
                    text: serverHost != nil ? "已连接" : "未连接",
                    tone: serverHost != nil ? .neutral : .emphasis,
                    icon: serverHost != nil ? "checkmark" : "wifi.slash"
                )
            }
            if let serverHost {
                RAIFactRow(title: "地址", value: serverHost)
            } else {
                Label("尚未连接服务器", systemImage: "wifi.slash")
                    .font(.subheadline)
                    .foregroundStyle(RAIColors.secondary)
            }
            Divider().overlay(RAIColors.divider)
            Button("粘贴连接地址") { pasteLink() }
                .buttonStyle(RAISecondaryButtonStyle())
                .disabled(model.busy)
            DisclosureGroup("手动填写", isExpanded: $manualExpanded) {
                VStack(alignment: .leading, spacing: 10) {
                    TextField("服务器地址（https://域名 或 带 ?token=…）", text: $apiURL)
                        .textInputAutocapitalization(.never).autocorrectionDisabled().keyboardType(.URL)
                        .textFieldStyle(.plain)
                        .font(.subheadline)
                        .foregroundStyle(RAIColors.primary)
                        .padding(.horizontal, 12).padding(.vertical, 10)
                        .raiInnerSurface(radius: RAIRadius.control)
                    SecureField("访问令牌（地址已带 token 时可留空）", text: $token)
                        .textInputAutocapitalization(.never).autocorrectionDisabled()
                        .textFieldStyle(.plain)
                        .font(.subheadline)
                        .foregroundStyle(RAIColors.primary)
                        .padding(.horizontal, 12).padding(.vertical, 10)
                        .raiInnerSurface(radius: RAIRadius.control)
                    RAIPrimaryButton(title: "连接", icon: "link") { connect() }
                        .disabled(model.busy || apiURL.trimmingCharacters(in: .whitespacesAndNewlines).isEmpty)
                }.padding(.top, 8)
            }
            .font(RAITypography.rowTitle)
            .tint(RAIColors.graphite)
            if let configurationStatus {
                Text(configurationStatus)
                    .font(.footnote)
                    .foregroundStyle(RAIColors.graphite)
                    .fixedSize(horizontal: false, vertical: true)
            }
            Text("支持直接粘贴 https://域名?token=… 或 rai:// 链接，也可以分别填写服务器地址与访问令牌。")
                .font(.caption)
                .foregroundStyle(RAIColors.secondary)
                .fixedSize(horizontal: false, vertical: true)
        }
        .padding(RAISpacing.cardPadding)
        .frame(maxWidth: .infinity, alignment: .leading)
        .raiGlass(.prominent)
        .onAppear { if serverHost == nil { manualExpanded = true } }
    }
    private var authorizationCard: some View {
        VStack(alignment: .leading, spacing: 12) {
            CardHeading(title: "健康数据授权", icon: "heart.text.square")
            RAIFactRow(title: "读取权限", value: healthAuthorizationRequested ? "已请求" : "未请求")
            Button("请求读取权限") { model.authorize() }
                .buttonStyle(RAISecondaryButtonStyle())
                .disabled(model.busy || model.activeSessionID == nil)
            Text("RAI 只读取跑步、心率、睡眠等数据。系统不会告诉 App 你具体允许了哪些项目，可在「设置 → 健康 → 数据访问与设备」中查看和修改。")
                .font(.caption)
                .foregroundStyle(RAIColors.secondary)
                .fixedSize(horizontal: false, vertical: true)
        }
        .padding(RAISpacing.cardPadding)
        .frame(maxWidth: .infinity, alignment: .leading)
        .raiGlass()
    }
    private var dailyHealthCard: some View {
        VStack(alignment: .leading, spacing: 12) {
            CardHeading(title: "日常健康数据", icon: "waveform.path.ecg")
            RAIFactRow(title: "状态", value: model.status)
            if model.pendingChanges > 0 {
                RAIFactRow(title: "等待上传", value: "\(model.pendingChanges) 条")
            }
            if !model.dailyProgress.isEmpty {
                VStack(alignment: .leading, spacing: 4) {
                    ForEach(model.dailyProgress, id: \.self) {
                        Text($0)
                            .font(.caption)
                            .foregroundStyle(RAIColors.secondary)
                            .fixedSize(horizontal: false, vertical: true)
                    }
                }
            }
            Button("立即同步") { model.syncDailyNow() }
                .buttonStyle(RAISecondaryButtonStyle())
                .disabled(!model.canStartDailySync || model.activeSessionID == nil)
            Text("心率变异性、静息心率和睡眠用于计算恢复与准备度，App 在前台时会自动同步。")
                .font(.caption)
                .foregroundStyle(RAIColors.secondary)
                .fixedSize(horizontal: false, vertical: true)
        }
        .padding(RAISpacing.cardPadding)
        .frame(maxWidth: .infinity, alignment: .leading)
        .raiGlass()
    }
    #if DEBUG
    private var developerCard: some View {
        VStack(alignment: .leading, spacing: 12) {
            Toggle(isOn: $developerOptions) {
                CardHeading(title: "开发者选项", icon: "wrench.and.screwdriver")
            }
            .tint(RAIColors.graphite)
            if developerOptions {
                Divider().overlay(RAIColors.divider)
                Button("检查最近跑步结构（脱敏）") { model.inspectRunningWorkout() }
                    .buttonStyle(RAISecondaryButtonStyle())
                    .disabled(model.busy)
                if let status = model.inspectionStatus {
                    Text(status)
                        .font(.footnote)
                        .foregroundStyle(RAIColors.graphite)
                        .fixedSize(horizontal: false, vertical: true)
                }
                Button("导入新恢复会话凭证") { importingRecovery = true }
                    .buttonStyle(RAISecondaryButtonStyle())
                    .disabled(model.busy)
                Text("旧会话将归档，仅重新导入健康 App 当前可见记录。")
                    .font(.caption)
                    .foregroundStyle(RAIColors.secondary)
                    .fixedSize(horizontal: false, vertical: true)
            }
            Text("仅调试构建可见，日常使用无需打开。")
                .font(.caption)
                .foregroundStyle(RAIColors.secondary)
                .fixedSize(horizontal: false, vertical: true)
        }
        .padding(RAISpacing.cardPadding)
        .frame(maxWidth: .infinity, alignment: .leading)
        .raiGlass()
    }
    #endif
    private func pasteLink() {
        configurationStatus = nil
        guard let text = UIPasteboard.general.string?.trimmingCharacters(in: .whitespacesAndNewlines),
              !text.isEmpty else {
            model.error = "剪贴板里没有连接地址。"
            return
        }
        model.error = nil
        model.receiveConnectionText(text)
    }
    private func connect() {
        configurationStatus = nil
        Task {
            await model.waitUntilIdle()
            do {
                let parsed = try ClientConfiguration.validatedConnection(address: apiURL, token: token)
                try await model.bindNewSession(address: parsed.baseURL.absoluteString, token: parsed.token)
                apiURL = parsed.baseURL.absoluteString
                token = ""; model.error = nil
                configurationStatus = "已连接。接下来请授权读取健康数据。"
            } catch {
                SyncDiagnostics.record(stage: "connect", error: error)
                model.error = UserFacingText.connectionFailure(error, prefix: "连接未保存：")
            }
        }
    }
}
