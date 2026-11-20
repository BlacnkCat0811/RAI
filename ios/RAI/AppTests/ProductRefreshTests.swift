import Foundation
import ProductCore
import SyncCore
import Synchronization
import XCTest
@testable import RAI

final class ProductRefreshTests: XCTestCase {
    @MainActor func testForegroundRefreshDoesNotReenterWhileResendingModelInput() async throws {
        let config = URLSessionConfiguration.ephemeral
        config.protocolClasses = [ProductRefreshReplies.self]
        let session = URLSession(configuration: config)
        defer {
            session.invalidateAndCancel()
            ProductRefreshReplies.state.withLock { $0 = .init() }
        }

        let files = FileManager.default
        let namespace = UUID()
        let name = "local-acceptance-" + namespace.uuidString.lowercased()
        let directory = try files.url(for: .applicationSupportDirectory, in: .userDomainMask,
            appropriateFor: nil, create: true).appendingPathComponent("RAIV2Product").appendingPathComponent(name)
        defer { try? files.removeItem(at: directory) }
        let journal = try ProductJournal(directory: directory)
        let command = ProductCommand(path: ProductRefreshReplies.writePath,
            body: .object(["id": .string(ProductRefreshReplies.inputID)]))
        _ = try await journal.stageModelInput(command)

        let collector = Wire.id(), dataset = Wire.id()
        let secret = ClientConfiguration.Secret(configuration: .init(baseURL: URL(string: "https://synthetic.invalid")!,
            collectorEpoch: collector), token: "synthetic")
        let hello: JSON = .object(["collectorEpoch": .string(collector), "datasetID": .string(dataset)])
        let model = ProductModel()
        try await model.configureLocalAcceptance(secret: secret, namespace: namespace, hello: hello,
            expectedDatasetSHA256: Wire.hash(Data(dataset.utf8)), session: session)
        model.fieldTestGuideNextAttempt = .distantFuture
        XCTAssertEqual(model.pendingModelInput, command)

        let initial = Task { await model.refresh() }
        defer { initial.cancel() }
        for _ in 0..<500 {
            if ProductRefreshReplies.state.withLock({ $0.heldWrite != nil }) { break }
            try await Task.sleep(for: .milliseconds(10))
        }
        let heldWrite = try XCTUnwrap(ProductRefreshReplies.state.withLock { $0.heldWrite })

        await model.sceneBecameActive(lastUploadAt: nil)
        XCTAssertEqual(ProductRefreshReplies.requestPaths, [ProductRefreshReplies.writePath])
        await model.reconnect()
        XCTAssertTrue(model.configured)

        heldWrite.finish()
        await initial.value
        XCTAssertNil(model.pendingModelInput)
        XCTAssertEqual(model.statisticsRevision, 1)
        let reads = ["/v2/analysis/athlete", "/v2/product/overview", "/v2/training/plans/current", "/v2/workouts"]
        XCTAssertEqual(ProductRefreshReplies.requestPaths.sorted(), ([command.path] + reads).sorted())

        await model.refresh()
        XCTAssertEqual(model.statisticsRevision, 2)
        XCTAssertEqual(ProductRefreshReplies.requestPaths.sorted(), ([command.path] + reads + reads).sorted())
    }
}

private final class ProductRefreshReplies: URLProtocol, @unchecked Sendable {
    struct State {
        var paths: [String] = []
        var heldWrite: ProductRefreshReplies?
    }
    static let state = Mutex(State())
    static let writePath = "/v2/model-inputs/sleep-targets"
    static let inputID = "synthetic-input"
    static var requestPaths: [String] { state.withLock { $0.paths } }

    override class func canInit(with request: URLRequest) -> Bool { true }
    override class func canonicalRequest(for request: URLRequest) -> URLRequest { request }

    override func startLoading() {
        let path = request.url!.path
        let hold = Self.state.withLock { state in
            let hold = path == Self.writePath && !state.paths.contains(path)
            state.paths.append(path)
            if hold { state.heldWrite = self }
            return hold
        }
        if !hold { finish() }
    }

    override func stopLoading() {}

    func finish() {
        let url = request.url!
        let status: Int
        let body: String
        switch url.path {
        case Self.writePath:
            status = 200
            body = "{\"inputID\":\"\(Self.inputID)\",\"contentSHA256\":\"synthetic\"}"
        case "/v2/analysis/athlete":
            status = 404
            body = "{\"code\":\"not_product_activated\"}"
        default:
            status = 200
            body = "{}"
        }
        client?.urlProtocol(self, didReceive: HTTPURLResponse(url: url, statusCode: status, httpVersion: nil,
            headerFields: ["Content-Type": "application/json"])!, cacheStoragePolicy: .notAllowed)
        client?.urlProtocol(self, didLoad: Data(body.utf8))
        client?.urlProtocolDidFinishLoading(self)
    }
}
