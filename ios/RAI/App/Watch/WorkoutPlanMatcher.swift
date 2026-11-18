import Foundation
import HealthKit
import WorkoutKit

/// Read-only: the WorkoutKit plan a synced HealthKit Workout was started
/// from. Used to recognize the field test the App sent to Apple Watch; the
/// plan ID stays on this device and is never uploaded. The query and the plan
/// read stay in this function so no HealthKit object crosses an actor.
enum WorkoutPlanMatcher {
  static func planID(workoutID: String) async -> UUID? {
    guard let uuid = UUID(uuidString: workoutID) else { return nil }
    let query = HKSampleQueryDescriptor(predicates: [.workout(HKQuery.predicateForObject(with: uuid))], sortDescriptors: [], limit: 1)
    guard let workout = try? await query.result(for: HKHealthStore()).first else { return nil }
    return try? await workout.workoutPlan?.id
  }
}
