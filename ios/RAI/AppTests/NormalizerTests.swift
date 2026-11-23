import XCTest
import ObjectiveC
import Security
import HealthKit
import SyncCore
import Synchronization
import ProductCore
import SwiftUI
@testable import RAI

final class NormalizerTests: XCTestCase {
    func testBlockedWorkoutMetadataDiagnosticsRedactKeysAndValues() throws {
        let key = "synthetic.private.metadata.key", value = "synthetic-private-value"
        let workout = HKWorkout(activityType: .running, start: Date(), end: Date(), duration: 0,
            totalEnergyBurned: nil, totalDistance: nil, metadata: [key: value])
        XCTAssertThrowsError(try Normalizer.integrityEvent(workout))
        let report = WorkoutInspection.blockedMetadataShape(workout)
        let text = String(decoding: try report.data(), as: UTF8.self)
        XCTAssertEqual(report["unsupportedFieldCount"], .int(1))
        XCTAssertTrue(text.contains(WorkoutInspection.fingerprint(key)))
        XCTAssertFalse(text.contains(key)); XCTAssertFalse(text.contains(value))
        XCTAssertFalse(text.contains(workout.uuid.uuidString.lowercased()))
    }
    func testR1CanonicalQuantityIdentitySurvivesNativeUnitConversionAndPersistence() throws {
        let type = HKQuantityTypeIdentifier.distanceWalkingRunning.rawValue
        let kilometers = try Normalizer.quantity(HKQuantity(unit: .meterUnit(with: .kilo), doubleValue: 0.042), type: type)
        let meters = try Normalizer.quantity(HKQuantity(unit: .meter(), doubleValue: 42), type: type)
        let persisted = try JSON.decode(kilometers.data())
        XCTAssertNotEqual(persisted, meters)
        XCTAssertEqual(try persisted.data(), try meters.data())
        for value in [Double.nan, .infinity, -.infinity] {
            XCTAssertThrowsError(try Normalizer.quantity(HKQuantity(unit: .meter(), doubleValue: value), type: type))
        }
    }
    func testM7SharedProductGoldenContract() throws {
        guard let path = ProcessInfo.processInfo.environment["RAI_M7_GOLDEN_DIR"] else {
            throw XCTSkip("M7 shared golden requires explicit synthetic test runner")
        }
        let root = URL(fileURLWithPath: path)
        let files = try FileManager.default.contentsOfDirectory(at: root, includingPropertiesForKeys: nil).filter { $0.pathExtension == "json" }
        XCTAssertEqual(files.count, 11)
        for file in files {
            let snapshot = try JSONDecoder().decode(AthleteModelSnapshot.self, from: Data(contentsOf: file))
            XCTAssertEqual(snapshot.schemaVersion, "rai.athlete_model/1")
            XCTAssertEqual(snapshot, try JSONDecoder().decode(AthleteModelSnapshot.self, from: JSONEncoder().encode(snapshot)))
            if file.lastPathComponent == "new_user.json" {
                XCTAssertNil(snapshot.runningAbility.value)
                XCTAssertNil(snapshot.trainingReadiness.value)
            }
            if file.lastPathComponent == "future_unknown.json" {
                XCTAssertEqual(snapshot.runningAbility.envelope.presentationState.rawValue, "limited")
                XCTAssertNil(snapshot.runningAbility.presentationValue)
            }
        }
    }
    func testHeartRateUsesCountPerMinute() throws {
        let q = HKQuantity(unit: .count().unitDivided(by: .minute()), doubleValue: 120)
        let value = try Normalizer.quantity(q, type: HKQuantityTypeIdentifier.heartRate.rawValue)
        XCTAssertEqual(value["unit"], .string("count/min")); XCTAssertEqual(value["value"], .number(120))
    }
    func testDistanceConvertsKilometersToMeters() throws {
        let q = HKQuantity(unit: .meterUnit(with: .kilo), doubleValue: 5)
        let value = try Normalizer.quantity(q, type: HKQuantityTypeIdentifier.distanceWalkingRunning.rawValue)
        XCTAssertEqual(value["unit"], .string("m")); XCTAssertEqual(value["value"], .number(5000))
    }
    func testEnergyConvertsJoulesToKilocalories() throws {
        let q = HKQuantity(unit: .joule(), doubleValue: 4184)
        let value = try Normalizer.quantity(q, type: HKQuantityTypeIdentifier.activeEnergyBurned.rawValue)
        if case .number(let actual) = value["value"] { XCTAssertEqual(actual, 1, accuracy: 0.00001) }
        else { XCTFail("Missing value") }
        XCTAssertEqual(value["unit"], .string("kcal"))
    }
    func testIncompatibleUnitRefused() {
        XCTAssertThrowsError(try Normalizer.quantity(HKQuantity(unit: .meter(), doubleValue: 5), type: HKQuantityTypeIdentifier.heartRate.rawValue))
    }
    func testSpeedConvertsKilometersPerHour() throws {
        let q = HKQuantity(unit: .meterUnit(with: .kilo).unitDivided(by: .hour()), doubleValue: 10.8)
        let value = try Normalizer.quantity(q, type: HKQuantityTypeIdentifier.runningSpeed.rawValue)
        if case .number(let actual) = value["value"] { XCTAssertEqual(actual, 3, accuracy: 0.000001) }
        else { XCTFail("Missing value") }; XCTAssertEqual(value["unit"], .string("m/s"))
    }
    func testPowerRemainsWatts() throws {
        let value = try Normalizer.quantity(HKQuantity(unit: .watt(), doubleValue: 200), type: HKQuantityTypeIdentifier.runningPower.rawValue)
        XCTAssertEqual(value["value"], .number(200)); XCTAssertEqual(value["unit"], .string("W"))
    }
    func testGroundContactTimeConvertsSecondsToMilliseconds() throws {
        let value = try Normalizer.quantity(HKQuantity(unit: .second(), doubleValue: 0.25), type: HKQuantityTypeIdentifier.runningGroundContactTime.rawValue)
        XCTAssertEqual(value["unit"], .string("ms"))
        XCTAssertEqual(value["value"], .number(250))
        XCTAssertThrowsError(try Normalizer.quantity(HKQuantity(unit: .meter(), doubleValue: 1), type: HKQuantityTypeIdentifier.runningGroundContactTime.rawValue))
    }
    func testRunningDynamicsLengthsUseMeters() throws {
        for type in [HKQuantityTypeIdentifier.runningStrideLength, .runningVerticalOscillation] {
            let value = try Normalizer.quantity(HKQuantity(unit: .meterUnit(with: .centi), doubleValue: 8), type: type.rawValue)
            XCTAssertEqual(value["unit"], .string("m"))
            if case .number(let actual) = value["value"] { XCTAssertEqual(actual, 0.08, accuracy: 0.000000001) }
            else { XCTFail("Missing running dynamics value") }
            XCTAssertThrowsError(try Normalizer.quantity(HKQuantity(unit: .second(), doubleValue: 1), type: type.rawValue))
        }
    }
    func testWorkoutInspectionMetadataOmitsValues() throws {
        let data = try WorkoutInspection.metadata(["synthetic_private_note": "DO_NOT_EXPORT_SYNTHETIC_VALUE", HKMetadataKeyWeatherTemperature: HKQuantity(unit: .degreeCelsius(), doubleValue: 23)]).data()
        let text = String(decoding: data, as: UTF8.self)
        XCTAssertTrue(text.contains("synthetic_private_note"))
        XCTAssertTrue(text.contains("quantity"))
        XCTAssertFalse(text.contains("DO_NOT_EXPORT_SYNTHETIC_VALUE"))
        XCTAssertFalse(text.contains("23"))
    }
    func testInspectedWorkoutMetadataQuantitiesArePreserved() throws {
        let mets = HKUnit.kilocalorie().unitDivided(by: .gramUnit(with: .kilo).unitMultiplied(by: .hour()))
        let value = try XCTUnwrap(Normalizer.workoutMetadata([
            HKMetadataKeyTimeZone: "Asia/Shanghai", HKMetadataKeyIndoorWorkout: false,
            HKMetadataKeyAverageMETs: HKQuantity(unit: mets, doubleValue: 8),
            HKMetadataKeyElevationAscended: HKQuantity(unit: .meterUnit(with: .kilo), doubleValue: 0.1),
            HKMetadataKeyElevationDescended: HKQuantity(unit: .meter(), doubleValue: 55),
            HKMetadataKeyWeatherHumidity: HKQuantity(unit: .percent(), doubleValue: 0.6),
            HKMetadataKeyWeatherTemperature: HKQuantity(unit: .degreeFahrenheit(), doubleValue: 68),
            HKMetadataKeyAverageSpeed: HKQuantity(unit: .meter().unitDivided(by: .second()), doubleValue: 3.2),
            HKMetadataKeyMaximumSpeed: HKQuantity(unit: .meterUnit(with: .kilo).unitDivided(by: .hour()), doubleValue: 14.4),
        ]))
        XCTAssertEqual(value.fields.count, 9)
        XCTAssertEqual(value[HKMetadataKeyAverageMETs]["unit"], .string("kcal/(kg*hr)"))
        XCTAssertEqual(value[HKMetadataKeyElevationAscended]["value"], .number(100))
        XCTAssertEqual(value[HKMetadataKeyElevationDescended]["value"], .number(55))
        XCTAssertEqual(value[HKMetadataKeyAverageSpeed]["unit"], .string("m/s"))
        if case .number(let maximumSpeed) = value[HKMetadataKeyMaximumSpeed]["value"] { XCTAssertEqual(maximumSpeed, 4, accuracy: 0.00000001) }
        else { XCTFail("Source maximum speed missing") }
        XCTAssertEqual(value[HKMetadataKeyWeatherHumidity]["value"], .number(0.6))
        if case .number(let temperature) = value[HKMetadataKeyWeatherTemperature]["value"] { XCTAssertEqual(temperature, 20, accuracy: 0.00000001) }
        else { XCTFail("Source temperature missing") }
        XCTAssertThrowsError(try Normalizer.workoutMetadata(["unsupported_synthetic_key": 1]))
        XCTAssertThrowsError(try Normalizer.workoutMetadata(["unsupported_object_key": ["nested": 1]]))
        XCTAssertThrowsError(try Normalizer.workoutMetadata([HKMetadataKeyWeatherTemperature: HKQuantity(unit: .meter(), doubleValue: 1)]))
        XCTAssertEqual(HealthKitClient.quantityTypes.count, 10)
    }
    func testMetadataIsExplicitAllowlist() throws {
        let value = try Normalizer.metadata([HKMetadataKeyIndoorWorkout: true, HKMetadataKeyHeartRateMotionContext: NSNumber(value: 2), "private_unknown": "synthetic"])
        XCTAssertEqual(value?.fields.count, 2)
        XCTAssertEqual(value?[HKMetadataKeyHeartRateMotionContext], .int(2))
        XCTAssertEqual(value?["private_unknown"], .null)
    }
    func testSampleSyncMetadataIsPreservedExactly() throws {
        let value = try Normalizer.metadata([HKMetadataKeySyncIdentifier: "synthetic-sync-id",
                                             HKMetadataKeySyncVersion: NSNumber(value: 7.0)])
        XCTAssertEqual(value?[HKMetadataKeySyncIdentifier], .string("synthetic-sync-id"))
        XCTAssertEqual(value?[HKMetadataKeySyncVersion], .int(7))
        XCTAssertThrowsError(try Normalizer.metadata([HKMetadataKeySyncVersion: NSNumber(value: 1.5)]))
        XCTAssertThrowsError(try Normalizer.metadata([HKMetadataKeySyncVersion: NSNumber(value: true)]))
        XCTAssertThrowsError(try Normalizer.metadata([HKMetadataKeySyncIdentifier: ""]))
        XCTAssertThrowsError(try Normalizer.metadata([HKMetadataKeySyncIdentifier: String(repeating: "x", count: 256)]))
    }
    func testHeartRateMetadataIsPreservedWithoutPrivateFields() throws {
        let date = Date(timeIntervalSince1970: 100)
        let sample = HKQuantitySample(type: HKObjectType.quantityType(forIdentifier: .heartRate)!,
                                      quantity: HKQuantity(unit: HKUnit.count().unitDivided(by: .minute()), doubleValue: 120),
                                      start: date, end: date, metadata: [HKMetadataKeyHeartRateMotionContext: NSNumber(value: 2)])
        let event = try Normalizer.integrityEvent(sample)
        XCTAssertEqual(event["metadata"][HKMetadataKeyHeartRateMotionContext], .int(2))
        XCTAssertThrowsError(try Normalizer.integrityEvent(HKQuantitySample(
            type: HKObjectType.quantityType(forIdentifier: .heartRate)!,
            quantity: HKQuantity(unit: HKUnit.count().unitDivided(by: .minute()), doubleValue: 120),
            start: date, end: date, metadata: ["synthetic_private_metadata": "never-upload"])))
    }
    func testCanonicalTimeRetainsMicroseconds() { XCTAssertEqual(Normalizer.us(Date(timeIntervalSince1970: 1.123456)), 1_123_456) }

    func testWorkoutEventIdentityDoesNotCarryClientProvenance() throws {
        let start = Date(timeIntervalSince1970: 1_793_059_200)
        let workout = HKWorkout(activityType: .running, start: start, end: start.addingTimeInterval(60),
                                duration: 60, totalEnergyBurned: nil, totalDistance: nil,
                                metadata: [HKMetadataKeyIndoorWorkout: true])
        let event = try Normalizer.event(workout)
        let metadata = event["metadata"].fields
        XCTAssertEqual(metadata[HKMetadataKeyIndoorWorkout], .bool(true))
        XCTAssertFalse(metadata.keys.contains { $0.hasPrefix("RAI:") })
        XCTAssertTrue(event["workout"] != .null)
    }

    func testWorkoutProvenanceIsASeparateSupplement() {
        let device = HKDevice(name: "Apple Watch", manufacturer: "Apple Inc.", model: "Watch7,1",
                              hardwareVersion: "Watch7,1", firmwareVersion: nil, softwareVersion: "27.2",
                              localIdentifier: nil, udiDeviceIdentifier: nil)
        let fields = Normalizer.workoutProvenance(version: "27.2", productType: "Watch7,1", device: device)
        XCTAssertEqual(fields["RAI:sourceRevisionVersion"], JSON.string("27.2"))
        XCTAssertEqual(fields["RAI:sourceProductType"], JSON.string("Watch7,1"))
        XCTAssertNil(fields["RAI:sourceDeviceName"])
        XCTAssertEqual(fields["RAI:sourceDeviceSoftwareVersion"], JSON.string("27.2"))
        XCTAssertTrue(Normalizer.workoutProvenance(version: nil, productType: nil, device: nil).isEmpty)
    }

    func testConfigurationTrimsCopiedLineEndings() throws {
        let secret = try ClientConfiguration.validatedSecret(baseURL: " https://synthetic.example/\n", collectorEpoch: " 11111111-1111-4111-8111-111111111111\n", token: " synthetic-token\n")
        XCTAssertEqual(secret.configuration.baseURL.absoluteString, "https://synthetic.example/")
        XCTAssertEqual(secret.configuration.collectorEpoch, "11111111-1111-4111-8111-111111111111")
        XCTAssertEqual(secret.token, "synthetic-token")
    }
    func testConfigurationErrorsDoNotExposeInputs() {
        let epoch = "11111111-1111-4111-8111-111111111111"
        for (origin, collector, token, expected) in [
            ("https://synthetic.example/private", epoch, "synthetic-token", "invalid_api_origin"),
            ("https://synthetic.example", "invalid-synthetic-epoch", "synthetic-token", "invalid_collector_epoch"),
            ("https://synthetic.example", epoch, " \n", "missing_device_token"),
            ("https://synthetic.example", epoch, "synthetic token", "device_token_contains_whitespace"),
            ("http://unconfigured.synthetic.example", epoch, "synthetic-token", "http_requires_configured_debug_host"),
        ] {
            XCTAssertThrowsError(try ClientConfiguration.validatedSecret(baseURL: origin, collectorEpoch: collector, token: token)) { error in
                guard case SyncFailure.invalid(let code) = error else { return XCTFail("Expected configuration validation error") }
                XCTAssertEqual(code, expected)
            }
        }
    }
    func testValidatedConnectionSupportsTokenURLAndSeparateFields() throws {
        let fromURL = try ClientConfiguration.validatedConnection(address: " https://synthetic.example/?token=synthetic-tok-1\n")
        XCTAssertEqual(fromURL.baseURL.absoluteString, "https://synthetic.example")
        XCTAssertEqual(fromURL.token, "synthetic-tok-1")

        let fromFragment = try ClientConfiguration.validatedConnection(address: "synthetic.example#token=synthetic-tok-2")
        XCTAssertEqual(fromFragment.baseURL.absoluteString, "https://synthetic.example")
        XCTAssertEqual(fromFragment.token, "synthetic-tok-2")

        let fromConnect = try ClientConfiguration.validatedConnection(address: "rai://connect?url=https%3A%2F%2Fsynthetic.example&token=synthetic-tok-3")
        XCTAssertEqual(fromConnect.baseURL.absoluteString, "https://synthetic.example")
        XCTAssertEqual(fromConnect.token, "synthetic-tok-3")

        let fromFields = try ClientConfiguration.validatedConnection(address: "https://synthetic.example", token: " synthetic-tok-4\n")
        XCTAssertEqual(fromFields.baseURL.absoluteString, "https://synthetic.example")
        XCTAssertEqual(fromFields.token, "synthetic-tok-4")

        XCTAssertThrowsError(try ClientConfiguration.validatedConnection(address: "http://unconfigured.synthetic.example?token=synthetic-tok")) { error in
            guard case SyncFailure.invalid("http_requires_configured_debug_host") = error else {
                return XCTFail("Expected http_requires_configured_debug_host, got \(error)")
            }
        }
    }
}


private final class CoordinatorCounters: Sendable { let reads = Mutex(0); let uploads = Mutex(0) }
private struct NoHealthReads: HealthKitReading {
    let counters: CoordinatorCounters
    func authorize() async throws { counters.reads.withLock { $0 += 1 }; throw SyncFailure.invalid("unexpected_health_read") }
    func read(type: HKSampleType, anchor: Data?, workout: HKWorkout?) async throws -> HealthPage { counters.reads.withLock { $0 += 1 }; throw SyncFailure.invalid("unexpected_health_read") }
    func workout(_ id: String) async throws -> HKWorkout? { counters.reads.withLock { $0 += 1 }; throw SyncFailure.invalid("unexpected_health_read") }
    func route(_ route: HKWorkoutRoute, directory: URL) async throws -> PreparedRoute { counters.reads.withLock { $0 += 1 }; throw SyncFailure.invalid("unexpected_health_read") }
    func series(_ sample: HKQuantitySample, scope: Scope, store: OutboxStore) async throws -> [OutboxOperation] { counters.reads.withLock { $0 += 1 }; throw SyncFailure.invalid("unexpected_health_read") }
}
private final class CoordinatorReplies: URLProtocol, @unchecked Sendable {
    static let identity = Scope(serviceID: "11111111-1111-4111-8111-111111111111", datasetID: "22222222-2222-4222-8222-222222222222", datasetEpoch: "33333333-3333-4333-8333-333333333333", collectorEpoch: "44444444-4444-4444-8444-444444444444")
    override class func canInit(with request: URLRequest) -> Bool { true }
    override class func canonicalRequest(for request: URLRequest) -> URLRequest { request }
    override func startLoading() {
        let handshake = request.url!.path == "/v2/handshake"
        let body: JSON = handshake ? .object(["protocolVersion": .int(3), "serviceID": .string(Self.identity.serviceID),
            "datasetID": .string(Self.identity.datasetID), "datasetEpoch": .string(Self.identity.datasetEpoch),
            "datasetStatus": .string("active"),
            "capabilities": .object(["workoutPayloadVersion": .int(6),
                "workoutUUIDIngestVersion": .int(1), "workoutUUIDIngestAccepting": .bool(true),
                "sampleTypes": .array(HealthKitClient.quantityTypes.map { .string($0.identifier) })])]) : .object(["code": .string("workout_ingest_not_found")])
        client?.urlProtocol(self, didReceive: HTTPURLResponse(url: request.url!, statusCode: handshake ? 200 : 404, httpVersion: nil, headerFields: ["Content-Type": "application/json"])!, cacheStoragePolicy: .notAllowed)
        client?.urlProtocol(self, didLoad: try! body.data()); client?.urlProtocolDidFinishLoading(self)
    }
    override func stopLoading() {}
}
private struct BrokenACKUploader: FileUploader {
    let counters: CoordinatorCounters
    func upload(_ request: URLRequest, file: URL, identity: String) async throws -> (Data, Int, TimeInterval?) { counters.uploads.withLock { $0 += 1 }; return (Data(), 200, nil) }
    func response(_ request: URLRequest, file: URL, identity: String) async throws -> UploadResponse {
        counters.uploads.withLock { $0 += 1 }; return UploadResponse(data: Data(), status: 200, contentType: "application/json")
    }
}
final class WorkoutCoordinatorReliabilityTests: XCTestCase {
    @MainActor
    func testLeavingListAndDetailPagesDoesNotCancelTheUpload() async {
        for showingDetail in [false, true] {
            let scheduler = ForegroundSyncScheduler(), model = SyncModel(workoutScheduler: scheduler)
            let id = Wire.id()
            let workout = HealthWorkoutSummary(id: id, start: Date(), end: Date(), durationS: 60,
                distanceM: nil, averageHeartRate: nil, isIndoor: true, activityType: 37,
                sourceName: "Apple Watch", deviceName: "Watch", sourceClassification: "apple_watch",
                sourceOutcome: WorkoutSourcePolicy.eligible)
            model.workouts = [workout]
            let appeared = expectation(description: "upload page appeared")
            let disappeared = expectation(description: "upload page disappeared")
            let content: AnyView = showingDetail
                ? AnyView(WorkoutSyncDetail(model: model, workout: workout))
                : AnyView(WorkoutSyncView(model: model))
            let host = UIHostingController(rootView: AnyView(content
                .onAppear { appeared.fulfill() }.onDisappear { disappeared.fulfill() }))
            let window = UIWindow(frame: UIScreen.main.bounds)
            window.rootViewController = host
            window.makeKeyAndVisible()
            await fulfillment(of: [appeared], timeout: 3)

            // Hold the scheduler so the round cannot finish before the page goes.
            let pause = UploadPagePause()
            let (started, signal) = AsyncStream<Void>.makeStream()
            scheduler.startAutomatic { signal.yield(()); await pause.wait() }
            for await _ in started { break }
            model.syncWorkouts([id])
            host.rootView = AnyView(EmptyView())
            await fulfillment(of: [disappeared], timeout: 3)
            // The upload belongs to the model, not to the page.
            XCTAssertNil(model.workoutResults[id]?.errorCode)
            XCTAssertNil(model.batch?.finishedAt)
            XCTAssertEqual(scheduler.mode, .manual)
            // Only the explicit cancel button stops it.
            model.cancelWorkoutSync()
            await pause.release()
            await scheduler.waitForCompletion()
            window.isHidden = true
            window.rootViewController = nil
            XCTAssertEqual(model.workoutResults[id]?.errorCode, "interrupted")
            XCTAssertEqual(scheduler.mode, .idle)
        }
    }

    /// First copy committed, later copy rejected: the run reads "已上传" with a
    /// note. A rejection without an import is still an upload failure.
    @MainActor
    func testRemoteStatusesReadTheWholeWorkout() {
        let model = SyncModel(workoutScheduler: ForegroundSyncScheduler())
        let supplement = Wire.id(), refused = Wire.id()
        let at = Date(timeIntervalSince1970: 1_800_000_000)
        model.applyRemoteStatuses([
            supplement: WorkoutRemoteStatus(workoutID: supplement, state: .rejected, imported: true, acceptedAt: at,
                                            errorCode: "workout_identity_conflict"),
            refused: WorkoutRemoteStatus(workoutID: refused, state: .rejected, errorCode: "workout_identity_conflict"),
        ])
        XCTAssertEqual(model.workoutResults[supplement]?.state, .succeeded)
        XCTAssertEqual(model.workoutResults[supplement]?.acceptedAt, at)
        XCTAssertEqual(model.workoutResults[supplement]?.reason, "补传的数据未能合并，已上传的内容不受影响")
        XCTAssertEqual(model.workoutResults[refused]?.state, .failed)
        XCTAssertEqual(model.workoutResults[refused]?.reason, "服务器已有这条跑步的不同内容")

        // A later answer for the same run clears the note once a copy commits.
        model.applyRemoteStatuses([supplement: WorkoutRemoteStatus(workoutID: supplement, state: .committed,
                                                                  imported: true, acceptedAt: at)])
        XCTAssertEqual(model.workoutResults[supplement]?.state, .succeeded)
        XCTAssertNil(model.workoutResults[supplement]?.reason)
    }

    @MainActor
    func testExplicitCancelPreservesSuccessAndMarksTheRestInterrupted() async {
        let scheduler = ForegroundSyncScheduler(), model = SyncModel(workoutScheduler: scheduler)
        let ids = [Wire.id(), Wire.id(), Wire.id()]
        model.workouts = ids.map { id in
            HealthWorkoutSummary(id: id, start: Date(), end: Date(), durationS: 60,
                                 distanceM: nil, averageHeartRate: nil, isIndoor: true,
                                 activityType: 37, sourceName: "Apple Watch", deviceName: "Watch",
                                 sourceClassification: "apple_watch", sourceOutcome: WorkoutSourcePolicy.eligible)
        }
        model.syncWorkouts(ids)
        model.workoutResults[ids[0]] = WorkoutUploadResult(state: .succeeded, acceptedAt: Date())
        XCTAssertNil(model.batch?.finishedAt)
        XCTAssertEqual(scheduler.mode, .manual)
        model.cancelWorkoutSync()
        await scheduler.waitForCompletion()
        XCTAssertEqual(ids.map { model.workoutResults[$0]?.state }, [.succeeded, .failed, .failed])
        XCTAssertEqual(model.selected, Set(ids.dropFirst()))
        XCTAssertNotNil(model.batch?.finishedAt)
        XCTAssertEqual(model.status, "本次上传已中断；上传成功 1 条，上传失败 2 条")
        XCTAssertEqual(scheduler.mode, .idle)
    }

    @MainActor
    func testBackgroundDoesNotCancelARunningUpload() async {
        let scheduler = ForegroundSyncScheduler(), model = SyncModel(workoutScheduler: scheduler)
        let id = Wire.id()
        model.workouts = [HealthWorkoutSummary(id: id, start: Date(), end: Date(), durationS: 60,
                                              distanceM: nil, averageHeartRate: nil, isIndoor: true,
                                              activityType: 37, sourceName: "Apple Watch", deviceName: "Watch",
                                              sourceClassification: "apple_watch", sourceOutcome: WorkoutSourcePolicy.eligible)]
        model.syncWorkouts([id])
        model.suspendForegroundWork()
        await scheduler.waitForCompletion()
        // The round ran to its own end (this model has no session, so it fails
        // for that reason) instead of being cut off as "interrupted".
        XCTAssertEqual(model.workoutResults[id]?.state, .failed)
        XCTAssertNotEqual(model.workoutResults[id]?.errorCode, "interrupted")
        XCTAssertNotNil(model.batch?.finishedAt)
    }

    @MainActor
    func testWorkoutSyncRunsBesideDailyWorkAndReservesSelectionImmediately() async {
        let daily = ForegroundSyncScheduler(), workout = ForegroundSyncScheduler()
        let model = SyncModel(syncScheduler: daily, workoutScheduler: workout)
        let (started, continuation) = AsyncStream<Void>.makeStream()
        var stopped = false
        daily.startAutomatic {
            continuation.yield(())
            do { try await Task.sleep(for: .seconds(3600)) } catch { stopped = true }
        }
        for await _ in started { break }
        XCTAssertTrue(model.busy)
        // A daily round in flight holds back neither the list nor an upload.
        XCTAssertFalse(model.workoutBusy)
        XCTAssertTrue(model.canStartWorkoutSync)
        let id = Wire.id()
        model.workouts = [HealthWorkoutSummary(id: id, start: Date(), end: Date(), durationS: 60,
                                              distanceM: nil, averageHeartRate: nil, isIndoor: true,
                                              activityType: 37, sourceName: "Apple Watch", deviceName: "Watch",
                                              sourceClassification: "apple_watch", sourceOutcome: WorkoutSourcePolicy.eligible)]
        // Hold the Workout lane so the round is still running when checked.
        let pause = UploadPagePause()
        workout.startAutomatic { await pause.wait() }
        model.syncWorkouts([id])
        XCTAssertEqual(workout.mode, .manual)
        XCTAssertEqual(model.workoutResults[id]?.state, .pending)
        XCTAssertFalse(model.canStartWorkoutSync)
        // The daily round keeps going and can still be driven by the user.
        XCTAssertEqual(daily.mode, .automatic)
        XCTAssertFalse(stopped)
        XCTAssertTrue(model.canStartDailySync)
        // The round has no synthetic session; cancel it so this test never
        // depends on the simulator's persisted app state or a network read.
        model.cancelWorkoutSync()
        await pause.release()
        await workout.waitForCompletion()
        XCTAssertFalse(stopped)
        XCTAssertTrue(model.canStartWorkoutSync)
        XCTAssertTrue(model.busy)
        daily.cancel()
        await daily.waitForCompletion()
        XCTAssertTrue(stopped)
        XCTAssertFalse(model.busy)
    }

}

private actor UploadPagePause {
    private var released = false
    private var waiter: CheckedContinuation<Void, Never>?
    func wait() async {
        if !released { await withCheckedContinuation { waiter = $0 } }
    }
    func release() {
        released = true
        waiter?.resume()
        waiter = nil
    }
}

private actor SyntheticAnchoredHealth: HealthKitReading {
    let value: HKWorkout
    let quantity: HKQuantitySample
    private(set) var calls: [String: Int] = [:]
    init() {
        let start = Date(timeIntervalSince1970: 1_793_059_200)
        value = HKWorkout(activityType: .running, start: start, end: start.addingTimeInterval(60), duration: 60,
                          totalEnergyBurned: nil, totalDistance: nil, metadata: [HKMetadataKeyIndoorWorkout: true])
        quantity = HKQuantitySample(type: HKObjectType.quantityType(forIdentifier: .heartRate)!, quantity: HKQuantity(unit: HKUnit.count().unitDivided(by: .minute()), doubleValue: 1), start: start, end: start)
        // These discovery tests describe a visible native running Workout. The
        // frozen source policy now runs before any child read, so the synthetic
        // record carries a real Apple Watch descriptor instead of an unresolved
        // one: an undecidable source would correctly skip detailed collection.
        let source = class_createInstance(HKSource.self, 0) as! HKSource
        source.setValue("com.apple.health", forKey: "bundleIdentifier"); source.setValue("Synthetic", forKey: "name")
        let revision = HKSourceRevision(source: source, version: "synthetic", productType: "Watch7,1", operatingSystemVersion: OperatingSystemVersion(majorVersion: 26, minorVersion: 0, patchVersion: 0))
        value.setValue(revision, forKey: "sourceRevision"); quantity.setValue(revision, forKey: "sourceRevision")
    }
    func authorize() async throws { }
    func workout(_ id: String) async throws -> HKWorkout? { value }
    func readWorkout(id: String, anchor: Data?) async throws -> HealthPage {
        calls["workout", default: 0] += 1
        return HealthPage(samples: anchor == nil ? [value] : [], deleted: [], anchor: Data([1]), limit: 25)
    }
    func read(type: HKSampleType, anchor: Data?, workout: HKWorkout?) async throws -> HealthPage {
        calls[type.identifier, default: 0] += 1
        let samples: [HKSample]
        if type == HKObjectType.workoutType() { samples = anchor == nil ? [value] : [] }
        else { samples = type.identifier == quantity.sampleType.identifier && anchor == nil ? [quantity] : [] }
        return HealthPage(samples: samples, deleted: [], anchor: Data([2]), limit: 1000)
    }
    func route(_ route: HKWorkoutRoute, directory: URL) async throws -> PreparedRoute { throw SyncFailure.invalid("unused") }
    func series(_ sample: HKQuantitySample, scope: Scope, store: OutboxStore) async throws -> [OutboxOperation] { throw SyncFailure.invalid("unused") }
}

final class Phase3HealthKitIntegrityTests: XCTestCase {
    func testDeviceIdentifiersAndUnreviewedMetadataStayLocal() throws {
        let date = Date(timeIntervalSince1970: 100)
        let device = HKDevice(name: "synthetic-private-device-name", manufacturer: "Apple Inc.", model: "Watch", hardwareVersion: "Watch7,1", firmwareVersion: "1", softwareVersion: "1", localIdentifier: "synthetic-private-local", udiDeviceIdentifier: "synthetic-private-udi")
        let sample = HKQuantitySample(type: HKObjectType.quantityType(forIdentifier: .heartRate)!, quantity: HKQuantity(unit: HKUnit.count().unitDivided(by: .minute()), doubleValue: 1), start: date, end: date, device: device, metadata: nil)
        let text = String(decoding: try Normalizer.source(sample).data(), as: UTF8.self)
        XCTAssertFalse(text.contains("synthetic-private"))
        XCTAssertTrue(text.contains("firmwareVersion"))
        let workout = HKWorkout(activityType: .running, start: date, end: date, duration: 0, totalEnergyBurned: nil, totalDistance: nil, metadata: ["synthetic_private_metadata": "never-upload"])
        XCTAssertThrowsError(try Normalizer.integrityEvent(workout))
        let partial = try Normalizer.integrityEvent(HKWorkout(activityType: .running, start: date, end: date, duration: 0, totalEnergyBurned: nil, totalDistance: nil, metadata: nil))
        XCTAssertEqual(partial["metadata"], JSON.null)
    }
}

extension NormalizerTests {
    func testDiscoveryFingerprintIsStableAcrossSecureArchiveRoundTrip() throws {
        let type = HKQuantityType(.heartRate)
        let sample = HKQuantitySample(type: type, quantity: HKQuantity(unit: .count().unitDivided(by: .minute()), doubleValue: 120), start: Date(timeIntervalSince1970: 100), end: Date(timeIntervalSince1970: 101), metadata: [HKMetadataKeyHeartRateMotionContext: 1])
        let bytes = try NSKeyedArchiver.archivedData(withRootObject: sample, requiringSecureCoding: true)
        let decoded = try XCTUnwrap(NSKeyedUnarchiver.unarchivedObject(ofClass: HKQuantitySample.self, from: bytes))
        XCTAssertEqual(try Normalizer.discoveryFingerprint(sample), try Normalizer.discoveryFingerprint(decoded))
    }
}

final class Phase5ASessionPlatformTests: XCTestCase {
    func testSessionKeychainStoresIndependentImmutableAccounts() throws {
        let a = Wire.id(), b = Wire.id(), keychain = SessionKeychain()
        defer {
            for id in [a, b] {
                SecItemDelete([kSecClass as String: kSecClassGenericPassword, kSecAttrService as String: "RAI.V3.SyncSession", kSecAttrAccount as String: id] as CFDictionary)
            }
        }
        try keychain.save(token: "synthetic-old", sessionID: a)
        try keychain.save(token: "synthetic-new", sessionID: b)
        XCTAssertEqual(try keychain.load(sessionID: a), "synthetic-old")
        XCTAssertEqual(try keychain.load(sessionID: b), "synthetic-new")
        XCTAssertThrowsError(try keychain.save(token: "replacement", sessionID: a))
        XCTAssertEqual(try keychain.load(sessionID: a), "synthetic-old")
        try keychain.replace(token: "synthetic-rotated", sessionID: a)
        XCTAssertEqual(try keychain.load(sessionID: a), "synthetic-rotated")
        let c = Wire.id()
        defer {
            SecItemDelete([kSecClass as String: kSecClassGenericPassword, kSecAttrService as String: "RAI.V3.SyncSession", kSecAttrAccount as String: c] as CFDictionary)
        }
        try keychain.replace(token: "synthetic-inserted", sessionID: c)
        XCTAssertEqual(try keychain.load(sessionID: c), "synthetic-inserted")
    }
    func testLateOldBackgroundCallbackCannotWriteNewSessionDirectory() async throws {
        let root = FileManager.default.temporaryDirectory.appendingPathComponent("rai-platform-session-" + Wire.id())
        defer { try? FileManager.default.removeItem(at: root) }
        let a = Wire.id(), b = Wire.id()
        let oldDir = try SyncSessionStore.directory(root: root, sessionID: a), newDir = try SyncSessionStore.directory(root: root, sessionID: b)
        let oldStore = try OutboxStore(directory: oldDir), newStore = try OutboxStore(directory: newDir)
        let scope = Scope(serviceID: Wire.id(), datasetID: Wire.id(), datasetEpoch: Wire.id(), collectorEpoch: Wire.id())
        try await newStore.bind(scope)
        let before = try Data(contentsOf: newDir.appendingPathComponent("state.json"))
        let old = BackgroundTransfers(directory: oldStore.directory, identifier: "com.rai.v2.sync." + a, sessionID: a)
        let new = BackgroundTransfers(directory: newStore.directory, identifier: "com.rai.v2.sync." + b, sessionID: b)
        let callback = URLSession.shared.dataTask(with: URL(string: "https://synthetic.invalid")!)
        let identity = a + ":workout:synthetic-hash"
        callback.taskDescription = identity
        old.urlSession(.shared, task: callback, didCompleteWithError: nil)
        // Even a misrouted delegate invocation is rejected by the session prefix.
        new.urlSession(.shared, task: callback, didCompleteWithError: nil)
        let result = Wire.hash(Data(identity.utf8)) + ".transfer.json"
        XCTAssertTrue(FileManager.default.fileExists(atPath: oldDir.appendingPathComponent(result).path))
        XCTAssertFalse(FileManager.default.fileExists(atPath: newDir.appendingPathComponent(result).path))
        XCTAssertEqual(try Data(contentsOf: newDir.appendingPathComponent("state.json")), before)
        let file = try await oldStore.savePayload(Data("synthetic-old".utf8))
        do {
            _ = try await new.response(URLRequest(url: URL(string: "https://synthetic.invalid")!), file: oldDir.appendingPathComponent(file), identity: "synthetic")
            XCTFail("old file accepted by new transfer")
        } catch let failure as SyncFailure {
            guard case .localState("upload_file_session_mismatch") = failure else { XCTFail("wrong rejection"); return }
        }
    }
}

private final class PlatformSessionCredentials: SessionCredentialStore, Sendable {
    private let tokens = Mutex<[String: String]>([:])
    func save(token: String, sessionID: String) throws { tokens.withLock { $0[sessionID] = token } }
    func load(sessionID: String) throws -> String? { tokens.withLock { $0[sessionID] } }
}
extension Phase5ASessionPlatformTests {
    func testBackgroundEventsFinishingBeforeRegistrationStillComplete() async throws {
        let directory = FileManager.default.temporaryDirectory.appendingPathComponent("rai-background-finish-" + Wire.id())
        defer { try? FileManager.default.removeItem(at: directory) }
        _ = try OutboxStore(directory: directory)
        let id = Wire.id(), transfer = BackgroundTransfers(directory: directory, identifier: "com.rai.v2.sync." + Wire.id(), sessionID: id)
        let completed = expectation(description: "late handler receives persisted finish")
        transfer.urlSessionDidFinishEvents(forBackgroundURLSession: .shared)
        transfer.handleEvents { completed.fulfill() }
        await fulfillment(of: [completed], timeout: 2)
    }
}

extension Phase5ASessionPlatformTests {
    func testRecoveryUsesSeparateRealKeychainAccountsAndBlocksArchivedCoordinator() async throws {
        let root = FileManager.default.temporaryDirectory.appendingPathComponent("rai-recovery-platform-" + Wire.id())
        defer { try? FileManager.default.removeItem(at: root) }
        let keys = SessionKeychain(), sessions = try SyncSessionStore(root: root, credentials: keys)
        func descriptor() -> SyncSessionDescriptor { .init(datasetID: Wire.id(), serviceID: Wire.id(), datasetEpoch: Wire.id(), deviceID: Wire.id(), collectorEpoch: Wire.id(), baseURL: URL(string: "https://synthetic.invalid")!) }
        func hello(_ d: SyncSessionDescriptor) -> JSON { .object(["protocolVersion": .int(3), "datasetID": .string(d.datasetID), "datasetEpoch": .string(d.datasetEpoch), "serviceID": .string(d.serviceID), "deviceID": .string(d.deviceID), "collectorEpoch": .string(d.collectorEpoch), "datasetStatus": .string("active"), "capabilities": .object(["workoutPayloadVersion": .int(6), "workoutUUIDIngestVersion": .int(1), "workoutUUIDIngestAccepting": .bool(true)])]) }
        let a = descriptor(), b = descriptor()
        defer {
            for d in [a, b] { SecItemDelete([kSecClass as String: kSecClassGenericPassword, kSecAttrService as String: "RAI.V3.SyncSession", kSecAttrAccount as String: d.sessionID] as CFDictionary) }
        }
        _ = try await sessions.prepare(a, token: "synthetic-A"); try await sessions.activate(a.sessionID, handshake: hello(a))
        let old = try OutboxStore(directory: SyncSessionStore.directory(root: root, sessionID: a.sessionID))
        let coordinator = SyncCoordinator(store: old, health: SyntheticAnchoredHealth(), sessionStore: sessions, sessionID: a.sessionID)
        _ = try await sessions.prepare(b, token: "synthetic-B", recovery: true)
        XCTAssertEqual(try keys.load(sessionID: a.sessionID), "synthetic-A")
        XCTAssertEqual(try keys.load(sessionID: b.sessionID), "synthetic-B")
        let restarted = try SyncSessionStore(root: root, credentials: keys)
        try await restarted.activate(b.sessionID, handshake: hello(b))
        let fresh = try OutboxStore(directory: SyncSessionStore.directory(root: root, sessionID: b.sessionID))
        let flow = try await fresh.discoveryFlow(DiscoveryQuery(type: HKObjectType.workoutType().identifier))
        XCTAssertNil(flow.anchor)
        let manifest = try await restarted.snapshot()
        XCTAssertEqual(manifest.sessions[a.sessionID]?.status, .retired)
        XCTAssertEqual(manifest.activeSessionID, b.sessionID)
    }
}

private final class RecoveryHandshakeFailures: URLProtocol, @unchecked Sendable {
    override class func canInit(with request: URLRequest) -> Bool { true }
    override class func canonicalRequest(for request: URLRequest) -> URLRequest { request }
    override func startLoading() {
        let status = Int(request.value(forHTTPHeaderField: "X-Synthetic-Status") ?? "500")!
        if status == 0 { client?.urlProtocol(self, didFailWithError: URLError(.timedOut)); return }
        client?.urlProtocol(self, didReceive: HTTPURLResponse(url: request.url!, statusCode: status, httpVersion: nil, headerFields: ["Content-Type": "application/json"])!, cacheStoragePolicy: .notAllowed)
        client?.urlProtocol(self, didLoad: Data("{\"code\":\"synthetic_failure\"}".utf8)); client?.urlProtocolDidFinishLoading(self)
    }
    override func stopLoading() {}
}
extension Phase5ASessionPlatformTests {
    func testHandshakeTimeout404429And500DoNotDeclareDisaster() async throws {
        let root = FileManager.default.temporaryDirectory.appendingPathComponent(Wire.id())
        defer { try? FileManager.default.removeItem(at: root) }
        let sessions = try SyncSessionStore(root: root, credentials: PlatformSessionCredentials())
        let d = SyncSessionDescriptor(datasetID: Wire.id(), serviceID: Wire.id(), datasetEpoch: Wire.id(), deviceID: Wire.id(), collectorEpoch: Wire.id(), baseURL: URL(string: "https://synthetic.invalid")!)
        let hello: JSON = .object(["protocolVersion": .int(3), "datasetID": .string(d.datasetID), "datasetEpoch": .string(d.datasetEpoch), "serviceID": .string(d.serviceID), "deviceID": .string(d.deviceID), "collectorEpoch": .string(d.collectorEpoch), "datasetStatus": .string("active"), "capabilities": .object(["workoutPayloadVersion": .int(6), "workoutUUIDIngestVersion": .int(1), "workoutUUIDIngestAccepting": .bool(true)])])
        _ = try await sessions.prepare(d, token: "synthetic"); try await sessions.activate(d.sessionID, handshake: hello)
        let store = try OutboxStore(directory: SyncSessionStore.directory(root: root, sessionID: d.sessionID)), counters = CoordinatorCounters()
        let secret = ClientConfiguration.Secret(configuration: .init(baseURL: d.baseURL, collectorEpoch: d.collectorEpoch), token: "synthetic")
        for status in [0, 404, 429, 500] {
            let config = URLSessionConfiguration.ephemeral; config.protocolClasses = [RecoveryHandshakeFailures.self]; config.httpAdditionalHeaders = ["X-Synthetic-Status": String(status)]
            let session = URLSession(configuration: config); defer { session.invalidateAndCancel() }
            let coordinator = SyncCoordinator(store: store, health: NoHealthReads(counters: counters), session: session, sessionStore: sessions, sessionID: d.sessionID)
            do {
                _ = try await coordinator.uploadWorkouts([Wire.id()], secret: secret, transfers: BrokenACKUploader(counters: counters))
                XCTFail("failure accepted")
            } catch { }
            let active = try await sessions.requireActive(d.sessionID)
            XCTAssertEqual(active.status, .active)
        }
        XCTAssertEqual(counters.reads.withLock { $0 }, 0); XCTAssertEqual(counters.uploads.withLock { $0 }, 0)
    }
}

extension NormalizerTests {
    func testDailySDKCategoriesUnitsMetadataAndAnchorArchive() throws {
        XCTAssertEqual(try (0...5).map { try DailyHealthNormalizer.categoryValue($0) }, Array(0...5))
        XCTAssertThrowsError(try DailyHealthNormalizer.categoryValue(99))
        let date = Date(timeIntervalSince1970: 1_790_000_000)
        let hrv = HKQuantitySample(type: HKQuantityType(.heartRateVariabilitySDNN), quantity: HKQuantity(unit: .second(), doubleValue: 0.042), start: date, end: date,
            metadata: [HKMetadataKeyAlgorithmVersion: 2, HKMetadataKeyHeartRateMotionContext: 1, HKMetadataKeyTimeZone: "Asia/Shanghai", HKMetadataKeyWasUserEntered: true])
        let fact = try DailyHealthNormalizer.fact(hrv)
        XCTAssertEqual(fact["quantity"]["unit"], .string("ms")); XCTAssertEqual(fact["quantity"]["value"], .number(42))
        XCTAssertEqual(fact["metadata"]["HKAlgorithmVersion"], .int(2)); XCTAssertEqual(fact["metadata"]["HKWasUserEntered"], .bool(true))
        XCTAssertNotNil(fact["source"]["bundleID"].text)
        let rhr = HKQuantitySample(type: HKQuantityType(.restingHeartRate), quantity: HKQuantity(unit: .count().unitDivided(by: .minute()), doubleValue: 58), start: date, end: date)
        XCTAssertEqual(try DailyHealthNormalizer.fact(rhr)["quantity"]["unit"], .string("count/min"))
        for stage in 0...5 {
            let sleep = HKCategorySample(type: HKCategoryType(.sleepAnalysis), value: stage, start: date, end: date.addingTimeInterval(3600))
            let sleepFact = try DailyHealthNormalizer.fact(sleep)
            XCTAssertEqual(sleepFact["category"], .int(Int64(stage))); XCTAssertEqual(sleepFact["endUs"], .int(Normalizer.us(date.addingTimeInterval(3600))))
        }
        let largeVersion = Int64(9_007_199_254_740_993)
        let precise = HKQuantitySample(type: HKQuantityType(.restingHeartRate), quantity: HKQuantity(unit: .count().unitDivided(by: .minute()), doubleValue: 58), start: date, end: date,
            metadata: [HKMetadataKeySyncIdentifier: "synthetic-revision", HKMetadataKeySyncVersion: NSNumber(value: largeVersion)])
        XCTAssertEqual(try DailyHealthNormalizer.fact(precise)["metadata"][HKMetadataKeySyncVersion], .int(largeVersion))
        let anchor = HKQueryAnchor(fromValue: 123)
        let raw = try NSKeyedArchiver.archivedData(withRootObject: anchor, requiringSecureCoding: true)
        let restored = try XCTUnwrap(NSKeyedUnarchiver.unarchivedObject(ofClass: HKQueryAnchor.self, from: raw))
        XCTAssertEqual(anchor, restored)
        XCTAssertThrowsError(try Normalizer.quantity(HKQuantity(unit: .meter(), doubleValue: 1), type: DailyHealth.hrv))
        let unsupported = HKQuantitySample(type: HKQuantityType(.heartRateVariabilitySDNN), quantity: HKQuantity(unit: .second(), doubleValue: 0.04), start: date, end: date, metadata: ["future_metadata": "synthetic", HKMetadataKeyWasUserEntered: true])
        let legacyFact = try DailyHealthNormalizer.fact(unsupported)
        XCTAssertEqual(legacyFact["metadata"]["future_metadata"], .null)
        XCTAssertEqual(legacyFact["metadata"][HKMetadataKeyWasUserEntered], .bool(true))
        XCTAssertEqual(try DailyHealthNormalizer.fact(unsupported, version: 2)["metadata"]["future_metadata"],
                       .string("synthetic"))
        XCTAssertEqual(try DailyHealthNormalizer.fact(precise, version: 2)["metadata"][HKMetadataKeySyncVersion], .int(largeVersion))
    }
    func testDailyHealthSideSyntheticHistoryCost() throws {
        for days in [7, 30, 90, 180] {
            let started = Date(), perDay = 32
            var bytes = 0
            // Synthetic SDK objects only; no HKHealthStore query or real values.
            for i in 0..<(days * perDay) {
                let start = Date(timeIntervalSince1970: 1_790_000_000 + Double(i) * 2700)
                let sample = HKCategorySample(type: HKCategoryType(.sleepAnalysis), value: i % 6, start: start, end: start.addingTimeInterval(1800))
                bytes += try DailyHealthNormalizer.fact(sample).data().count
            }
            print("M5A_HK_FIXTURE days=\(days) facts=\(days * perDay) bytes=\(bytes) processing_ms=\(Date().timeIntervalSince(started) * 1000)")
        }
    }
}

private actor SyntheticDailyHealth: HealthKitReading {
    private(set) var anchors: [String: [Data?]] = [:]
    func authorize() async throws { }
    func workout(_ id: String) async throws -> HKWorkout? { nil }
    func read(type: HKSampleType, anchor: Data?, workout: HKWorkout?) async throws -> HealthPage { throw SyncFailure.invalid("workout_channel_unexpected") }
    func route(_ route: HKWorkoutRoute, directory: URL) async throws -> PreparedRoute { throw SyncFailure.invalid("unused") }
    func series(_ sample: HKQuantitySample, scope: Scope, store: OutboxStore) async throws -> [OutboxOperation] { throw SyncFailure.invalid("unused") }
    func readDaily(type: HKSampleType, anchor: Data?, start: Date, end: Date?, limit: Int) async throws -> HealthPage {
        anchors[type.identifier, default: []].append(anchor)
        let date = Date(timeIntervalSince1970: 1_793_059_200)
        let samples: [HKSample]
        if anchor != nil { samples = [] }
        else if type.identifier == DailyHealth.sleep { samples = [HKCategorySample(type: HKCategoryType(.sleepAnalysis), value: 3, start: date, end: date.addingTimeInterval(3600))] }
        else {
            let unit: HKUnit = type.identifier == DailyHealth.hrv ? .secondUnit(with: .milli) : .count().unitDivided(by: .minute())
            let unsupported = HKQuantitySample(type: HKQuantityType(.stepCount), quantity: HKQuantity(unit: .count(), doubleValue: 1), start: date, end: date)
            let valid = HKQuantitySample(type: type as! HKQuantityType, quantity: HKQuantity(unit: unit, doubleValue: 42), start: date, end: date,
                metadata: ["future_metadata": "synthetic", HKMetadataKeyWasUserEntered: false])
            samples = [unsupported, valid]
        }
        let next = HKQueryAnchor(fromValue: anchors[type.identifier]!.count)
        return HealthPage(samples: samples, deleted: [], anchor: try NSKeyedArchiver.archivedData(withRootObject: next, requiringSecureCoding: true), limit: limit)
    }
}
extension NormalizerTests {
    func testDailyCoordinatorOfflinePendingThenACKAndHotQuery() async throws {
        let directory = FileManager.default.temporaryDirectory.appendingPathComponent("rai-daily-hk-" + Wire.id())
        defer { try? FileManager.default.removeItem(at: directory) }
        let store = try OutboxStore(directory: directory), health = SyntheticDailyHealth()
        let scope = Scope(serviceID: Wire.id(), datasetID: Wire.id(), datasetEpoch: Wire.id(), collectorEpoch: Wire.id())
        try await store.bind(scope)
        let coordinator = SyncCoordinator(store: store, health: health)
        try await coordinator.discoverDaily(); try await coordinator.discoverDaily()
        let calls = await health.anchors
        XCTAssertEqual(calls.count, 3); XCTAssertTrue(calls.values.allSatisfy { $0.count == 1 })
        for type in DailyHealth.types {
            let flow = try await store.dailyFlow(type)
            XCTAssertNil(flow.anchor)
            let pending = try XCTUnwrap(flow.pending)
            let raw = try Data(contentsOf: await store.fileURL(pending.file)), body = try JSON.decode(raw)
            XCTAssertEqual(body["facts"].list.count, 1)
            if type != DailyHealth.sleep {
                XCTAssertEqual(body["facts"].list.first?["metadata"][HKMetadataKeyWasUserEntered], .bool(false))
                XCTAssertEqual(body["facts"].list.first?["metadata"]["future_metadata"], JSON.null)
            }
            var receipt: [String: JSON] = ["version": .int(1), "requestSHA256": .string(Wire.hash(raw)), "ingestStatus": .string("committed"), "commitRevision": .int(1)]
            receipt["analysisStatus"] = .string("awaiting_model_implementation"); receipt["deleteStatus"] = .string("none")
            receipt["counts"] = .object(Dictionary(uniqueKeysWithValues: ["inserted", "unchanged", "deleted", "tombstoned", "suppressed"].map { ($0, JSON.int(0)) }))
            for key in ["batchID", "datasetID", "datasetEpoch", "collectorEpoch", "streamID", "clientSeq"] { receipt[key] = body[key] }
            try await store.acknowledgeDaily(type: type, receipt: .object(receipt))
        }
        let acknowledged = await store.snapshot().daily ?? [:]
        let reopened = try OutboxStore(directory: directory), resumed = SyncCoordinator(store: reopened, health: health)
        try await resumed.discoverDaily()
        let cooled = await health.anchors
        XCTAssertTrue(cooled.values.allSatisfy { $0.count == 1 })
        try await reopened.markDailyWake()
        try await resumed.discoverDaily()
        let incremental = await health.anchors
        for type in DailyHealth.types {
            XCTAssertEqual(incremental[type]?.count, 2); XCTAssertNotNil(incremental[type]?[1])
            let flow = try await reopened.dailyFlow(type)
            // A caught-up empty query within the heartbeat interval updates
            // discovery only. It must not stage an empty upload or move the
            // server-acknowledged anchor/sequence ahead of its last receipt.
            XCTAssertNil(flow.pending)
            XCTAssertEqual(flow.anchor, incremental[type]?[1])
            XCTAssertEqual(flow.sequence, acknowledged[type]?.sequence)
            XCTAssertEqual(flow.anchor, acknowledged[type]?.anchor)
            XCTAssertNil(flow.error)
        }
    }
}

// Unsaved SDK objects have no persisted source revision. This fixture installs
// an explicitly synthetic descriptor into the in-memory SDK object via KVC;
// production App code never changes sourceRevision and never writes HealthKit.
private func syntheticVO2(_ sample: HKQuantitySample) -> HKQuantitySample {
    let revision = HKSourceRevision(source: HKSource.default(), version: "synthetic", productType: "Synthetic1,1", operatingSystemVersion: OperatingSystemVersion(majorVersion: 26, minorVersion: 0, patchVersion: 0))
    sample.setValue(revision, forKey: "sourceRevision")
    return sample
}
private actor SyntheticVO2Health: HealthKitReading {
    private(set) var requestedAnchors: [Data?] = []
    var unknown = false
    private var wake: (@Sendable () async -> Void)?
    func observeVO2(_ handler: @escaping @Sendable () async -> Void) async throws { wake = handler }
    func fireVO2ObserverHint() async { await wake?() }
    func authorize() async throws {}
    func workout(_ id: String) async throws -> HKWorkout? { nil }
    func read(type: HKSampleType, anchor: Data?, workout: HKWorkout?) async throws -> HealthPage { throw SyncFailure.invalid("unused") }
    func route(_ route: HKWorkoutRoute, directory: URL) async throws -> PreparedRoute { throw SyncFailure.invalid("unused") }
    func series(_ sample: HKQuantitySample, scope: Scope, store: OutboxStore) async throws -> [OutboxOperation] { throw SyncFailure.invalid("unused") }
    func setUnknown() { unknown = true }
    func readVO2(anchor: Data?, start: Date, limit: Int) async throws -> HealthPage {
        requestedAnchors.append(anchor)
        let date = max(start.addingTimeInterval(1), Date().addingTimeInterval(-3600))
        let metadata: [String: Any] = unknown ? ["futureSyntheticKey": Data([1])] : [HKMetadataKeyVO2MaxTestType: NSNumber(value: 4), HKMetadataKeyAppleDeviceCalibrated: NSNumber(value: true), HKMetadataKeyAlgorithmVersion: NSNumber(value: Int64(9007199254740993))]
        let samples: [HKSample] = anchor == nil ? [syntheticVO2(HKQuantitySample(type: HKQuantityType(.vo2Max), quantity: HKQuantity(unit: VO2MaxNormalizer.unit, doubleValue: 42.123456789012345), start: date, end: date, metadata: metadata))] : []
        return HealthPage(samples: samples, deleted: [], anchor: try NSKeyedArchiver.archivedData(withRootObject: HKQueryAnchor(fromValue: requestedAnchors.count), requiringSecureCoding: true), limit: limit)
    }
}
extension NormalizerTests {
    func testR2OldBlockedNativeArchiveReopensWithoutHealthQueryOrEarlyAnchor() async throws {
        let directory = FileManager.default.temporaryDirectory.appendingPathComponent("rai-r2-archive-" + Wire.id())
        defer { try? FileManager.default.removeItem(at: directory) }
        let date = Date(timeIntervalSince1970: 1793000000)
        let sample = syntheticVO2(HKQuantitySample(type: HKQuantityType(.vo2Max),
            quantity: HKQuantity(unit: VO2MaxNormalizer.unit, doubleValue: 42), start: date, end: date,
            metadata: [HKMetadataKeyVO2MaxTestType: NSNumber(value: 2.0), HKMetadataKeyAlgorithmVersion: NSNumber(value: 3.0),
                HKMetadataKeySyncVersion: NSNumber(value: 7.0), HKMetadataKeySyncIdentifier: "synthetic-sync-identity"]))
        let archive = try NSKeyedArchiver.archivedData(withRootObject: [sample], requiringSecureCoding: true)
        XCTAssertEqual(try VO2MaxNormalizer.blockedNativeShape(archive)["sampleCount"], .int(1))
        let store = try OutboxStore(directory: directory)
        try await store.bind(CoordinatorReplies.identity); _ = try await store.vo2Flow()
        try await store.blockVO2(previousAnchor: nil, candidateAnchor: Data([9]), archive: archive, category: "unsupported_metadata")
        let file = directory.appendingPathComponent("state.json")
        var state = try JSON.decode(Data(contentsOf: file)).fields, vo2 = state["vo2"]!.fields, blocked = vo2["blocked"]!.fields
        blocked.removeValue(forKey: "parserRevision"); blocked.removeValue(forKey: "hasMore")
        vo2["blocked"] = .object(blocked); state["vo2"] = .object(vo2)
        try OutboxStore.write(JSON.object(state).data(), to: file)
        let reopened = try OutboxStore(directory: directory), counters = CoordinatorCounters()
        let coordinator = SyncCoordinator(store: reopened, health: NoHealthReads(counters: counters))
        try await coordinator.discoverVO2()
        let result = await reopened.snapshot(), pending = try XCTUnwrap(result.vo2?.pending)
        XCTAssertNil(result.vo2?.anchor); XCTAssertNotNil(result.vo2?.blocked)
        XCTAssertTrue(pending.hasMore); XCTAssertEqual(counters.reads.withLock { $0 }, 0)
        let body = try JSON.decode(Data(contentsOf: await reopened.fileURL(pending.file)))
        XCTAssertEqual(body["facts"].list.count, 1)
        XCTAssertEqual(body["facts"].list.first?["metadata"].fields.count, 4)
        XCTAssertEqual(body["facts"].list.first?["metadata"][HKMetadataKeySyncVersion]["value"], .int(7))
        let retainedURL = try await reopened.fileURL(try XCTUnwrap(result.vo2?.blocked).file)
        XCTAssertEqual(try Data(contentsOf: retainedURL), archive)
    }

    func testVO2FutureMetadataRestagesOriginalBlockedArchive() async throws {
        let directory = FileManager.default.temporaryDirectory.appendingPathComponent("rai-r2-future-" + Wire.id())
        defer { try? FileManager.default.removeItem(at: directory) }
        let date = Date(timeIntervalSince1970: 1793000000)
        let sample = syntheticVO2(HKQuantitySample(type: HKQuantityType(.vo2Max),
            quantity: HKQuantity(unit: VO2MaxNormalizer.unit, doubleValue: 42), start: date, end: date))
        sample.setValue(["futureSyntheticKey": NSNumber(value: 2.0)], forKey: "metadata")
        let archive = try NSKeyedArchiver.archivedData(withRootObject: [sample], requiringSecureCoding: true)
        let store = try OutboxStore(directory: directory)
        try await store.bind(CoordinatorReplies.identity); _ = try await store.vo2Flow()
        try await store.blockVO2(previousAnchor: nil, candidateAnchor: Data([9]), archive: archive, category: "unsupported_metadata")
        let file = directory.appendingPathComponent("state.json")
        var state = try JSON.decode(Data(contentsOf: file)).fields, vo2 = state["vo2"]!.fields, blocked = vo2["blocked"]!.fields
        blocked.removeValue(forKey: "parserRevision"); vo2["blocked"] = .object(blocked); state["vo2"] = .object(vo2)
        try OutboxStore.write(JSON.object(state).data(), to: file)
        let reopened = try OutboxStore(directory: directory)
        try await SyncCoordinator(store: reopened, health: NoHealthReads(counters: CoordinatorCounters())).discoverVO2()
        let result = await reopened.snapshot()
        XCTAssertNil(result.vo2?.anchor)
        let pending = try XCTUnwrap(result.vo2?.pending)
        let body = try JSON.decode(Data(contentsOf: await reopened.fileURL(pending.file)))
        XCTAssertEqual(body["facts"].list.first?["metadata"]["futureSyntheticKey"], .int(2))
        XCTAssertEqual(body["deletedUUIDs"], .array([]))
        let retainedURL = try await reopened.fileURL(try XCTUnwrap(result.vo2?.blocked).file)
        XCTAssertEqual(try Data(contentsOf: retainedURL), archive)
    }

    func testVO2SDKMetadataAndProvenance() throws {
        let date = Date(timeIntervalSince1970: 1793000000)
        for test in [nil, 1, 2, 3, 4] as [Int?] {
            for manual in [nil, false, true] as [Bool?] {
                for calibrated in [nil, false, true] as [Bool?] {
                    var metadata: [String: Any] = [HKMetadataKeyDateOfEarliestDataUsedForEstimate: date,
                        HKMetadataKeyVO2MaxValue: HKQuantity(unit: VO2MaxNormalizer.unit, doubleValue: 41.25)]
                    if let test { metadata[HKMetadataKeyVO2MaxTestType] = NSNumber(value: test) }
                    if let manual { metadata[HKMetadataKeyWasUserEntered] = NSNumber(value: manual) }
                    if let calibrated { metadata[HKMetadataKeyAppleDeviceCalibrated] = NSNumber(value: calibrated) }
                    let d = HKDevice(name: "Synthetic Device", manufacturer: "Synthetic", model: "Fixture", hardwareVersion: nil, firmwareVersion: nil, softwareVersion: nil, localIdentifier: "excluded", udiDeviceIdentifier: "excluded")
                    let sample = syntheticVO2(HKQuantitySample(type: HKQuantityType(.vo2Max), quantity: HKQuantity(unit: VO2MaxNormalizer.unit, doubleValue: 80.12345678901234), start: date, end: date, device: d, metadata: metadata))
                    let fact = try VO2MaxNormalizer.fact(sample)
                    XCTAssertEqual(fact["quantity"]["value"], .number(80.12345678901234))
                    XCTAssertEqual(fact["metadata"][HKMetadataKeyVO2MaxValue]["type"], .string("quantity"))
                    XCTAssertEqual(fact["provenance"]["device"]["name"], .string("Synthetic Device"))
                    XCTAssertEqual(fact["provenance"]["device"]["firmwareVersion"], .null)
                    XCTAssertFalse(String(decoding: try fact.data(), as: UTF8.self).contains("excluded"))
                }
            }
        }
        for integer in [Int64(9007199254740993), .min, .max] {
            let sample = syntheticVO2(HKQuantitySample(type: HKQuantityType(.vo2Max), quantity: HKQuantity(unit: VO2MaxNormalizer.unit, doubleValue: 42), start: date, end: date, metadata: [HKMetadataKeyAlgorithmVersion: NSNumber(value: integer)]))
            XCTAssertEqual(try VO2MaxNormalizer.fact(sample)["metadata"][HKMetadataKeyAlgorithmVersion]["value"], .int(integer))
        }
        for metadata: [String: Any] in [[HKMetadataKeyVO2MaxTestType: NSNumber(value: 0)], [HKMetadataKeyVO2MaxTestType: NSNumber(value: 5)]] {
            let sample = syntheticVO2(HKQuantitySample(type: HKQuantityType(.vo2Max), quantity: HKQuantity(unit: VO2MaxNormalizer.unit, doubleValue: 42), start: date, end: date))
            // Deliberately invalid future metadata cannot be constructed by the
            // public SDK factory; inject only in this synthetic read fixture.
            sample.setValue(metadata, forKey: "metadata")
            XCTAssertThrowsError(try VO2MaxNormalizer.fact(sample))
        }
        let event = HKCategorySample(type: HKCategoryType(.lowCardioFitnessEvent), value: HKCategoryValueLowCardioFitnessEvent.lowFitness.rawValue, start: date, end: date, metadata: [HKMetadataKeyVO2MaxValue: HKQuantity(unit: VO2MaxNormalizer.unit, doubleValue: 30)])
        XCTAssertThrowsError(try VO2MaxNormalizer.fact(event))
        XCTAssertThrowsError(try VO2MaxNormalizer.quantity(HKQuantity(unit: .liter().unitDivided(by: .minute()), doubleValue: 4)))
    }
    func testVO2IndependentPendingAndBlockedSDKPage() async throws {
        let directory = FileManager.default.temporaryDirectory.appendingPathComponent("rai-vo2-sdk-" + Wire.id())
        defer { try? FileManager.default.removeItem(at: directory) }
        let store = try OutboxStore(directory: directory), health = SyntheticVO2Health()
        try await store.bind(CoordinatorReplies.identity)
        let coordinator = SyncCoordinator(store: store, health: health)
        try await coordinator.discoverVO2(); try await coordinator.discoverVO2()
        let state = await store.snapshot()
        XCTAssertNil(state.vo2?.anchor); XCTAssertNotNil(state.vo2?.pending)
        let queries = await health.requestedAnchors.count; XCTAssertEqual(queries, 1)
        XCTAssertNil(state.daily)
        try await coordinator.observeDaily()
        await health.fireVO2ObserverHint()
        let observed = await store.snapshot()
        XCTAssertEqual(observed.vo2WakeGeneration, 1)
        XCTAssertNil(observed.dailyWakeGeneration)
        XCTAssertEqual(observed.vo2?.pending?.hash, state.vo2?.pending?.hash)
        XCTAssertNil(observed.vo2?.anchor)
        let pending = try XCTUnwrap(state.vo2?.pending)
        let raw = try Data(contentsOf: await store.fileURL(pending.file))
        XCTAssertEqual(try JSON.decode(raw)["facts"].list.count, 1)
        let other = try OutboxStore(directory: directory.appendingPathComponent("blocked")), badHealth = SyntheticVO2Health()
        try await other.bind(CoordinatorReplies.identity); await badHealth.setUnknown()
        let blocked = SyncCoordinator(store: other, health: badHealth); try await blocked.discoverVO2()
        let bad = await other.snapshot()
        XCTAssertNil(bad.vo2?.blocked)
        XCTAssertNil(bad.vo2?.anchor)
        let rawPage = try XCTUnwrap(bad.vo2?.pending)
        let extended = try JSON.decode(Data(contentsOf: await other.fileURL(rawPage.file)))
        XCTAssertEqual(extended["facts"].list.first?["metadata"]["futureSyntheticKey"]["$data"], .string("AQ=="))
    }
    func testVO2SimulatorHTTPPostgresEndToEnd() async throws {
        guard let encoded = ProcessInfo.processInfo.environment["RAI_M4B2_SYNTHETIC"] else { throw XCTSkip("requires isolated PG18 Simulator harness") }
        let config = try JSON.decode(Data(encoded.utf8))
        let directory = FileManager.default.temporaryDirectory.appendingPathComponent("rai-vo2-e2e-" + Wire.id())
        defer { try? FileManager.default.removeItem(at: directory) }
        let store = try OutboxStore(directory: directory), health = SyntheticVO2Health()
        let scope = Scope(serviceID: try XCTUnwrap(config["serviceID"].text), datasetID: try XCTUnwrap(config["datasetID"].text), datasetEpoch: try XCTUnwrap(config["datasetEpoch"].text), collectorEpoch: try XCTUnwrap(config["collectorEpoch"].text))
        try await store.bind(scope)
        let coordinator = SyncCoordinator(store: store, health: health)
        try await coordinator.discoverVO2()
        let staged = await store.snapshot()
        let pending = try XCTUnwrap(staged.vo2?.pending)
        let raw = try Data(contentsOf: await store.fileURL(pending.file))
        let secret = ClientConfiguration.Secret(configuration: .init(baseURL: URL(string: try XCTUnwrap(config["baseURL"].text))!, collectorEpoch: scope.collectorEpoch), token: try XCTUnwrap(config["token"].text))
        let transfers = BackgroundTransfers(directory: directory, identifier: "com.rai.v2.m4b2." + Wire.id())
        for _ in 0..<12 {
            try await coordinator.syncDaily(secret: secret, transfers: transfers)
            let state = await store.snapshot()
            if state.vo2?.anchor != nil { break }
            XCTAssertEqual(state.vo2?.pending?.batchID, pending.batchID)
            let pendingURL = try await store.fileURL(pending.file)
            XCTAssertEqual(try Data(contentsOf: pendingURL), raw)
            let delay = max(1, state.vo2?.pending?.nextAttempt.timeIntervalSinceNow ?? 1)
            try await Task.sleep(for: .seconds(min(delay + 0.2, 10)))
        }
        let final = await store.snapshot()
        XCTAssertNil(final.vo2?.pending); XCTAssertNotNil(final.vo2?.anchor)
        XCTAssertEqual(final.vo2?.sequence, 2)
        XCTAssertEqual(final.vo2?.lastReceipt?["requestSHA256"], .string(Wire.hash(raw)))
        XCTAssertEqual(final.vo2?.lastReceipt?["analysisStatus"], .string("awaiting_model_implementation"))
        let reopened = try OutboxStore(directory: directory)
        let reloaded = await reopened.snapshot()
        XCTAssertEqual(reloaded.vo2?.anchor, final.vo2?.anchor)
    }
    func testVO2SDKNormalizationPerformance() throws {
        let date = Date(timeIntervalSince1970: 1793000000)
        for count in [0,1,128,90] {
            let samples = (0..<count).map { i in syntheticVO2(HKQuantitySample(type: HKQuantityType(.vo2Max), quantity: HKQuantity(unit: VO2MaxNormalizer.unit, doubleValue: 42.123456789012345), start: date.addingTimeInterval(Double(i)*86400), end: date.addingTimeInterval(Double(i)*86400), metadata: [HKMetadataKeyVO2MaxTestType: NSNumber(value: 4)])) }
            let start = Date(); var bytes = 0
            for sample in samples { bytes += try VO2MaxNormalizer.fact(sample).data().count }
            print("M4B2_SYNTHETIC_NORMALIZE count=\(count) bytes=\(bytes) us=\(Date().timeIntervalSince(start)*1_000_000)")
        }
    }
}

private final class VO2OnlyHandshake: URLProtocol, @unchecked Sendable {
    override class func canInit(with request: URLRequest) -> Bool { true }
    override class func canonicalRequest(for request: URLRequest) -> URLRequest { request }
    override func startLoading() {
        let s = CoordinatorReplies.identity
        let body: JSON = .object(["protocolVersion": .int(3), "serviceID": .string(s.serviceID), "datasetID": .string(s.datasetID), "datasetEpoch": .string(s.datasetEpoch),
            "datasetStatus": .string("active"),
            "capabilities": .object(["workoutPayloadVersion": .int(6), "workoutUUIDIngestVersion": .int(1),
                "workoutUUIDIngestAccepting": .bool(true), "sampleTypes": .array(HealthKitClient.quantityTypes.map { .string($0.identifier) }),
                "vo2maxFactsVersion": .int(1), "vo2maxMetadataRegistryVersion": .int(1), "vo2maxMaxChanges": .int(128), "vo2maxMaxBytes": .int(524288)])])
        client?.urlProtocol(self, didReceive: HTTPURLResponse(url: request.url!, statusCode: 200, httpVersion: nil, headerFields: ["Content-Type": "application/json"])!, cacheStoragePolicy: .notAllowed)
        client?.urlProtocol(self, didLoad: try! body.data()); client?.urlProtocolDidFinishLoading(self)
    }
    override func stopLoading() {}
}
private final class VO2CoordinatorUploader: FileUploader, Sendable {
    let paths = Mutex<[String]>([])
    func response(_ request: URLRequest, file: URL, identity: String) async throws -> UploadResponse {
        paths.withLock { $0.append(request.url!.path) }
        let raw = try Data(contentsOf: file), body = try JSON.decode(raw)
        var fields = body.fields.filter { ["contract", "version", "metadataRegistryVersion", "batchID", "datasetID", "datasetEpoch", "collectorEpoch", "streamID", "clientSeq"].contains($0.key) }
        fields["requestSHA256"] = .string(Wire.hash(raw)); fields["ingestStatus"] = .string("committed"); fields["commitRevision"] = .int(1)
        fields["deleteStatus"] = .string("none"); fields["analysisStatus"] = .string("awaiting_model_implementation")
        fields["counts"] = .object(["inserted": .int(1), "unchanged": .int(0), "deleted": .int(0), "tombstoned": .int(0), "suppressed": .int(0)])
        return UploadResponse(data: try JSON.object(fields).data(), status: 200, contentType: "application/json")
    }
    func upload(_ request: URLRequest, file: URL, identity: String) async throws -> (Data, Int, TimeInterval?) { let r = try await response(request, file: file, identity: identity); return (r.data, r.status, r.retryAfter) }
}
extension NormalizerTests {
    func testVO2CapabilityOperatesIndependentlyOfDailyCapability() async throws {
        let dir = FileManager.default.temporaryDirectory.appendingPathComponent("rai-vo2-only-" + Wire.id()); defer { try? FileManager.default.removeItem(at: dir) }
        let store = try OutboxStore(directory: dir), health = SyntheticVO2Health(), uploader = VO2CoordinatorUploader()
        try await store.bind(CoordinatorReplies.identity)
        let config = URLSessionConfiguration.ephemeral; config.protocolClasses = [VO2OnlyHandshake.self]
        let coordinator = SyncCoordinator(store: store, health: health, session: URLSession(configuration: config))
        try await coordinator.discoverVO2()
        let secret = ClientConfiguration.Secret(configuration: .init(baseURL: URL(string: "https://synthetic.invalid")!, collectorEpoch: CoordinatorReplies.identity.collectorEpoch), token: "synthetic")
        try await coordinator.syncDaily(secret: secret, transfers: uploader)
        let state = await store.snapshot()
        XCTAssertNotNil(state.vo2?.anchor); XCTAssertNil(state.vo2?.pending); XCTAssertNil(state.daily)
        XCTAssertEqual(uploader.paths.withLock { $0 }, ["/v2/sync/vo2max-facts"])
    }
}

extension NormalizerTests {
    func testVO2SDKBootstrapPredicateKeepsOverlappingInterval() throws {
        let lower = Date(timeIntervalSince1970: 1793000000)
        let predicate = HKQuery.predicateForSamples(withStart: lower, end: nil, options: [])
        func sample(_ start: Double, _ end: Double) -> HKQuantitySample {
            HKQuantitySample(type: HKQuantityType(.vo2Max), quantity: HKQuantity(unit: VO2MaxNormalizer.unit, doubleValue: 42), start: lower.addingTimeInterval(start), end: lower.addingTimeInterval(end))
        }
        XCTAssertTrue(predicate.evaluate(with: sample(-1, 1)))
        XCTAssertTrue(predicate.evaluate(with: sample(1, 2)))
        XCTAssertFalse(predicate.evaluate(with: sample(-2, -1)))
    }
}

// B4 fixture injection ends at HealthKitReading. No HKHealthStore is queried.
// Runtime-allocated SDK descriptors are synthetic and exist only in XCTest.
private actor B4SyntheticHealth: HealthKitReading {
    let recipe: String
    let count: Int
    let now = Date()
    private var offset = 0
    private var query = 0
    init(_ recipe: String, count: Int) { self.recipe = recipe; self.count = count }
    func authorize() async throws {}
    func workout(_ id: String) async throws -> HKWorkout? { nil }
    func read(type: HKSampleType, anchor: Data?, workout: HKWorkout?) async throws -> HealthPage { throw SyncFailure.invalid("unused") }
    func route(_ route: HKWorkoutRoute, directory: URL) async throws -> PreparedRoute { throw SyncFailure.invalid("unused") }
    func series(_ sample: HKQuantitySample, scope: Scope, store: OutboxStore) async throws -> [OutboxOperation] { throw SyncFailure.invalid("unused") }
    func readVO2(anchor: Data?, start: Date, limit: Int) async throws -> HealthPage {
        query += 1
        if recipe == "incomplete" && offset > 0 { throw SyncFailure.invalid("unsupported_metadata") }
        let begin = Date()
        var samples: [HKSample] = []
        for i in offset..<min(count, offset + limit) {
            let source = class_createInstance(HKSource.self, 0) as! HKSource
            source.setValue(recipe == "third_party" ? "org.synthetic.other" : "com.apple.health", forKey: "bundleIdentifier")
            source.setValue("Synthetic", forKey: "name")
            let epoch = recipe == "epochs32" || recipe == "epochs" ? i : 0
            let revision = HKSourceRevision(source: source, version: "synthetic-\(epoch)", productType: "Watch6,1", operatingSystemVersion: OperatingSystemVersion(majorVersion: 26, minorVersion: 0, patchVersion: 0))
            let age: Double = recipe == "stale" ? 45 * 86400 : recipe == "expired" ? 91 * 86400 : recipe == "bootstrap90" ? Double(i) * 86400 + 3600 : 3600 + (recipe == "ties256" || recipe == "conflict" || recipe == "equivalent" ? 0 : Double(i))
            let date = now.addingTimeInterval(-age)
            let device = HKDevice(name: "Synthetic", manufacturer: "Apple", model: "Watch", hardwareVersion: nil, firmwareVersion: nil, softwareVersion: nil, localIdentifier: nil, udiDeviceIdentifier: nil)
            var metadata: [String: Any] = [HKMetadataKeyVO2MaxTestType: NSNumber(value: recipe == "unclassified" ? 1 : 4), HKMetadataKeyAppleDeviceCalibrated: NSNumber(value: true), HKMetadataKeyAlgorithmVersion: NSNumber(value: Int64(9007199254740993))]
            if recipe == "manual" { metadata[HKMetadataKeyWasUserEntered] = NSNumber(value: true) }
            let value = recipe == "conflict" && i == 1 ? 48.123456789012344 : 47.123456789012344
            let sample = HKQuantitySample(type: HKQuantityType(.vo2Max), quantity: HKQuantity(unit: VO2MaxNormalizer.unit, doubleValue: value), start: date, end: date, device: device, metadata: metadata)
            sample.setValue(revision, forKey: "sourceRevision")
            // Explicitly check the actual SDK quantity before the formal normalizer.
            guard sample.quantity.doubleValue(for: VO2MaxNormalizer.unit).bitPattern == value.bitPattern else { throw SyncFailure.invalid("fixture_precision") }
            samples.append(sample)
        }
        offset += samples.count
        print("M4B4_SYNTHETIC phase=fixture count=\(samples.count) duration_us=\(Int(Date().timeIntervalSince(begin)*1_000_000))")
        return HealthPage(samples: samples, deleted: [], anchor: try NSKeyedArchiver.archivedData(withRootObject: HKQueryAnchor(fromValue: query), requiringSecureCoding: true), limit: limit)
    }
}

extension NormalizerTests {
    func testB4SimulatorFullExternalClosure() async throws {
        guard let encoded = ProcessInfo.processInfo.environment["RAI_M4B4_SYNTHETIC"] else { throw XCTSkip("requires B4 disposable PG18 host") }
        let configs = try JSON.decode(Data(encoded.utf8)).list
        XCTAssertFalse(configs.isEmpty)
        for config in configs {
            let recipe = try XCTUnwrap(config["recipe"].text), count = Int(try XCTUnwrap(config["count"].integer))
            let directory = FileManager.default.temporaryDirectory.appendingPathComponent("rai-b4-" + Wire.id())
            defer { try? FileManager.default.removeItem(at: directory) }
            let begin = Date(), store = try OutboxStore(directory: directory), health = B4SyntheticHealth(recipe, count: count)
            let scope = Scope(serviceID: config["serviceID"].text!, datasetID: config["datasetID"].text!, datasetEpoch: config["datasetEpoch"].text!, collectorEpoch: config["collectorEpoch"].text!)
            try await store.bind(scope)
            _ = try await store.vo2Flow(now: Date().addingTimeInterval(-3 * 86400))
            let coordinator = SyncCoordinator(store: store, health: health)
            let stageStart = Date()
            try await coordinator.discoverVO2()
            let initial = await store.snapshot(), pending = try XCTUnwrap(initial.vo2?.pending)
            XCTAssertNil(initial.vo2?.anchor)
            let raw = try Data(contentsOf: await store.fileURL(pending.file))
            XCTAssertEqual(Wire.hash(raw), pending.hash)
            print("M4B4_SYNTHETIC phase=normalize_outbox count=\(count) duration_us=\(Int(Date().timeIntervalSince(stageStart)*1_000_000))")
            let secret = ClientConfiguration.Secret(configuration: .init(baseURL: URL(string: config["baseURL"].text!)!, collectorEpoch: scope.collectorEpoch), token: config["token"].text!)
            let transfers = BackgroundTransfers(directory: directory, identifier: "com.rai.v2.b4." + Wire.id())
            let deliveryStart = Date()
            for _ in 0..<40 {
                try await coordinator.syncDaily(secret: secret, transfers: transfers)
                let state = await store.snapshot()
                if recipe == "incomplete" && state.vo2?.error != nil { break }
                if state.vo2?.bootstrapComplete == true && state.vo2?.pending == nil { break }
                if state.vo2?.pending?.batchID == pending.batchID {
                    XCTAssertNil(state.vo2?.anchor)
                    let retainedURL = try await store.fileURL(pending.file)
                    XCTAssertEqual(try Data(contentsOf: retainedURL), raw)
                }
                try await Task.sleep(for: .seconds(1))
            }
            let final = await store.snapshot()
            print("M4B4_SYNTHETIC phase=delivery_final status=\(final.vo2?.error ?? "none") pending=\(final.vo2?.pending != nil) anchor=\(final.vo2?.anchor != nil)")
            XCTAssertNil(final.vo2?.pending); XCTAssertNotNil(final.vo2?.anchor); XCTAssertEqual(final.vo2?.bootstrapComplete, recipe != "incomplete")
            let reopened = try OutboxStore(directory: directory)
            let restored = await reopened.snapshot()
            XCTAssertEqual(restored.vo2?.anchor, final.vo2?.anchor)
            print("M4B4_SYNTHETIC phase=http_ack_anchor count=\(count) duration_us=\(Int(Date().timeIntervalSince(deliveryStart)*1_000_000))")
            // This private harness checkpoint waits for real admin selection,
            // Worker Claim/Process, candidate read and assertions in the PG host.
            var request = URLRequest(url: URL(string: config["baseURL"].text! + "/__b4/checkpoint")!)
            request.httpMethod = "POST"
            let (_, response) = try await URLSession.shared.data(for: request)
            XCTAssertEqual((response as? HTTPURLResponse)?.statusCode, 204)
            if recipe == "fresh" {
                let hot = Date()
                try await store.markVO2Wake()
                try await coordinator.discoverVO2()
                for _ in 0..<15 {
                    try await coordinator.syncDaily(secret: secret, transfers: transfers)
                    let state = await store.snapshot()
                    if state.vo2?.pending == nil { break }
                    try await Task.sleep(for: .seconds(1))
                }
                let hotState = await store.snapshot()
                XCTAssertNil(hotState.vo2?.pending)
                XCTAssertNotEqual(hotState.vo2?.anchor, final.vo2?.anchor)
                let (_, hotResponse) = try await URLSession.shared.data(for: request)
                XCTAssertEqual((hotResponse as? HTTPURLResponse)?.statusCode, 204)
                print("M4B4_SYNTHETIC phase=hot_empty_e2e count=0 duration_us=\(Int(Date().timeIntervalSince(hot)*1_000_000))")
            }

            print("M4B4_SYNTHETIC phase=total_e2e count=\(count) duration_us=\(Int(Date().timeIntervalSince(begin)*1_000_000))")
        }
    }
}

extension NormalizerTests {
    // Component observations complement the separately executed full E2E.
    // ACK here is synthetic: this test never claims HTTP/PG/Worker acceptance.
    func testB4SDKAndOutboxPhaseObservations() async throws {
        for count in [0, 1, 128, 90, 1024, 32, 256] {
            let health = B4SyntheticHealth("component", count: count)
            var samples: [HKSample] = []
            repeat {
                let page = try await health.readVO2(anchor: nil, start: .distantPast, limit: 128)
                samples += page.samples
                if !page.isFull { break }
            } while true
            let normalize = Date(), facts = try samples.map { try VO2MaxNormalizer.fact($0) }
            let normalizeUs = Int(Date().timeIntervalSince(normalize)*1_000_000)
            let directory = FileManager.default.temporaryDirectory.appendingPathComponent("rai-b4-phases-" + Wire.id())
            defer { try? FileManager.default.removeItem(at: directory) }
            let store = try OutboxStore(directory: directory)
            try await store.bind(CoordinatorReplies.identity)
            _ = try await store.vo2Flow()
            var persistenceUs = 0, ackUs = 0, anchorUs = 0
            for page in 0..<max(1, (count + 127) / 128) {
                let flow = try await store.vo2Flow(), begin = Date()
                let chunk = Array(facts.dropFirst(page * 128).prefix(128))
                try await store.stageVO2(previousAnchor: flow.anchor, candidateAnchor: Data([UInt8(page + 1)]), facts: chunk, observedAt: Date(), hasMore: (page + 1) * 128 < count, wakeGeneration: 0)
                persistenceUs += Int(Date().timeIntervalSince(begin)*1_000_000)
                let stagedState = await store.snapshot()
                let pending = try XCTUnwrap(stagedState.vo2?.pending)
                let raw = try Data(contentsOf: await store.fileURL(pending.file)), body = try JSON.decode(raw)
                var ack = body.fields.filter { ["contract", "version", "metadataRegistryVersion", "batchID", "datasetID", "datasetEpoch", "collectorEpoch", "streamID", "clientSeq"].contains($0.key) }
                ack["requestSHA256"] = .string(Wire.hash(raw)); ack["ingestStatus"] = .string("committed"); ack["commitRevision"] = .int(Int64(page+1)); ack["deleteStatus"] = .string("none"); ack["analysisStatus"] = .string("awaiting_model_implementation")
                ack["counts"] = .object(["inserted": .int(Int64(chunk.count)), "unchanged": .int(0), "deleted": .int(0), "tombstoned": .int(0), "suppressed": .int(0)])
                let receipt = JSON.object(ack), validate = Date()
                try await store.validateVO2Receipt(receipt)
                ackUs += Int(Date().timeIntervalSince(validate)*1_000_000)
                let commit = Date()
                try await store.acknowledgeVO2(receipt)
                anchorUs += Int(Date().timeIntervalSince(commit)*1_000_000)
            }
            print("M4B4_COMPONENT count=\(count) normalize_us=\(normalizeUs) outbox_us=\(persistenceUs) ack_validation_us=\(ackUs) validated_anchor_commit_us=\(anchorUs)")
        }
    }
}

/// UA1-R3A: the two real WorkoutActivity metadata keys are preserved exactly
/// under registry version 2 and stay Activity-scope only. Native carriers are
/// reproduced synthetically; no real metadata value is used.
final class WorkoutMetadataRegistryNativeTests: XCTestCase {
    private let integerKey = "WOIntervalStepSuccessful"
    private let textKey = "WOIntervalStepKeyPath"

    func testOpaqueIntegerAcceptsExactSignedCarrier() throws {
        let value = try XCTUnwrap(Normalizer.workoutMetadata([integerKey: NSNumber(value: Int64(1))], scope: .activity))
        XCTAssertEqual(value[integerKey], .int(1))
        // Sign is not interpreted: the value is preserved, not domain-filtered.
        let negative = try XCTUnwrap(Normalizer.workoutMetadata([integerKey: NSNumber(value: Int64(-1))], scope: .activity))
        XCTAssertEqual(negative[integerKey], .int(-1))
        let large = try XCTUnwrap(Normalizer.workoutMetadata([integerKey: NSNumber(value: Int64(9_000_000_000))], scope: .activity))
        XCTAssertEqual(large[integerKey], .int(9_000_000_000))
    }

    func testOpaqueIntegerRejectsWrongCarrierAndOverflow() {
        for metadata: [String: Any] in [[integerKey: NSNumber(value: 1.5)],
                                        [integerKey: NSNumber(value: true)],
                                        [integerKey: NSNumber(value: Double(9_300_000_000_000_000_000))],
                                        [integerKey: NSNumber(value: UInt64.max)],
                                        [integerKey: "1"],
                                        [integerKey: [1]]] {
            XCTAssertThrowsError(try Normalizer.workoutMetadata(metadata, scope: .activity), "accepted \(metadata)")
        }
    }

    func testOpaqueTextIsPreservedExactly() throws {
        let value = try XCTUnwrap(Normalizer.workoutMetadata([textKey: "synthetic-step-path"], scope: .activity))
        XCTAssertEqual(value[textKey], .string("synthetic-step-path"))
        // No trimming, case folding or Unicode normalization.
        let exact = try XCTUnwrap(Normalizer.workoutMetadata([textKey: " Synthetic-步-1 "], scope: .activity))
        XCTAssertEqual(exact[textKey], .string(" Synthetic-步-1 "))
    }

    func testOpaqueTextRejectsEmptyOversizedAndControl() {
        for text in ["", String(repeating: "a", count: 65), "synthetic\npath", "synthetic\u{7f}path"] {
            XCTAssertThrowsError(try Normalizer.workoutMetadata([textKey: text], scope: .activity), "accepted \(text.count)")
        }
        XCTAssertThrowsError(try Normalizer.workoutMetadata([textKey: NSNumber(value: 7)], scope: .activity))
    }

    func testOpaqueKeysAreActivityScopeOnly() {
        XCTAssertThrowsError(try Normalizer.workoutMetadata([integerKey: NSNumber(value: 1)], scope: .workout)) { error in
            XCTAssertEqual(error as? SyncFailure, .invalid("metadata_requires_review"))
        }
        for scope in [WorkoutMetadataRegistry.Scope.activityEvent, .workoutEvent, .route, .observation] {
            XCTAssertThrowsError(try Normalizer.workoutMetadata([textKey: "synthetic-step-path"], scope: scope), "accepted at \(scope)")
        }
    }

    func testUnknownKeysStillFailClosedAtEveryScope() {
        for scope in [WorkoutMetadataRegistry.Scope.workout, .activity, .activityEvent, .workoutEvent, .route] {
            XCTAssertThrowsError(try Normalizer.workoutMetadata(["synthetic_future_key": "synthetic"], scope: scope)) { error in
                XCTAssertEqual(error as? SyncFailure, .invalid("metadata_requires_review"))
            }
        }
    }

    func testVersionOneKeysStillWorkAtEveryScope() throws {
        for scope in [WorkoutMetadataRegistry.Scope.workout, .activity, .activityEvent, .workoutEvent] {
            let value = try XCTUnwrap(Normalizer.workoutMetadata([HKMetadataKeyTimeZone: "Etc/UTC", HKMetadataKeyIndoorWorkout: true], scope: scope))
            XCTAssertEqual(value[HKMetadataKeyTimeZone], .string("Etc/UTC"))
            XCTAssertEqual(value[HKMetadataKeyIndoorWorkout], .bool(true))
        }
        let route = try XCTUnwrap(Normalizer.workoutMetadata([HKMetadataKeyIndoorWorkout: false], scope: .route))
        XCTAssertEqual(route[HKMetadataKeyIndoorWorkout], .bool(false))
        XCTAssertThrowsError(try Normalizer.workoutMetadata([HKMetadataKeyAverageMETs: HKQuantity(unit: .meter(), doubleValue: 1)], scope: .route))
    }

    /// The blocker itself: a Workout whose Activity carries the two real keys
    /// must now normalise instead of throwing metadata_requires_review, while
    /// an unknown Activity key still stops the upload.
    func testIntegrityEventAcceptsActivityKeysAndStillRejectsUnknownOnes() throws {
        let start = Date(timeIntervalSince1970: 1_793_059_200), end = start.addingTimeInterval(60)
        let activityMetadata: [String: Any] = [textKey: "synthetic-step-path", integerKey: NSNumber(value: Int64(1))]
        let activity = try Normalizer.workoutMetadata(activityMetadata, scope: .activity)
        XCTAssertNotNil(activity)
        // Unknown key at Activity scope keeps the pre-existing fail-closed rule.
        XCTAssertThrowsError(try Normalizer.workoutMetadata(["synthetic_future_key": 1], scope: .activity))
        // A Workout-level event with registry version 1 metadata still normalises.
        let workout = HKWorkout(activityType: .running, start: start, end: end, duration: 60, totalEnergyBurned: nil, totalDistance: nil,
                                metadata: [HKMetadataKeyIndoorWorkout: false, HKMetadataKeyTimeZone: "Etc/UTC"])
        XCTAssertNoThrow(try Normalizer.integrityEvent(workout))
        XCTAssertThrowsError(try Normalizer.integrityEvent(HKWorkout(activityType: .running, start: start, end: end, duration: 60,
                                                                   totalEnergyBurned: nil, totalDistance: nil,
                                                                   metadata: ["synthetic_future_key": 1]))) { error in
            XCTAssertEqual(error as? SyncFailure, .invalid("metadata_requires_review"))
        }
    }

    /// The per-object bound still exists and cannot be exceeded by the registry.
    func testPerObjectMetadataBoundIsUnchanged() {
        XCTAssertLessThanOrEqual(WorkoutMetadataRegistry.entries.count, WorkoutMetadataRegistry.maxKeysPerObject)
        XCTAssertEqual(WorkoutMetadataRegistry.maxKeysPerObject, 64)
        let all = Dictionary(uniqueKeysWithValues: WorkoutMetadataRegistry.entries
            .filter { entry in
                guard entry.scopes.contains(.activity) else { return false }
                if case .quantity = entry.kind { return false }
                return true
            }
            .map { ($0.key, $0.kind == .boolean ? (true as Any) : ($0.kind == .signedInteger ? (NSNumber(value: Int64(1)) as Any) : ("synthetic" as Any))) })
        XCTAssertNoThrow(try Normalizer.workoutMetadata(all, scope: .activity))
    }
}

extension NormalizerTests {
    @MainActor func testLocalTrainingRejectsWrongDatasetAndReconnectCannotUseNormalSession() async throws {
        let dataset = UUID().uuidString.lowercased(), epoch = UUID().uuidString.lowercased()
        let namespace = UUID()
        let secret = try ClientConfiguration.validatedSecret(baseURL: "https://synthetic.invalid", collectorEpoch: epoch, token: "synthetic-local-token")
        let hello = JSON.object(["datasetID": .string(dataset), "collectorEpoch": .string(epoch),
            "serviceID": .string(UUID().uuidString.lowercased()), "datasetEpoch": .string(UUID().uuidString.lowercased())])
        let model = ProductModel()
        do {
            try await model.configureLocalAcceptance(secret: secret, namespace: namespace, hello: hello, expectedDatasetSHA256: String(repeating: "0", count: 64))
            XCTFail("wrong dataset accepted")
        } catch { XCTAssertEqual(error as? SyncFailure, .invalid("local_acceptance_identity_mismatch")) }
        XCTAssertFalse(model.configured)
        let name = "local-acceptance-" + namespace.uuidString.lowercased()
        let support = try FileManager.default.url(for: .applicationSupportDirectory, in: .userDomainMask, appropriateFor: nil, create: true)
        defer {
            try? FileManager.default.removeItem(at: support.appendingPathComponent("RAIV2Product").appendingPathComponent(name))
            if let cache = FileManager.default.urls(for: .cachesDirectory, in: .userDomainMask).first {
                try? FileManager.default.removeItem(at: cache.appendingPathComponent("RAIProductHome-" + name + ".json"))
            }
        }
        try await model.configureLocalAcceptance(secret: secret, namespace: namespace, hello: hello, expectedDatasetSHA256: Wire.hash(Data(dataset.utf8)))
        XCTAssertTrue(model.configured)
        await model.reconnect()
        XCTAssertFalse(model.configured)
        XCTAssertEqual(model.error, "本机验收连接已关闭，请重新打开验收页面。")
    }
}

// Resting-HR history: against a server advertising dailyHistoryVersion=1 the
// coordinator adds one bounded history flow behind the forward flow, queries
// HealthKit with that fixed window and uploads it as its own stream; without
// the capability nothing beyond the forward flows is created or sent.
private class DailyHandshake: URLProtocol, @unchecked Sendable {
    class var history: Bool { true }
    override class func canInit(with request: URLRequest) -> Bool { true }
    override class func canonicalRequest(for request: URLRequest) -> URLRequest { request }
    override func startLoading() {
        let s = CoordinatorReplies.identity
        var capabilities: [String: JSON] = ["workoutPayloadVersion": .int(6), "workoutUUIDIngestVersion": .int(1),
            "workoutUUIDIngestAccepting": .bool(true), "sampleTypes": .array(HealthKitClient.quantityTypes.map { .string($0.identifier) }),
            "dailyFactsVersion": .int(1), "dailyFactTypes": .array(DailyHealth.types.map(JSON.string)), "dailyMaxChanges": .int(500), "dailyMaxBytes": .int(524288)]
        if Self.history {
            capabilities["dailyHistoryVersion"] = .int(1); capabilities["dailyHistoryTypes"] = .array([.string(DailyHealth.rhr)])
            capabilities["dailyHistoryLookbackDays"] = .int(430)
        }
        let body: JSON = .object(["protocolVersion": .int(3), "serviceID": .string(s.serviceID), "datasetID": .string(s.datasetID), "datasetEpoch": .string(s.datasetEpoch),
            "datasetStatus": .string("active"), "capabilities": .object(capabilities),
            "limits": .object(["requests": .object(["upload": .object(["device": .object(["perMinute": .int(600), "burst": .int(20)])])])])])
        client?.urlProtocol(self, didReceive: HTTPURLResponse(url: request.url!, statusCode: 200, httpVersion: nil, headerFields: ["Content-Type": "application/json"])!, cacheStoragePolicy: .notAllowed)
        client?.urlProtocol(self, didLoad: try! body.data()); client?.urlProtocolDidFinishLoading(self)
    }
    override func stopLoading() {}
}
private final class DailyHandshakeWithoutHistory: DailyHandshake, @unchecked Sendable {
    override class var history: Bool { false }
}
private final class DailyBodyUploader: FileUploader, Sendable {
    let bodies = Mutex<[JSON]>([])
    func response(_ request: URLRequest, file: URL, identity: String) async throws -> UploadResponse {
        let raw = try Data(contentsOf: file), body = try JSON.decode(raw)
        bodies.withLock { $0.append(body) }
        var fields = body.fields.filter { ["version", "batchID", "datasetID", "datasetEpoch", "collectorEpoch", "streamID", "clientSeq"].contains($0.key) }
        fields["requestSHA256"] = .string(Wire.hash(raw)); fields["ingestStatus"] = .string("committed"); fields["commitRevision"] = .int(1)
        fields["deleteStatus"] = .string("none"); fields["analysisStatus"] = .string("awaiting_model_implementation")
        fields["counts"] = .object(["inserted": .int(1), "unchanged": .int(0), "deleted": .int(0), "tombstoned": .int(0), "suppressed": .int(0)])
        return UploadResponse(data: try JSON.object(fields).data(), status: 200, contentType: "application/json")
    }
    func upload(_ request: URLRequest, file: URL, identity: String) async throws -> (Data, Int, TimeInterval?) { let r = try await response(request, file: file, identity: identity); return (r.data, r.status, r.retryAfter) }
}
private actor WindowedDailyHealth: HealthKitReading {
    struct Call: Sendable { let type: String; let start: Date; let end: Date?; let anchored: Bool }
    private(set) var calls: [Call] = []
    func authorize() async throws { }
    func workout(_ id: String) async throws -> HKWorkout? { nil }
    func read(type: HKSampleType, anchor: Data?, workout: HKWorkout?) async throws -> HealthPage { throw SyncFailure.invalid("workout_channel_unexpected") }
    func route(_ route: HKWorkoutRoute, directory: URL) async throws -> PreparedRoute { throw SyncFailure.invalid("unused") }
    func series(_ sample: HKQuantitySample, scope: Scope, store: OutboxStore) async throws -> [OutboxOperation] { throw SyncFailure.invalid("unused") }
    func readDaily(type: HKSampleType, anchor: Data?, start: Date, end: Date?, limit: Int) async throws -> HealthPage {
        calls.append(Call(type: type.identifier, start: start, end: end, anchored: anchor != nil))
        // One sample inside the queried window on the first page.
        let date = end.map { $0.addingTimeInterval(-10 * 86_400) } ?? start.addingTimeInterval(86_400)
        var samples: [HKSample] = []
        if anchor == nil {
            if type.identifier == DailyHealth.sleep { samples = [HKCategorySample(type: HKCategoryType(.sleepAnalysis), value: 3, start: date, end: date.addingTimeInterval(3600))] }
            else { let unit: HKUnit = type.identifier == DailyHealth.hrv ? .secondUnit(with: .milli) : .count().unitDivided(by: .minute()); samples = [HKQuantitySample(type: type as! HKQuantityType, quantity: HKQuantity(unit: unit, doubleValue: 50), start: date, end: date)] }
        }
        return HealthPage(samples: samples, deleted: [], anchor: try NSKeyedArchiver.archivedData(withRootObject: HKQueryAnchor(fromValue: calls.count), requiringSecureCoding: true), limit: limit)
    }
}
extension NormalizerTests {
    private func runDailySync(_ handshake: AnyClass) async throws -> (LocalState, [JSON], [WindowedDailyHealth.Call]) {
        let dir = FileManager.default.temporaryDirectory.appendingPathComponent("rai-daily-history-" + Wire.id()); defer { try? FileManager.default.removeItem(at: dir) }
        let store = try OutboxStore(directory: dir), health = WindowedDailyHealth(), uploader = DailyBodyUploader()
        try await store.bind(CoordinatorReplies.identity)
        let config = URLSessionConfiguration.ephemeral; config.protocolClasses = [handshake]
        let coordinator = SyncCoordinator(store: store, health: health, session: URLSession(configuration: config))
        let secret = ClientConfiguration.Secret(configuration: .init(baseURL: URL(string: "https://synthetic.invalid")!, collectorEpoch: CoordinatorReplies.identity.collectorEpoch), token: "synthetic")
        try await coordinator.syncDaily(secret: secret, transfers: uploader)
        return (await store.snapshot(), uploader.bodies.withLock { $0 }, await health.calls)
    }
    func testRestingHRHistoryFlowUploadsItsFixedWindow() async throws {
        let (state, bodies, calls) = try await runDailySync(DailyHandshake.self)
        let key = DailyHealth.historyKey(DailyHealth.rhr)
        let forward = try XCTUnwrap(state.daily?[DailyHealth.rhr]), history = try XCTUnwrap(state.daily?[key])
        XCTAssertEqual(history.queryEndUs, forward.bootstrapStartUs)
        XCTAssertNotNil(history.anchor); XCTAssertNil(history.pending); XCTAssertEqual(history.sequence, 2); XCTAssertNil(history.error)
        XCTAssertTrue(DailyHealth.types.allSatisfy { state.daily?[$0]?.anchor != nil && state.daily?[$0]?.queryEndUs == nil })
        let historyBodies = bodies.filter { $0["queryEndUs"] != .null }
        XCTAssertEqual(historyBodies.count, 1); XCTAssertEqual(bodies.count, 4)
        let body = try XCTUnwrap(historyBodies.first)
        XCTAssertEqual(body["sampleType"].text, DailyHealth.rhr); XCTAssertEqual(body["streamID"].text, history.streamID)
        XCTAssertEqual(body["queryEndUs"].integer, forward.bootstrapStartUs); XCTAssertEqual(body["bootstrapStartUs"].integer, history.bootstrapStartUs)
        XCTAssertEqual(body["queryFingerprint"].text, history.fingerprint); XCTAssertEqual(body["facts"].list.count, 1)
        let fact = try XCTUnwrap(body["facts"].list.first)
        XCTAssertLessThanOrEqual(try XCTUnwrap(fact["startUs"].integer), forward.bootstrapStartUs)
        let historyCall = try XCTUnwrap(calls.first { $0.type == DailyHealth.rhr && $0.end != nil })
        XCTAssertEqual(Int64((historyCall.end!.timeIntervalSince1970 * 1_000_000).rounded()), forward.bootstrapStartUs)
        XCTAssertEqual(calls.filter { $0.end != nil }.count, 1)
        XCTAssertTrue(calls.filter { $0.end != nil }.allSatisfy { $0.type == DailyHealth.rhr })
    }
    func testOlderServerGetsNoHistoryFlow() async throws {
        let (state, bodies, calls) = try await runDailySync(DailyHandshakeWithoutHistory.self)
        XCTAssertNil(state.daily?[DailyHealth.historyKey(DailyHealth.rhr)])
        XCTAssertEqual(bodies.count, 3); XCTAssertTrue(bodies.allSatisfy { $0["queryEndUs"] == .null })
        XCTAssertTrue(calls.allSatisfy { $0.end == nil })
    }
}

private final class HeldDetailRequests: @unchecked Sendable {
    private let lock = NSLock()
    private var slots: [String: WorkoutDetailReplies?] = [:]

    func hold(_ path: String) { lock.withLock { slots[path] = .some(nil) } }
    func capture(_ request: WorkoutDetailReplies, at path: String) -> Bool {
        lock.withLock {
            guard slots.keys.contains(path) else { return false }
            slots[path] = .some(request)
            return true
        }
    }
    func received(_ path: String) -> Bool { lock.withLock { (slots[path] ?? nil) != nil } }
    func take(_ path: String) -> WorkoutDetailReplies? { lock.withLock { slots.removeValue(forKey: path) ?? nil } }
}

private final class WorkoutDetailReplies: URLProtocol, @unchecked Sendable {
    static let held = HeldDetailRequests()

    override class func canInit(with request: URLRequest) -> Bool { true }
    override class func canonicalRequest(for request: URLRequest) -> URLRequest { request }

    override func startLoading() {
        let path = request.url!.path
        if !Self.held.capture(self, at: path) { finish() }
    }
    override func stopLoading() {}

    func finish(status: Int = 200) {
        let parts = request.url!.pathComponents
        let id = parts[3]
        let body: Data
        switch parts.last {
        case "detail":
            body = Data("""
            {"workout":{"workoutID":"\(id)","startedAtUs":1700000000000000,"endedAtUs":1700000030000000,
              "durationS":30,"elapsedS":30,"activityType":37,"sessionType":"","sourceCategory":"","analysisStatus":"published",
              "analysisAvailable":true,"modelVersion":"","assessmentStatus":"","heartRateSampleCount":0,"routePointCount":0,
              "stimulusType":"","missingReasons":[],"explanationCodes":[]},
              "summary":{"coveredSplits":0,"totalSplits":0},"route":{"points":[],"kilometerMarkers":[],"pointCount":0}}
            """.utf8)
        case "series":
            let series = try! JSONEncoder().encode(WorkoutSeriesBundle.empty)
            body = Data("""
            {"workoutID":"\(id)","startedAtUs":1700000000000000,"endedAtUs":1700000030000000,
             "durationS":30,"splits":[],"segments":[],"segmentNote":"","hasMeasuredWorkoutSteps":false,
             "series":\(String(decoding: series, as: UTF8.self))}
            """.utf8)
        case "freshness":
            body = Data("""
            {"workoutID":"\(id)","facts":{"committedAt":"","lastBatchAt":"","batches":1},
             "analysis":{"status":"published","available":true,"jobID":"","publishedAt":""},
             "series":[],"completeness":"complete","deliveryState":"","analysisState":"","stabilityState":""}
            """.utf8)
        default:
            body = Data("{\"workoutID\":\"\(id)\",\"paceAnalysis\":null}".utf8)
        }
        client?.urlProtocol(self, didReceive: HTTPURLResponse(url: request.url!, statusCode: status, httpVersion: nil,
            headerFields: ["Content-Type": "application/json"])!, cacheStoragePolicy: .notAllowed)
        client?.urlProtocol(self, didLoad: status == 200 ? body : Data("{\"error\":{\"code\":\"synthetic_error\"}}".utf8))
        client?.urlProtocolDidFinishLoading(self)
    }
}

extension NormalizerTests {
    @MainActor func testOlderWorkoutDetailRequestsCannotReplaceTheSelectedWorkout() async throws {
        let config = URLSessionConfiguration.ephemeral
        config.protocolClasses = [WorkoutDetailReplies.self]
        let session = URLSession(configuration: config)
        defer { session.invalidateAndCancel() }
        let model = ProductModel()
        let collector = Wire.id()
        let dataset = Wire.id()
        let namespace = UUID()
        let secret = ClientConfiguration.Secret(configuration: .init(baseURL: URL(string: "https://synthetic.invalid")!,
            collectorEpoch: collector), token: "synthetic")
        let hello: JSON = .object(["collectorEpoch": .string(collector), "datasetID": .string(dataset)])
        let directory = try XCTUnwrap(FileManager.default.urls(for: .cachesDirectory, in: .userDomainMask).first)
            .appendingPathComponent("RAIProductHome-local-acceptance-" + namespace.uuidString.lowercased() + ".details")
        defer { try? FileManager.default.removeItem(at: directory) }
        try await model.configureLocalAcceptance(secret: secret, namespace: namespace, hello: hello,
            expectedDatasetSHA256: Wire.hash(Data(dataset.utf8)), session: session)

        for (endpoint, response) in [("detail", 200), ("pace-analysis", 200), ("detail", 409)] {
            let a = Wire.id(), b = Wire.id()
            let path = "/v2/workouts/\(a)/\(endpoint)"
            WorkoutDetailReplies.held.hold(path)
            let older = Task { await model.loadWorkoutDetail(a) }
            for _ in 0..<500 {
                if WorkoutDetailReplies.held.received(path) && (endpoint != "pace-analysis" || model.workoutDetail?.workout.workoutID == a) {
                    break
                }
                try await Task.sleep(for: .milliseconds(10))
            }
            let held = try XCTUnwrap(WorkoutDetailReplies.held.take(path))
            await model.loadWorkoutDetail(b)
            held.finish(status: response)
            await older.value
            XCTAssertEqual(model.workoutDetail?.workout.workoutID, b)
            XCTAssertEqual(model.workoutSeries?.workoutID, b)
            XCTAssertEqual(model.workoutFreshness?.workoutID, b)
            XCTAssertNil(model.workoutDetailError)
            XCTAssertNil(model.paceAnalysisLoadingID)
            XCTAssertFalse(model.workoutDetailLoading)
            let disk = WorkoutDetailDiskCache(directory: directory)
            XCTAssertEqual(disk.load(b)?.series?.workoutID, b)
            XCTAssertNil(disk.load(a))
        }
    }
}
