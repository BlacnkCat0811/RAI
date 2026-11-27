import Foundation
import ProductCore
import SwiftUI
import SyncCore
import UIKit
import os

enum UserFacingText {
  /// A failure code can carry a raw HealthKit metadata key as a suffix
  /// (`unsupported_workout_metadata_unit:<key>`). The workout detail view
  /// prints the code verbatim and the diagnostic report copies it, so the
  /// suffix is dropped here: the key name never leaves this device.
  static func stableCode(_ code: String) -> String {
    guard let separator = code.firstIndex(of: ":") else { return code }
    return String(code[..<separator])
  }

  /// A later copy of a run that is already on the server was refused or did
  /// not go through. The run itself is uploaded, so this is a note beside
  /// "已上传", not a failure; only server processing failures are worth
  /// sending again.
  static func supplementRejected(_ code: String) -> String {
    WorkoutRemoteStatus.retryableRejection(code)
      ? "补传的数据未能合并，可重新上传"
      : "补传的数据未能合并，已上传的内容不受影响"
  }

  /// Two kinds of failure reach the user: the ones that fix themselves (try
  /// again later) and the ones that need an action. Everything else falls back
  /// to a generic line; the exact code stays in the diagnostics.
  static func error(_ code: String, fallback: String = "操作未完成，请稍后重试") -> String {
    if code.hasPrefix("keychain_") || code.hasPrefix("session_keychain_") { return "钥匙串读写失败" }
    if code.hasPrefix("network_") { return "网络不可用，稍后会自动重试" }
    if code.hasPrefix("unsupported_workout_metadata") || code.hasPrefix("nonfinite_workout_metadata")
      || code.hasPrefix("workout_metadata_limit") || code == "metadata_requires_review"
    {
      return "记录包含暂不支持的健康元数据，本条记录未上传，原始数据仍在健康 App 中"
    }
    let base = stableCode(code)
    let text = [
      // Retry later
      "connection_unavailable": "无法连接服务器，稍后重试",
      "device_rate_exceeded": "同步请求过多，稍后自动继续",
      "device_upload_capacity_exceeded": "服务繁忙，稍后会自动重试",
      "dataset_rate_exceeded": "同步请求过多，稍后自动继续",
      "workout_ingest_backlog_exceeded": "服务器待处理记录较多，稍后重试",
      "vo2_server_update_required": "请更新服务器以继续外部 VO₂ 同步",
      "request_retry_limit": "请求重试次数已用尽，稍后重试",
      "body_read_failed": "上传中断，稍后会自动重试",
      "interrupted": "上传已中断，可再次同步",
      "sync_already_running": "已有同步任务在进行",
      "analysis_not_ready": "分析尚未就绪",
      // Needs an action
      "configure_development_api_first": "请先连接服务器",
      "authentication_required": "访问令牌已失效，请重新连接服务器",
      "dataset_retired": "此同步空间已停用，请用服务器地址和固定令牌重新连接",
      "no_active_dataset": "服务器尚未初始化同步空间",
      "session_identity_changed": "服务器数据已更换，正在自动重新连接",
      "product_dataset_changed": "本机训练记录属于服务器上一个数据集，请在同步页重新同步",
      "session_not_active": "当前连接尚未启用或已停用",
      "session_handshake_mismatch": "服务器设备标识与连接链接不一致",
      "session_identity_conflict": "凭证与已保存的连接不一致，原连接已保留",
      "session_switch_busy": "请等待当前同步结束后再切换服务器",
      "invalid_api_origin": "服务器地址无效",
      "invalid_collector_epoch": "设备标识无效",
      "missing_device_token": "缺少访问令牌",
      "device_token_contains_whitespace": "访问令牌不能包含空格或换行",
      "https_required": "服务器地址必须以 https:// 开头",
      "unsupported_handshake": "App 与服务器版本不兼容，请更新",
      "unsupported_protocol": "App 与服务器版本不兼容，请更新 App",
      "healthkit_unavailable": "设备不支持健康数据",
      "healthkit_read_failed": "健康数据读取失败，请检查授权",
      "workout_not_visible": "健康 App 中找不到这条跑步记录",
      "source_policy_excluded": "这条记录不是 Apple Watch 原生跑步，不会上传",
      "source_policy_pending": "来源尚未确认，暂不上传",
      "workout_deleted": "这条跑步记录已从健康 App 删除",
      "bundle_too_large": "这条记录的数据量超过安全上限",
      "workout_ingest_rejected": "服务器未能解析这条记录",
      "processing_attempts_exhausted": "服务器处理这条记录时出错，可重新上传",
      "json_decode_timeout": "服务器处理这条记录时出错，可重新上传",
      "tt30_main_incomplete": "手表记录显示 30 分钟测试主段提前结束",
      "tt30_main_bounds_mismatch": "所选时间与实跑主段不符",
      "tt30_main_unconfirmed": "请选择实际主段并确认已连续完成 30 分钟",
      "workout_identity_conflict": "服务器已有这条跑步的不同内容",
      "sample_identity_conflict": "服务器已有这条跑步的不同数据",
      "route_read_incomplete": "路线读取未完成，本条记录未上传",
      "invalid_time_range": "记录时间范围无效，本条记录未上传",
      "receipt_mismatch": "服务器返回结果异常，请重试",
      "invalid_receipt": "服务器返回结果异常，稍后会重新提交",
      "invalid_response": "服务器返回结果异常",
      "invalid_training_override": "训练调整无效",
      "training_quality_on_goal_day": "目标比赛当天不能安排手动强度课",
      "resolve_pending_command_first": "请先重新提交上一次修改",
      "training_not_found": "未找到训练计划",
      "training_date_out_of_range": "所选日期不在当前计划的可调整范围内",
      "invalid_training_config": "训练设置无效，请检查训练日和比赛日期（今天起两年内）",
      "invalid_training_change": "训练设置修改无效",
      "invalid_training_session": "课程内容无效，请检查时长、距离和强度",
      "training_snapshot_limit": "计划内容已达容量上限，请删除部分备注或手动课后重试",
    ][base] ?? fallback
    // A code can carry the values that failed (`unsupported_handshake:protocol=…`).
    // Keep the sentence short and put the detail in parentheses: it is what
    // tells an old server from a broken response.
    guard base != code, base == "unsupported_handshake" || base == "session_identity_changed",
          let separator = code.firstIndex(of: ":") else { return text }
    return "\(text)（\(code[code.index(after: separator)...])）"
  }

  static func syncFailure(_ failure: SyncFailure) -> String {
    switch failure {
    case .invalid(let code), .localState(let code): return error(code)
    case .receiptMismatch: return "服务器返回结果异常，请重试"
    }
  }

  static func connectionFailure(_ error: any Error, prefix: String = "") -> String {
    if let failure = error as? SyncFailure {
      return "\(prefix)\(syncFailure(failure))。"
    }
    if let upload = error as? UploadError {
      if upload.status == 401 || upload.code == "unauthorized" {
        return "\(prefix)访问令牌无效，请检查令牌。"
      }
      if upload.status == 404 {
        return "\(prefix)该地址未提供 RAI 服务，请检查服务器地址。"
      }
      if upload.status >= 500 {
        return "\(prefix)服务器暂时不可用，请稍后重试。"
      }
      switch upload.code {
      case "dataset_retired", "no_active_dataset":
        return "\(prefix)\(UserFacingText.error(upload.code))。"
      case "network_-1009":
        return "\(prefix)当前无网络连接，请检查手机网络或「设置 → RAI 跑步训练 → 无线数据」。"
      case "network_-1003":
        return "\(prefix)无法解析服务器域名，请检查服务器地址或网络。"
      case "network_-1001":
        return "\(prefix)连接服务器超时，请检查网络或代理设置。"
      case "network_-1200", "network_-1202":
        return "\(prefix)安全证书校验失败，请检查系统时间或网络代理。"
      default:
        if upload.code.hasPrefix("network_") {
          return "\(prefix)无法访问服务器，请检查网络、代理或无线数据权限。"
        }
        return "\(prefix)无法访问服务器或凭证无效。"
      }
    }
    return "\(prefix)无法访问服务器或凭证无效。"
  }

  static func generationFailure(_ code: String) -> String {
    [
      "insufficient_context": "训练基础信息不足",
      "goal_unreachable": "目标与当前基础不匹配",
      "schedule_conflict": "训练日期安排存在冲突",
      "invalid_config": "训练目标配置无效",
      "provider_unavailable": "训练服务暂不可用",
      "timeout": "训练计划生成超时",
    ][code] ?? "训练计划暂未生成"
  }
}

@MainActor @Observable
final class ProductModel {
  var data = ProductSnapshot()
  var loading = false
  @ObservationIgnored private var refreshing = false
  var configured = false
  /// Simulator Debug offline preview of a snapshot file; no network at all.
  private(set) var previewOnly = false
  var error: String?
  var conflict = false
  var pending: ProductCommand?
  var pendingModelInput: ProductCommand?
  var execution: JSON = .null
  var executionIDs: [String] = []
  /// Sessions completed or skipped in the App during the last week (journal).
  var finishedSessionIDs: Set<String> = []
  /// The sync session this model's journal belongs to; watch pushes carry it.
  @ObservationIgnored private var productNamespace: String?
  var audit: JSON = .null
  var auditNext: Int64 = 0
  var auditLoading = false
  var auditError: String?
  private var auditVersion = ""
  private var auditLoadingVersion = ""
  private var auditReader: TrainingAuditReader?
  var statisticsRevision = 0
  var statistics: RunningStatistics?
  var statisticsLoading = false
  var statisticsError: String?
  private var statisticsRequests = RunningStatisticsRequests()
  // Running-ability field tests (see FitnessTestModel.swift).
  /// Guides by protocol; the home retest card reads the time trial.
  var fieldTestGuides: [String: FieldTestGuide] = [:]
  var fieldTestHomeGuide: FieldTestGuide?
  var fieldTestGuideNextAttempt: Date?
  @ObservationIgnored var fieldTestGuideTask: Task<Void, Never>?
  @ObservationIgnored var fieldTestDetectionTask: Task<Void, Never>?
  @ObservationIgnored var fieldTestSchedulingSessionID: String?
  var fieldTestHistory: FieldTestHistory?
  var fieldTestError: String?
  var fieldTestLoading = false
  /// A synced run that looks like today's test and awaits confirmation.
  var fieldTestCandidateID: String?
  var fieldTestIntent: FieldTestIntent?
  var fieldTestNamespace: String?
  private var statisticsCache = RunningStatisticsCache()
  var statisticsTimezone: TimeZone {
    TimeZone(identifier: data.overview.string("timezone")) ?? .current
  }
  /// Paints a previously read window at once. It is read again only when the
  /// home has refreshed since (`statisticsRevision`) or `force` is set (pull
  /// to refresh, retry); the cached totals stay on screen meanwhile.
  func loadStatistics(_ window: RunningStatisticsWindow, force: Bool = false) async {
    let request = statisticsRequests.begin()
    let revision = statisticsRevision
    statisticsError = nil
    if let cached = statisticsCache.entry(for: window) {
      statistics = cached.statistics
      if cached.revision == revision, !force {
        statisticsLoading = false
        return
      }
    }
    statisticsLoading = true
    defer { if statisticsRequests.accepts(request) { statisticsLoading = false } }
    await configure()
    guard let api else {
      if statisticsRequests.accepts(request) { statisticsError = "请先连接服务器。" }
      return
    }
    do {
      let result = try await api.runningStatistics(window: window)
      guard statisticsRequests.accepts(request), !Task.isCancelled else { return }
      statistics = result
      statisticsCache.store(result, revision: revision)
    } catch is CancellationError {
      return
    } catch {
      guard statisticsRequests.accepts(request), !Task.isCancelled else { return }
      statisticsError = "跑步统计加载失败，请重试。"
    }
  }
  #if DEBUG
  private var localAcceptanceNamespace: String?
  /// Uses an explicit, already-verified local handshake. Never loads or binds
  /// the normal session, its Keychain account, journal or home cache.
  func configureLocalAcceptance(secret: ClientConfiguration.Secret, namespace: UUID, hello: JSON, expectedDatasetSHA256: String, session: URLSession = RAIAPIClient.defaultSession) async throws {
    guard hello.string("collectorEpoch") == secret.configuration.collectorEpoch,
      Wire.hash(Data(hello.string("datasetID").utf8)) == expectedDatasetSHA256 else {
      throw SyncFailure.invalid("local_acceptance_identity_mismatch")
    }
    let journalNamespace = "local-acceptance-" + namespace.uuidString.lowercased()
    localAcceptanceNamespace = journalNamespace
    let client = RAIAPIClient(baseURL: secret.configuration.baseURL, token: secret.token, session: session)
    try await bindProduct(secret: secret, api: ProductAPI(client: client), hello: hello, namespace: journalNamespace)
  }
  #endif
  private(set) var api: ProductAPI?
  private var journal: ProductJournal?
  private let log = Logger(subsystem: "com.rai.v2.ios", category: "product.performance")
  /// The refresh, statistics and field-test loads all start with configure()
  /// and run at the same time on launch. One bootstrap runs; the others wait
  /// for it, so two ProductJournal actors never write one command file.
  private var configuring: Task<Void, Never>?
  func configure() async {
    if let configuring { await configuring.value; return }
    guard api == nil, !previewOnly else { return }
    let task = Task { await self.bootstrap() }
    configuring = task
    await task.value
    configuring = nil
  }
  private func bootstrap() async {
    #if DEBUG
    if localAcceptanceNamespace != nil {
      error = "本机验收连接已关闭，请重新打开验收页面。"
      return
    }
    #endif
    var handshake: JSON?
    do {
      #if DEBUG && targetEnvironment(simulator)
        // A private test configuration points at a real isolated API. No
        // fixture values or token appear in the app binary or launch args.
        if ProcessInfo.processInfo.environment["RAI_SYNTHETIC_ACCEPTANCE"] == "1",
          let value = ProcessInfo.processInfo.environment["RAI_ACCEPTANCE_CONFIG"]
        {
          // Simulator test bundles cannot read arbitrary host paths from the
          // app sandbox. Accept inline JSON and retain file-path support for
          // local debugging.
          let data: Data
          if value.trimmingCharacters(in: .whitespacesAndNewlines).hasPrefix("{") {
            data = Data(value.utf8)
          } else {
            data = try Data(contentsOf: URL(fileURLWithPath: value))
          }
          // The root view starts foreground recovery at the same time as the
          // first product refresh. A session switch must not race that work.
          for _ in 0..<200 where SyncModel.shared.busy {
            try? await Task.sleep(for: .milliseconds(50))
          }
          let secret = try JSONDecoder().decode(ClientConfiguration.Secret.self, from: data)
          if try ClientConfiguration.load()?.token != secret.token {
            try await SyncModel.shared.bindNewSession(
              baseURL: secret.configuration.baseURL.absoluteString,
              collectorEpoch: secret.configuration.collectorEpoch, token: secret.token)
          }
        }
      #endif
      guard let secret = try ClientConfiguration.load() else {
        // Not connected yet is the first-run state, not a fault: the home
        // setup card explains what to do.
        error = nil
        return
      }
      let client = RAIAPIClient(baseURL: secret.configuration.baseURL, token: secret.token)
      let productAPI = ProductAPI(client: client)
      let hello = try await productAPI.get("/v2/handshake")
      handshake = hello
      try await bindProduct(secret: secret, api: productAPI, hello: hello,
        namespace: try ClientConfiguration.activeDescriptor()?.sessionID ?? "unconfigured")
    } catch let failure as UploadError {
      log.error("product_bootstrap_transport=\(failure.code, privacy: .public)")
      error = "暂时连不上服务器：\(UserFacingText.error(failure.code))。"
    } catch let failure as SyncFailure {
      let code: String
      switch failure {
      case .invalid(let value), .localState(let value): code = value
      case .receiptMismatch: code = "receipt_mismatch"
      }
      log.error("product_bootstrap_failure=\(code, privacy: .public)")
      if code == "product_dataset_changed", let handshake {
        // The server now serves another dataset than this session's journal.
        // Let the sync model follow it; the follow rebuilds this model.
        error = UserFacingText.error("session_identity_changed") + "。"
        Task {
          if await !SyncModel.shared.checkServerIdentity(handshake) {
            self.error = "本地数据读取失败：\(UserFacingText.error(code))。"
          }
        }
        return
      }
      error = "本地数据读取失败：\(UserFacingText.error(code))。"
    } catch {
      log.error("product_bootstrap_local_code=\((error as NSError).code, privacy: .public)")
      self.error = "暂时连不上服务器，可稍后下拉重试。"
    }
  }
  private func bindProduct(secret: ClientConfiguration.Secret, api productAPI: ProductAPI, hello: JSON, namespace: String) async throws {
    let directory = try FileManager.default.url(
      for: .applicationSupportDirectory, in: .userDomainMask, appropriateFor: nil, create: true
    ).appendingPathComponent("RAIV2Product").appendingPathComponent(namespace)
    let store = try ProductJournal(directory: directory)
    let datasetIdentity = hello.string("serviceID") + ":" + hello.string("datasetID") + ":"
      + hello.string("datasetEpoch")
    try await store.bind(datasetIdentity, matchingDataset: datasetIdentity)
    bindFieldTest(namespace: Wire.hash(Data((namespace + "\n" + datasetIdentity).utf8)))
    api = productAPI
    journal = store
    configured = true
    pending = await store.pending()
    pendingModelInput = await store.pendingModelInput()
    executionIDs = await store.executionIDs()
    finishedSessionIDs = await store.finishedSessionIDs()
    productNamespace = namespace
    if let id = executionIDs.last {
      execution = (try? await productAPI.get("/v2/training/executions/" + id)) ?? .null
    }
  }
  func reconnect() async {
    guard !refreshing, !loading else { return }
    statisticsRequests.invalidate()
    statisticsCache.removeAll()
    statisticsRevision += 1
    statistics = nil
    statisticsLoading = false
    statisticsError = nil
    detailRequestID = nil
    detailCache.removeAll()
    workoutDetail = nil
    workoutSeries = nil
    workoutFreshness = nil
    workoutDetailLoading = false
    workoutDetailError = nil
    paceAnalysisLoadingID = nil
    paceAnalysisStaleID = nil
    api = nil
    configured = false
    await refresh()
  }
  private var cacheRestored = false
  private func cacheURL() -> URL? {
    #if DEBUG
    if let namespace = localAcceptanceNamespace {
      return FileManager.default.urls(for: .cachesDirectory, in: .userDomainMask).first?
        .appendingPathComponent("RAIProductHome-" + namespace + ".json")
    }
    #endif
    guard let session = try? ClientConfiguration.activeDescriptor()?.sessionID,
      let caches = FileManager.default.urls(for: .cachesDirectory, in: .userDomainMask).first
    else { return nil }
    return caches.appendingPathComponent("RAIProductHome-\(session).json")
  }
  /// Encodes and writes the home snapshot off the main actor; the newest
  /// snapshot wins because writes are chained in order.
  private var homeCacheWrite: Task<Void, Never>?
  private func saveHomeCache(_ snapshot: ProductSnapshot) {
    guard let url = cacheURL() else { return }
    let previous = homeCacheWrite
    let trainingLoad = trainingLoadPoints
    homeCacheWrite = Task.detached(priority: .utility) {
      await previous?.value
      guard let bytes = ProductSnapshotCache.encode(snapshot, trainingLoad: trainingLoad) else { return }
      try? bytes.write(to: url, options: [.atomic, .completeFileProtectionUntilFirstUserAuthentication])
    }
  }
  /// Time of the last refresh that needed no retry.
  private var lastRefreshSucceededAt: Date?
  /// A return to the foreground refreshes only when the home may be out of
  /// date (see `ProductRefreshPolicy.foregroundRefreshDue`).
  func sceneBecameActive(lastUploadAt: Date?) async {
    guard ProductRefreshPolicy.foregroundRefreshDue(lastSuccess: lastRefreshSucceededAt, lastUpload: lastUploadAt,
      hasPendingWrites: pending != nil || pendingModelInput != nil, now: Date())
    else { return }
    await refresh()
  }
  /// Follows a fresh upload: refreshes the home, backing off, until it shows
  /// the server has taken the upload in. The caller cancels it when another
  /// upload lands.
  func followUpload(at uploadedAt: Date) async {
    guard Date().timeIntervalSince(uploadedAt) < ProductRefreshPolicy.followUploadWithin else { return }
    let before = data
    for delay in ProductRefreshPolicy.afterUploadDelays {
      try? await Task.sleep(for: .seconds(delay))
      guard !Task.isCancelled else { return }
      await refresh()
      if data.showsUploadResult(since: before) { return }
    }
  }
  func refresh() async {
    guard !refreshing, !loading else { return }
    refreshing = true
    loading = true
    defer {
      loading = false
      refreshing = false
    }
    let start = Date()
    // Stale-while-revalidate: paint the last good snapshot first, refresh behind it.
    if !cacheRestored {
      cacheRestored = true
      #if DEBUG && targetEnvironment(simulator)
        // Offline UI preview: paint a product snapshot file and never touch
        // the network, credentials or HealthKit. Simulator Debug builds only.
        if let path = ProcessInfo.processInfo.environment["RAI_PREVIEW_PRODUCT_SNAPSHOT"],
          let bytes = try? Data(contentsOf: URL(fileURLWithPath: path)),
          let cached = ProductSnapshotCache.decode(bytes)
        {
          data = cached
          configured = true
          previewOnly = true
          // Optional synthetic extras the preview cannot fetch: home route
          // thumbnails and the training-load history.
          if let extras = ProcessInfo.processInfo.environment["RAI_PREVIEW_HOME_EXTRAS"],
            let bytes = try? Data(contentsOf: URL(fileURLWithPath: extras))
          {
            struct Extras: Decodable {
              var routes: [String: [ProductCore.RoutePoint]]?
              var trainingLoad: [AthleteHistoryPoint]?
            }
            if let decoded = try? JSONDecoder().decode(Extras.self, from: bytes) {
              homeRoutes = (decoded.routes ?? [:]).mapValues { HomeRouteShape.downsample($0) }
              trainingLoadPoints = TrainingLoadSeries.points(fromAthlete: decoded.trainingLoad ?? [])
            }
          }
        }
      #endif
      if !previewOnly, let url = cacheURL(), let bytes = try? Data(contentsOf: url),
        let cached = ProductSnapshotCache.decode(bytes)
      {
        data = cached
        // The load chart paints with the cards instead of popping in later.
        if trainingLoadPoints.isEmpty { trainingLoadPoints = ProductSnapshotCache.trainingLoad(bytes) }
      }
    }
    if previewOnly { return }
    await configure()
    guard let api else { return }
    // Pending writes need loading to be false. The refresh guard stays held.
    loading = false
    await resumePendingWrites()
    loading = true
    // Each read paints as it lands; the complete result replaces it below.
    let before = data
    let fetched = await api.load { [weak self] partial, keys in
      await self?.applyArrived(partial, keys: keys, onto: before)
    }
    // A refresh SwiftUI cancelled (the pull gesture ended or the view went
    // away) did not fail: keep what is on screen and record nothing.
    if Task.isCancelled { return }
    let loaded = fetched.keepingLastGood(from: before).keepingPublishedAthlete(from: before)
    if !ProductLoadFailures.needsRetry(loaded.failures) {
      saveHomeCache(loaded)
      lastRefreshSucceededAt = Date()
    }
    let stateStart = Date()
    data = loaded
    pushWatchSchedule()
    statisticsRevision += 1
    log.info("state_publication_ms=\(Date().timeIntervalSince(stateStart)*1000,privacy:.public)")
    // Only real faults prompt a retry. "The product is not activated yet" is an
    // expected empty state: retrying cannot change it, so it must not look broken.
    error = ProductLoadFailures.needsRetry(data.failures) ? "部分数据暂不可用，可下拉重试。" : nil
    watchAthleteRecompute()
    refreshFieldTestHome()
    log.info("home_load_ms=\(Date().timeIntervalSince(start)*1000,privacy:.public)")
  }
  private func applyArrived(_ partial: ProductSnapshot, keys: Set<String>, onto before: ProductSnapshot) {
    guard refreshing, !Task.isCancelled else { return }
    data = before.applyingArrived(partial, keys: keys)
  }
  /// Submits one user-entered model input. The server assigns receipt time and
  /// known-at; the app never edits or deletes an accepted input locally.
  func submitModelInput(kind: String, payload: [String: JSON], effectiveFrom: Date, schemaVersion: String? = nil) async -> String? {
    guard let journal else { return "请先连接服务器。" }
    if pendingModelInput != nil, let failure = await retryModelInput() {
      return failure
    }
    let formatter = ISO8601DateFormatter()
    var fields: [String: JSON] = [
      "id": .string(UUID().uuidString.lowercased()),
      "kind": .string(kind),
      "subjectKey": .string("athlete"),
      "effectiveFrom": .string(formatter.string(from: effectiveFrom)),
      "provenance": .string("ios_user_entered"),
      "payload": .object(payload),
    ]
    if let schemaVersion { fields["schemaVersion"] = .string(schemaVersion) }
    let body = JSON.object(fields)
    let path: String
    switch kind {
    case "hr_reference": path = "/v2/model-inputs/hr-references"
    case "workout_effort": path = "/v2/model-inputs/workout-efforts"
    case "sleep_target": path = "/v2/model-inputs/sleep-targets"
    case "vo2max_source_selection": path = "/v2/model-inputs/vo2max-source-selections"
    case "trimp_parameters": path = "/v2/model-inputs/trimp-parameters"
    default: return "暂不支持此输入类型。"
    }
    do {
      let command = try await journal.stageModelInput(ProductCommand(path: path, body: body))
      pendingModelInput = command
      return await retryModelInput()
    } catch let failure as SyncFailure {
      return UserFacingText.syncFailure(failure)
    } catch {
      return "保存失败，请稍后重试。"
    }
  }
  /// The automatic resend and a user's retry can overlap; a second send of
  /// the same staged input while the first is in flight is answered as an
  /// identity conflict and would be reported as a failure. One send runs.
  private var modelInputRetry: Task<String?, Never>?
  func retryModelInput(refreshing: Bool = true) async -> String? {
    if let modelInputRetry { return await modelInputRetry.value }
    let task = Task { await self.sendPendingModelInput(refreshing: refreshing) }
    modelInputRetry = task
    let result = await task.value
    modelInputRetry = nil
    return result
  }
  private func sendPendingModelInput(refreshing: Bool) async -> String? {
    guard let api, let journal, let command = pendingModelInput else { return nil }
    do {
      let receipt = try await api.sendModelInput(path: command.path, body: command.body)
      guard receipt.string("inputID") == command.body.string("id"),
        !receipt.string("contentSHA256").isEmpty else { throw SyncFailure.receiptMismatch }
      try await journal.finishModelInput(command)
      pendingModelInput = nil
      if refreshing { await refresh() }
      return nil
    } catch let failure as UploadError {
      if ProductWriteFailure.isDefinitiveModelInputRejection(failure) {
        if (try? await journal.finishModelInput(command)) != nil { pendingModelInput = nil }
      }
      if failure.code == "workout_effort_already_confirmed", pendingModelInput == nil {
        if refreshing { await refresh() }
        return nil
      }
      if pendingModelInput != nil { scheduleWriteResume() }
      return "保存失败：" + UserFacingText.error(failure.code)
    } catch {
      scheduleWriteResume()
      return Self.queuedWriteNotice
    }
  }
  /// Apple VO₂ sources of the last year, one per device/app.
  func loadVO2Sources() async -> [VO2SourceOption] {
    guard let api, let response = try? await api.get("/v2/analysis/vo2max-sources") else { return [] }
    return response["sources"].list.compactMap { item in
      guard let epoch = item["sourceEpoch"].text else { return nil }
      return VO2SourceOption(
        sourceEpoch: epoch, bundleIdentifier: item.string("bundleIdentifier"),
        productType: item.string("productType"), latestDate: item.string("latestDate"),
        samples: Int(item["samples"].integer ?? 0))
    }
  }
  /// HR settings, whether the server accepts `hr_reference/3`, and the
  /// dataset's business time zone (the calendar settings take effect in).
  func loadHRSettingsV3() async -> (JSON?, Bool, TimeZone?) {
    guard let api else { return (nil, false, nil) }
    do {
      let hello = try await api.get("/v2/handshake")
      let supported = hello["capabilities"]["hrReferenceInputSchemas"].list.contains { $0.text == "rai.hr_reference/3" }
      return (try await api.get("/v2/analysis/parameters"), supported, TimeZone(identifier: hello.string("timezone")))
    } catch { return (nil, false, nil) }
  }
  /// The HR reference effective now (`hr_reference/2`), or nil.
  func loadHRReference() async -> JSON? {
    guard let api,
      let response = try? await api.get("/v2/analysis/parameters"),
      case .object = response["hrReference"]
    else { return nil }
    return response["hrReference"]
  }
  /// Own flag on purpose: this must never flip the shared `loading`, which
  /// drives the home spinner and makes `submit()` / `refresh()` bail out.
  private var athleteRefreshing = false
  func refreshAthleteAssignment() async {
    guard !athleteRefreshing, let api else { return }
    athleteRefreshing = true
    defer { athleteRefreshing = false }
    do {
      let snapshot = try await api.athleteSnapshot()
      guard snapshot.supportsPresentation else {
        // Newer server contract: keep the last result, ask for an App update.
        if !Task.isCancelled { data.failures["athlete"] = ProductSnapshot.athleteUpdateRequired }
        return
      }
      if !Task.isCancelled {
        var next = data
        next.athlete = snapshot
        next = next.keepingPublishedAthlete(from: data)
        data.athlete = next.athlete
        data.athleteUpdating = next.athleteUpdating
        data.failures.removeValue(forKey: "athlete")
      }
    } catch let failure as UploadError where failure.code == "not_product_activated" {
      // The only case that really means "no athlete model": clear the card.
      if !Task.isCancelled {
        data.athlete = nil
        data.failures["athlete"] = failure.code
      }
    } catch let failure as UploadError {
      if !Task.isCancelled { data.failures["athlete"] = failure.code }
    } catch {
      // Network or decoding trouble keeps the last good value on screen.
      if !Task.isCancelled { data.failures["athlete"] = "athlete_response_invalid" }
    }
    if !Task.isCancelled, !data.athleteRefreshFailed { saveHomeCache(data) }
  }
  /// Every sync makes the server recompute today's release (usually a few
  /// seconds when warm). Re-read the athlete model, backing off, until the new
  /// release is published, then refresh the whole home once.
  private var recomputeWatch: Task<Void, Never>?
  private func watchAthleteRecompute() {
    guard data.athleteUpdating, recomputeWatch == nil else { return }
    recomputeWatch = Task { [weak self] in
      for delay in ProductRefreshPolicy.recomputeDelays {
        try? await Task.sleep(for: .seconds(delay))
        guard let self, !Task.isCancelled else { return }
        await self.refreshAthleteAssignment()
        if !self.data.athleteUpdating {
          self.recomputeWatch = nil
          await self.refresh()
          await self.loadTrainingLoadHistory()
          return
        }
      }
      self?.recomputeWatch = nil
    }
  }
  /// v2 athlete-model training-load history for the load card and page.
  var trainingLoadPoints: [TrainingLoadPoint] = []
  func loadTrainingLoadHistory() async {
    guard data.athlete?.supportsPresentation == true,
      let page = try? await loadAthleteHistory(metric: "trainingLoad")
    else { return }
    let points = TrainingLoadSeries.points(fromAthlete: page.points)
    guard points != trainingLoadPoints else { return }
    trainingLoadPoints = points
    if !ProductLoadFailures.needsRetry(data.failures) { saveHomeCache(data) }
  }
  func loadAthleteHistory(metric: String) async throws -> AthleteHistoryPage {
    guard let api else { throw SyncFailure.invalid("configure_development_api_first") }
    return try await api.athleteHistory(metric: metric)
  }
  /// Revised running-fitness history: daily long-term line and single-run points.
  func loadRunningFitnessHistory() async throws -> RunningFitnessHistory {
    guard let api else { throw SyncFailure.invalid("configure_development_api_first") }
    return try await api.runningFitnessHistory()
  }
  func loadAthleteDiagnostics() async {
    guard let api, let assignment = data.athlete?.assignment else {
      os_log("athlete diagnostics skipped: no api or athlete assignment", type: .error)
      return
    }
    do {
      let response = try await api.athleteDiagnostics()
      guard response.assignment == assignment else {
        os_log(
          "athlete diagnostics assignment mismatch: %{public}@ vs %{public}@", type: .error,
          String(describing: response.assignment), String(describing: assignment))
        diagnostics = nil
        diagnosticsError = "模型已更新，请下拉刷新。"
        return
      }
      diagnostics = response
      diagnosticsError = nil
    } catch let failure as UploadError where failure.status == 409 {
      os_log("athlete diagnostics not activated: %{public}@", type: .error, failure.code)
      diagnostics = nil
      diagnosticsError = "暂无进阶指标。"
    } catch {
      // Only a stable code: a decoding error's description can quote values.
      os_log("athlete diagnostics unavailable: %{public}@", type: .error, SyncDiagnostics.code(error))
      diagnostics = nil
      diagnosticsError = "进阶指标暂不可用，可下拉重试。"
    }
  }
  var loadingMoreWorkouts = false
  func loadMore() async {
    guard !loadingMoreWorkouts, let api, !data.next.isEmpty else { return }
    loadingMoreWorkouts = true
    error = nil
    defer { loadingMoreWorkouts = false }
    do {
      let page = try await api.get("/v2/workouts", query: ["before": data.next])
      let known = Set(data.workouts.map(\.id))
      data.workouts += page["items"].list.map(ProductWorkout.init).filter { !known.contains($0.id) }
      data.next = page.string("next")
    } catch { self.error = "加载更多失败" }
  }
  func loadWorkout(_ id: String) async -> ProductWorkout? {
    guard let api else { return nil }
    do {
      return try await api.get("/v2/workouts/" + id)["items"].list.first.map(ProductWorkout.init)
    } catch { return nil }
  }
  var workoutDetail: WorkoutDetailResponse?
  var workoutSeries: WorkoutSeriesResponse?
  var workoutFreshness: WorkoutFreshness?
  var workoutDetailLoading = false
  var workoutDetailError: String?
  /// The Workout whose pace review is still being computed by the server.
  var paceAnalysisLoadingID: String?
  /// The shown pace review is the last cached result because its refresh failed.
  var paceAnalysisStaleID: String?
  var diagnostics: AthleteDiagnostics?
  var diagnosticsError: String?
  /// Last loaded detail per Workout, so going back and forth between records
  /// shows content at once while the refresh runs behind it.
  private var detailCache: [String: (detail: WorkoutDetailResponse, series: WorkoutSeriesResponse?, freshness: WorkoutFreshness?)] = [:]
  /// Detail and route thumbnails survive an App restart next to the home cache.
  private func detailDiskCache() -> WorkoutDetailDiskCache? {
    cacheURL().map { WorkoutDetailDiskCache(directory: $0.deletingPathExtension().appendingPathExtension("details")) }
  }
  private func routeDiskCache() -> HomeRouteDiskCache? {
    cacheURL().map { HomeRouteDiskCache(url: $0.deletingPathExtension().appendingPathExtension("routes.json")) }
  }
  private var detailRequestID: UUID?
  private var detailCacheWrite: Task<Void, Never>?
  func loadWorkoutDetail(_ id: String, refreshPace: Bool = true) async {
    let request = UUID()
    detailRequestID = request
    workoutDetailError = nil
    paceAnalysisLoadingID = nil
    guard let api else {
      workoutDetailLoading = false
      workoutDetailError = "请先连接服务器。"
      return
    }
    workoutDetailLoading = true
    defer {
      if detailRequestID == request {
        workoutDetailLoading = false
        paceAnalysisLoadingID = nil
      }
    }
    var cached = detailCache[id]
    if workoutDetail?.workout.workoutID != id {
      workoutDetail = cached?.detail
      workoutSeries = cached?.series
      workoutFreshness = cached?.freshness
      if cached == nil, let disk = detailDiskCache() {
        let entry = await Task.detached { disk.load(id) }.value
        guard detailRequestID == request, !Task.isCancelled else { return }
        if let entry {
          cached = (entry.detail, entry.series, nil)
          workoutDetail = entry.detail
          workoutSeries = entry.series
          detailCache[id] = cached
        }
      }
    }

    async let detailResult = Self.capture { try await api.workoutDetail(id) }
    async let seriesResult = Self.capture { try await api.workoutSeries(id) }
    async let freshnessResult = Self.capture { try await api.workoutFreshness(id) }
    let knownPace = cached?.detail.paceAnalysis
    let fetchPace = refreshPace || knownPace == nil
    if fetchPace { paceAnalysisLoadingID = id }
    let paceTask = Task { fetchPace ? await Self.capture { try await api.workoutPaceAnalysis(id) } : nil }
    defer { paceTask.cancel() }
    do {
      var detail = try await detailResult.get()
      guard detailRequestID == request, !Task.isCancelled else { return }
      guard detail.workout.workoutID == id else { throw SyncFailure.invalid("invalid_response") }
      detail.paceAnalysis = detail.paceAnalysis ?? knownPace
      var series = cached?.series
      var freshness = cached?.freshness
      workoutDetail = detail
      detailCache[id] = (detail, series, freshness)

      let (seriesResponse, freshnessResponse) = await (seriesResult, freshnessResult)
      guard detailRequestID == request, !Task.isCancelled else { return }
      if let value = try? seriesResponse.get(), value.workoutID == id { series = value }
      if let value = try? freshnessResponse.get(), value.workoutID == id { freshness = value }
      workoutSeries = series
      workoutFreshness = freshness
      detailCache[id] = (detail, series, freshness)

      let pace = await paceTask.value
      guard detailRequestID == request, !Task.isCancelled else { return }
      if case .success(let review)? = pace, review.workoutID.lowercased() == id.lowercased() {
        detail.paceAnalysis = review.paceAnalysis
        workoutDetail = detail
        paceAnalysisStaleID = nil
      } else if case .failure? = pace {
        paceAnalysisStaleID = detail.paceAnalysis == nil ? nil : id
      }
      detailCache[id] = (detail, series, freshness)
      if let disk = detailDiskCache() {
        let entry = WorkoutDetailDiskCache.Entry(detail: detail, series: series)
        let previous = detailCacheWrite
        let write = Task.detached(priority: .utility) {
          await previous?.value
          disk.save(id, entry)
        }
        detailCacheWrite = write
        await write.value
      }
    } catch {
      guard detailRequestID == request, !Task.isCancelled else { return }
      if let failure = error as? UploadError {
        workoutDetailError = "跑步详情暂不可用：\(UserFacingText.error(failure.code))"
      } else {
        workoutDetailError = "跑步详情暂不可用，请稍后重试。"
      }
    }
  }
  /// Downsampled route of a Workout for the home thumbnail. Kept apart from
  /// `workoutDetail` so the home card never disturbs an open detail page.
  /// An empty array means the Workout has no usable route.
  var homeRoutes: [String: [ProductCore.RoutePoint]] = [:]
  private var homeRoutesRestored = false
  func loadHomeRoute(_ workout: ProductWorkout) async {
    let id = workout.id
    if !homeRoutesRestored, let disk = routeDiskCache() {
      homeRoutesRestored = true
      let stored = await Task.detached(operation: { disk.load() }).value
      homeRoutes.merge(stored) { current, _ in current }
    }
    guard homeRoutes[id] == nil, let api else { return }
    if let cached = detailCache[id] {
      homeRoutes[id] = HomeRouteShape.downsample(cached.detail.route.points)
      return
    }
    guard let detail = try? await api.workoutDetail(id), detail.workout.workoutID == id else { return }
    let route = HomeRouteShape.downsample(detail.route.points)
    homeRoutes[id] = route
    let end = workout.date.addingTimeInterval(max(0, workout.raw.number("durationS") ?? 0))
    let emptyUntil = route.isEmpty ? HomeRouteDiskCache.emptyExpiry(workoutEnd: end) : nil
    if let disk = routeDiskCache() { Task.detached(priority: .utility) { disk.save(id, route, emptyUntil: emptyUntil) } }
    // Opening this Workout then paints the fetched detail at once and only
    // revalidates behind it.
    if detailCache[id] == nil { detailCache[id] = (detail, nil, nil) }
  }
  nonisolated static func capture<T: Sendable>(_ body: @Sendable () async throws -> T) async -> Result<T, any Error> {
    do { return .success(try await body()) } catch { return .failure(error) }
  }
  /// Polling only asks for freshness; the full detail is fetched again when the
  /// analysis state actually changes.
  func pollWorkoutFreshness(_ id: String) async -> Bool {
    let request = detailRequestID
    guard let api, workoutDetail?.workout.workoutID == id,
      let fresh = try? await api.workoutFreshness(id), fresh.workoutID == id,
      detailRequestID == request, !Task.isCancelled
    else { return false }
    let encoder = JSONEncoder()
    encoder.outputFormatting = [.sortedKeys]
    let changed = (try? encoder.encode(fresh)) != workoutFreshness.flatMap { try? encoder.encode($0) }
    // The pace review reads this run's speed samples and earlier evidence, so
    // any freshness change (new samples with an unchanged analysis state
    // included) refetches it as well as the detail and charts.
    workoutFreshness = fresh
    if changed { await loadWorkoutDetail(id, refreshPace: true) }
    return changed
  }
  func loadAudit() async {
    let plan = data.plan.string("planID")
    let version = data.effective.string("effectiveVersionID")
    guard !version.isEmpty else { return }
    if auditVersion != version {
      auditVersion = version
      auditReader = TrainingAuditReader(plan: plan, version: version)
      audit = .null
      auditNext = 0
      auditError = nil
    }
    await loadMoreAudit()
  }
  func loadMoreAudit() async {
    guard let api, let reader = auditReader, auditLoadingVersion != auditVersion else { return }
    let version = auditVersion
    auditLoadingVersion = version
    auditLoading = true
    defer {
      if auditLoadingVersion == version {
        auditLoadingVersion = ""
        auditLoading = false
      }
    }
    do {
      let page = try await reader.loadMore(using: api)
      guard auditVersion == version else { return }
      audit = .object(["overrides": .array(page.overrides)])
      auditNext = page.next
      auditError = nil
    } catch {
      guard auditVersion == version else { return }
      auditError = "调整历史加载失败，可重试。"
    }
  }
  func command(path: String, fields: [String: JSON], observed: String = "") -> ProductCommand {
    var body = fields
    body["commandID"] = .string(Wire.id())
    return ProductCommand(path: path, body: .object(body), observedEffectiveID: observed)
  }
  @discardableResult func submit(_ proposed: ProductCommand, checkEffective: Bool = false) async
    -> Bool
  {
    guard let api, let journal else { return false }
    guard !loading else { return false }
    // An earlier write the server never acknowledged goes first, on its own;
    // its idempotency key makes the resend safe. Only a conflict stops here.
    var proposed = proposed
    if let earlier = pending, earlier != proposed {
      guard !conflict, await submit(earlier) else {
        if !conflict { self.error = "上一次修改还在等待提交，联网后会自动完成。" }
        return false
      }
      proposed = proposed.rebased(after: earlier, plan: data.plan)
    }
    let command: ProductCommand
    do { command = try proposed.resolvingPending(pending) } catch {
      self.error = "上一次修改还在等待提交，联网后会自动完成。"
      return false
    }
    loading = true
    error = nil
    conflict = false
    defer { loading = false }
    do {
      if checkEffective && pending == nil {
        // The pre-check only spares a round trip; the server's
        // expectedOverrideRevision is the real guard. When the plan cannot be
        // read (offline), the command is still staged below so the notice
        // "保存在手机上" is true and the resend finds it; a stale revision
        // comes back as a conflict then.
        if let latest = try? await api.get("/v2/training/plans/current"),
          latest["effective"].string("effectiveVersionID") != command.observedEffectiveID
        {
          data.plan = latest
          conflict = true
          error = "训练计划已更新。草稿已保留，请查看最新计划后再次确认。"
          return false
        }
      }
      try await journal.stage(command)
      pending = command
      let start = Date()
      let result = try await api.send(command)
      try await journal.finish(command, result: result)
      pending = nil
      executionIDs = await journal.executionIDs()
      finishedSessionIDs = await journal.finishedSessionIDs()
      if !result.string("executionID").isEmpty { execution = result }
      if !result.string("effectiveVersionID").isEmpty && result["sessions"] != .null
        && (result.number("version") ?? 0) >= (data.effective.number("version") ?? 0)
      {
        var plan = data.plan.fields
        plan["effective"] = result
        plan["overrideRevision"] = result["overrideRevision"]
        data.plan = .object(plan)
        if fieldTestIntent?.trainingSession != nil { refreshFieldTestHome() }
      }
      log.info("command_ack_ms=\(Date().timeIntervalSince(start)*1000,privacy:.public)")
      UIImpactFeedbackGenerator(style: .light).impactOccurred()
      pushWatchSchedule()
      // Also for a write resent later (offline, then back): the plan is
      // generated again after it either way.
      if command.path.hasSuffix("/overrides")
        || (command.path.contains("/executions/") && command.path.hasSuffix("/changes")
          && ["completed", "skipped"].contains(execution.string("status")))
      {
        expectRegeneration()
      }
      return true
    } catch let e as UploadError {
      conflict = ProductWriteFailure.isConflict(e)
      if ProductWriteFailure.isDefinitiveRejection(e) {
        do {
          try await journal.discardRejected()
          pending = nil
        } catch {
          self.error = "修改未被接受，请重新打开 App 后再试。"
          return false
        }
        error = "修改未被接受：\(UserFacingText.error(e.code, fallback: "服务器未接受这次修改"))。请调整后重试。"
      } else {
        error = conflict ? "训练计划已更新。草稿已保留，请查看最新计划后再次确认。" : Self.queuedWriteNotice
        if !conflict { scheduleWriteResume() }
      }
    } catch {
      self.error = Self.queuedWriteNotice
      scheduleWriteResume()
    }
    return false
  }
  static let queuedWriteNotice = "网络不稳定，修改已保存在手机上，联网后会自动提交。"
  /// Hands the plan to the watch schedule after every refresh and write, so an
  /// edit, skip or move updates the watch at once. A plan that failed to load
  /// is not passed on (it would read as "no plan" and empty the watch); a
  /// confirmed missing plan is.
  private func pushWatchSchedule() {
    if previewOnly { return }
    #if DEBUG
    if localAcceptanceNamespace != nil { return }
    #endif
    guard let namespace = productNamespace else { return }
    if let failure = data.failures["plan"], failure != "training_not_found" { return }
    var finished = finishedSessionIDs
    if ["completed", "skipped"].contains(execution.string("status")), !execution.string("sessionID").isEmpty {
      finished.insert(execution.string("sessionID"))
    }
    SyncModel.shared.watchSchedule.update(
      plan: data.plan, workouts: data.workouts, finishedSessionIDs: finished, namespace: namespace)
  }
  /// Whether "start training" applies: the server's view (outcome, date,
  /// synced runs), the sessions finished in the App, and the watch ledger's
  /// completions (a run from the watch card, or one not uploaded yet).
  func canStart(_ session: ProductSession) -> Bool {
    if finishedSessionIDs.contains(session.id) { return false }
    if ["completed", "skipped"].contains(execution.string("status")), execution.string("sessionID") == session.id { return false }
    if SyncModel.shared.watchSchedule.isCompleted(session.id, on: session.date) { return false }
    return data.canStart(session)
  }
  private var writeResumeTask: Task<Void, Never>?
  private var regenerationTask: Task<Void, Never>?
  /// Unacknowledged writes are resent by themselves: on every refresh (app
  /// launch and return to foreground) and after a short back-off following a
  /// transient failure. Each command keeps its idempotency key, so a resend
  /// never duplicates. A conflict is never resent; it waits for the user.
  private func scheduleWriteResume() {
    writeResumeTask?.cancel()
    writeResumeTask = Task { [weak self] in
      for delay in [5.0, 20.0, 60.0] {
        try? await Task.sleep(for: .seconds(delay))
        guard !Task.isCancelled, let self else { return }
        if await self.resumePendingWrites() { return }
      }
    }
  }
  /// Returns true when nothing is left to resend.
  @discardableResult func resumePendingWrites() async -> Bool {
    guard api != nil, !loading else { return false }
    if pendingModelInput != nil, let failure = await retryModelInput(refreshing: false), pendingModelInput == nil {
      // A definitive refusal drops the input; say so instead of losing it silently.
      error = failure
    }
    if let pending, !conflict { _ = await submit(pending) }
    return pendingModelInput == nil && (pending == nil || conflict)
  }
  func reviewConflict() async {
    guard conflict, let journal, let api else { return }
    do {
      let latest = try await api.get("/v2/training/plans/current")
      if let pending, pending.path.contains("/executions/"),
        !execution.string("executionID").isEmpty
      {
        execution = try await api.get("/v2/training/executions/" + execution.string("executionID"))
      }
      try await journal.discardRejected()
      pending = nil
      data.plan = latest
      conflict = false
      error = nil
    } catch { self.error = "最新计划暂不可用，草稿仍保留。" }
  }
  func override(
    session: String, operation: String, path: String = "", value: JSON = .null,
    manual: JSON = .null, target: String = "", observed: String
  ) async -> Bool {
    let plan = data.plan.string("planID")
    var fields: [String: JSON] = [
      "expectedOverrideRevision": data.plan["overrideRevision"], "overrideID": .string(Wire.id()),
      "sessionID": .string(session), "operation": .string(operation),
    ]
    if !path.isEmpty {
      fields["path"] = .string(path)
      fields["value"] = value
    }
    if operation == "move" {
      fields["path"] = .string("date")
      fields["value"] = value
    }
    if operation == "add" { fields["session"] = manual }
    if operation == "revoke" { fields["targetOverrideID"] = .string(target) }
    let cmd =
      command(
        path: "/v2/training/plans/" + plan + "/overrides", fields: fields, observed: observed)
    return await submit(cmd, checkEffective: true)
  }
  /// Plan generation states still on their way to a published version.
  static let generatingStates: Set<String> = ["pending", "queued", "running"]
  /// An adaptive plan lays the rest of the week out again after a user change
  /// or a finished execution. The server queued that generation in the same
  /// transaction as the write, so the plan is "queued" now; the reply only
  /// carries the change merged into the previous version. The state is
  /// recorded and followed here, not by the training list (an edit is usually
  /// made from a session's detail).
  private func expectRegeneration() {
    guard AdaptivePlan(plan: data.plan).isAdaptive else { return }
    if !Self.generatingStates.contains(data.plan.string("generationState")) {
      var plan = data.plan.fields
      plan["generationState"] = .string("queued")
      data.plan = .object(plan)
    }
    followGeneration(restart: true)
  }
  /// Follows a plan generation until its version is published: every 2
  /// seconds, at most 20 times, the plan alone is read again, repainted and
  /// handed to the watch schedule. A write and the training list both ask
  /// for it; one follower serves both.
  func followGeneration(restart: Bool = false) {
    if restart {
      regenerationTask?.cancel()
      regenerationTask = nil
    }
    guard regenerationTask == nil else { return }
    regenerationTask = Task { [weak self] in
      for _ in 0..<20 {
        try? await Task.sleep(for: .seconds(2))
        guard !Task.isCancelled, let self,
          ProductModel.generatingStates.contains(self.data.plan.string("generationState"))
        else { break }
        await self.refreshPlan()
      }
      if !Task.isCancelled { self?.regenerationTask = nil }
    }
  }
  /// Reads the plan again without the shared `loading` flag, which drives the
  /// home spinner and makes `submit()` / `refresh()` bail out: following a
  /// generation must not grey out the editor or drop the user's next change.
  /// A write in flight or waiting wins; a reply older than the plan on screen
  /// is ignored.
  private func refreshPlan() async {
    guard !previewOnly, let api, !loading, pending == nil,
      let latest = try? await api.get("/v2/training/plans/current"),
      !Task.isCancelled, !loading, pending == nil,
      latest.string("planID") != data.plan.string("planID")
        || (latest["effective"].number("version") ?? 0) >= (data.effective.number("version") ?? 0)
    else { return }
    data.plan = latest
    data.failures["plan"] = nil
    if cacheRestored, !ProductLoadFailures.needsRetry(data.failures) { saveHomeCache(data) }
    pushWatchSchedule()
  }
  func start(_ session: ProductSession, effective: JSON) async -> Bool {
    await submit(
      command(
        path: "/v2/training/executions",
        fields: [
          "executionID": .string(Wire.id()), "planID": effective["planID"],
          "effectiveVersionID": effective["effectiveVersionID"], "sessionID": .string(session.id),
        ]))
  }
  func changeExecution(_ operation: String, workout: String = "") async {
    let id = execution.string("executionID")
    guard !id.isEmpty else { return }
    var fields: [String: JSON] = [
      "expectedRevision": execution["revision"], "operation": .string(operation),
    ]
    if !workout.isEmpty { fields["workoutID"] = .string(workout) }
    _ = await submit(
      command(path: "/v2/training/executions/" + id + "/changes", fields: fields))
  }
  func refreshExecution() async {
    guard let api else { return }
    do {
      execution = try await api.get("/v2/training/executions/" + execution.string("executionID"))
    } catch { self.error = "训练记录暂不可用" }
  }
  func recalculate() async {
    let p = data.plan
    _ = await submit(
      command(
        path: "/v2/training/plans/" + p.string("planID") + "/changes",
        fields: [
          "operation": .string("recalculate"), "expectedConfigRevision": p["configRevision"],
        ]))
    await refresh()
  }
}

struct VO2SourceOption: Equatable {
  var sourceEpoch: String, bundleIdentifier: String, productType: String, latestDate: String, samples: Int
}
