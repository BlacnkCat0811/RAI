import Foundation
import ProductCore
import SyncCore
import Synchronization
import Testing

private final class AthleteRetryProtocol: URLProtocol, @unchecked Sendable {
  struct Reply: Sendable {
    var status: Int = 200
    var body = Data("{}".utf8)
    var error: URLError.Code?
    var retryAfter: String?
  }
  struct State: Sendable {
    var replies: [Reply] = []
    var requests: [String] = []
  }
  static let state = Mutex(State())
  override class func canInit(with request: URLRequest) -> Bool { true }
  override class func canonicalRequest(for request: URLRequest) -> URLRequest { request }
  override func startLoading() {
    let reply = Self.state.withLock { state in
      state.requests.append(request.url!.path)
      guard request.url!.path == "/v2/analysis/athlete" else { return Reply() }
      return state.replies.count > 1 ? state.replies.removeFirst() : state.replies[0]
    }
    if let error = reply.error {
      client?.urlProtocol(self, didFailWithError: URLError(error))
      return
    }
    var headers = ["Content-Type": "application/json"]
    if let retryAfter = reply.retryAfter { headers["Retry-After"] = retryAfter }
    client?.urlProtocol(self, didReceive: HTTPURLResponse(url: request.url!, statusCode: reply.status, httpVersion: nil, headerFields: headers)!, cacheStoragePolicy: .notAllowed)
    client?.urlProtocol(self, didLoad: reply.body)
    client?.urlProtocolDidFinishLoading(self)
  }
  override func stopLoading() {}
}

@Suite(.serialized) struct AthleteRetryTests {
  private func api(_ replies: [AthleteRetryProtocol.Reply]) -> ProductAPI {
    AthleteRetryProtocol.state.withLock { $0 = .init(replies: replies) }
    let config = URLSessionConfiguration.ephemeral
    config.protocolClasses = [AthleteRetryProtocol.self]
    return ProductAPI(client: RAIAPIClient(baseURL: URL(string: "https://synthetic.invalid")!, token: "synthetic", session: URLSession(configuration: config)))
  }
  private func fixture() throws -> Data {
    try Data(contentsOf: #require(Bundle.module.resourceURL?.appendingPathComponent("Fixtures/AthleteModel/full.json")))
  }
  private var athleteRequests: Int {
    AthleteRetryProtocol.state.withLock { $0.requests.filter { $0 == "/v2/analysis/athlete" }.count }
  }

  @Test func transientFailureThenSuccessClearsOldFailure() async throws {
    var old = ProductSnapshot()
    old.athlete = try JSONDecoder().decode(AthleteModelSnapshot.self, from: fixture())
    old.failures["athlete"] = "athlete_model_unavailable"
    let loaded = await api([.init(status: 503, body: Data(#"{"code":"athlete_model_unavailable"}"#.utf8)), .init(body: try fixture())]).load()
    let merged = loaded.keepingLastGood(from: old)
    #expect(merged.athlete != nil)
    #expect(!merged.athleteRefreshFailed)
    #expect(athleteRequests == 2)
  }

  @Test func requestTimeoutRetriesSnapshotRead() async throws {
    let snapshot = try await api([.init(error: .timedOut), .init(body: try fixture())]).athleteSnapshot()
    #expect(snapshot.supportsPresentation)
    #expect(athleteRequests == 2)
  }

  @Test func exhaustedRetriesKeepLastGoodAndReportFailure() async throws {
    var old = ProductSnapshot()
    old.athlete = try JSONDecoder().decode(AthleteModelSnapshot.self, from: fixture())
    let loaded = await api([.init(status: 503, body: Data(#"{"code":"athlete_model_unavailable"}"#.utf8))]).load()
    let merged = loaded.keepingLastGood(from: old)
    #expect(athleteRequests == 3)
    #expect(merged.athlete == old.athlete)
    #expect(merged.failures["athlete"] == "athlete_model_unavailable")
    #expect(merged.athleteRefreshFailed)
  }

  @Test func permanentFailureAndMalformedSuccessDoNotRetry() async throws {
    for reply in [AthleteRetryProtocol.Reply(status: 401), .init(status: 409), .init(status: 422), .init(), .init(status: 503, retryAfter: "60")] {
      _ = await api([reply]).load()
      #expect(athleteRequests == 1)
    }
  }

  @Test func writesDoNotRetryServiceUnavailable() async throws {
    let client = api([.init()])
    // This protocol returns 200 for other paths; using the same athlete URL
    // with POST verifies the method guard, independent of endpoint behavior.
    AthleteRetryProtocol.state.withLock { $0.replies = [.init(status: 503)] }
    do {
      _ = try await client.sendModelInput(path: "/v2/analysis/athlete", body: .object([:]))
      Issue.record("expected service unavailable")
    } catch let error as UploadError {
      #expect(error.status == 503)
    }
    #expect(athleteRequests == 1)
  }

  @Test func longRateLimitReturnsFailureToRefreshWithoutRetrying() async {
    let loaded = await api([.init(status: 429, body: Data(#"{"code":"device_rate_exceeded"}"#.utf8), retryAfter: "300")]).load()
    #expect(loaded.failures["athlete"] == "device_rate_exceeded")
    #expect(ProductLoadFailures.needsRetry(loaded.failures))
    #expect(athleteRequests == 1)
  }

  @Test(arguments: [429, 503]) func cancellationStopsBackoff(status: Int) async throws {
    let client = api([.init(status: status, retryAfter: status == 429 ? "30" : nil)])
    let task = Task { try await client.athleteSnapshot() }
    for _ in 0..<100 {
      if athleteRequests > 0 { break }
      try await Task.sleep(for: .milliseconds(5))
    }
    #expect(athleteRequests == 1)
    task.cancel()
    do {
      _ = try await task.value
      Issue.record("cancelled backoff returned a result")
    } catch is CancellationError {} catch {
      Issue.record("unexpected cancellation error type")
    }
    #expect(athleteRequests == 1)
  }
}
