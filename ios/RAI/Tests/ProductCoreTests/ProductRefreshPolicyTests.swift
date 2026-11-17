import Foundation
import SyncCore
import Testing
@testable import ProductCore

@Suite struct ProductRefreshPolicyTests {
  private let now = Date(timeIntervalSince1970: 1_800_000_000)

  @Test func foregroundRefreshIsThrottledUnlessSomethingChanged() {
    let due = ProductRefreshPolicy.foregroundRefreshDue
    // Never refreshed yet, or something is waiting to be written.
    #expect(due(nil, nil, false, now))
    #expect(due(now.addingTimeInterval(-5), nil, true, now))
    // Back within a minute with nothing new: no reads.
    #expect(!due(now.addingTimeInterval(-5), nil, false, now))
    #expect(!due(now.addingTimeInterval(-59), now.addingTimeInterval(-120), false, now))
    // An upload since the last refresh, an old refresh or a clock moved back.
    #expect(due(now.addingTimeInterval(-5), now.addingTimeInterval(-2), false, now))
    #expect(due(now.addingTimeInterval(-60), nil, false, now))
    #expect(due(now.addingTimeInterval(30), nil, false, now))
  }

  @Test func backOffSchedulesStayQuickFirstAndBounded() {
    let upload = ProductRefreshPolicy.afterUploadDelays
    #expect(upload.first == 3)
    #expect(upload == upload.sorted())
    #expect(upload.reduce(0, +) <= 180)
    let recompute = ProductRefreshPolicy.recomputeDelays
    #expect(recompute.first == 3)
    #expect(recompute.max() == 15)
    // The former watch read for 16 × 15 s = 4 min.
    #expect(abs(recompute.reduce(0, +) - 240) <= 5)
  }

  @Test func uploadResultShowsAsListOrModelChange() {
    let workout: JSON = .object(["workoutID": .string("a"), "startUs": .number(1)])
    var before = ProductSnapshot()
    before.workouts = [ProductWorkout(workout)]
    var same = ProductSnapshot()
    same.workouts = [ProductWorkout(workout)]
    #expect(!same.showsUploadResult(since: before))
    var updating = same
    updating.athleteUpdating = true
    #expect(updating.showsUploadResult(since: before))
    var listed = same
    listed.workouts.insert(ProductWorkout(.object(["workoutID": .string("b"), "startUs": .number(2)])), at: 0)
    #expect(listed.showsUploadResult(since: before))
  }

  @Test func arrivedReadsApplyAloneAndKeepLastGoodOnFailure() {
    var previous = ProductSnapshot()
    previous.plan = .object(["planID": .string("old")])
    previous.overview = .object(["today": .string("2026-11-16")])
    previous.workouts = [ProductWorkout(.object(["workoutID": .string("a"), "startUs": .number(1)]))]
    previous.failures["overview"] = "connection_unavailable"
    // Only the plan and the list have landed; the list failed.
    let partial = ProductAPI.assemble([
      "plan": .success(.object(["planID": .string("new")])),
      "workouts": .failure(UploadError(code: "database_statement_timeout_or_cancel", status: 503)),
    ])
    #expect(partial.failures == ["workouts": "database_statement_timeout_or_cancel"])
    let shown = previous.applyingArrived(partial, keys: ["plan", "workouts"])
    #expect(shown.plan.string("planID") == "new")
    #expect(shown.workouts == previous.workouts)
    #expect(shown.overview == previous.overview)
    #expect(shown.failures == ["overview": "connection_unavailable", "workouts": "database_statement_timeout_or_cancel"])
    // All four applied match the complete refresh's rule.
    let complete = ProductAPI.assemble([
      "plan": .success(.object(["planID": .string("new")])),
      "overview": .success(.object(["today": .string("2026-11-17")])),
      "workouts": .success(.object(["items": .array([]), "next": .string("")])),
      "athlete": .failure(UploadError(code: "not_product_activated", status: 409)),
    ])
    let applied = previous.applyingArrived(complete, keys: ["plan", "overview", "workouts", "athlete"])
    let full = complete.keepingLastGood(from: previous).keepingPublishedAthlete(from: previous)
    #expect(applied.plan == full.plan && applied.overview == full.overview && applied.workouts == full.workouts)
    #expect(applied.athlete == full.athlete && applied.athleteUpdating == full.athleteUpdating)
    #expect(applied.failures == full.failures)
  }
}
