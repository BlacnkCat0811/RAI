import Foundation
import HealthKit
import ProductCore
import SwiftUI
import WorkoutKit

/// The Apple Watch hand-off layer, shared by field tests now and, later, by
/// training-plan scheduling. This directory is the only place allowed to
/// import WorkoutKit (scripts/check-product-boundaries.py). It maps the
/// server's neutral structure to WorkoutKit and shows the system workout
/// preview, from which the user adds it to Apple Watch (on iPhone WorkoutKit
/// hands workouts over through that sheet). It never schedules onto the watch calendar
/// (that stays disallowed until the plan-scheduling design adds it with its own
/// authorization) and never writes HealthKit.
enum WatchWorkoutPublisher {
  enum Failure: Error, Equatable {
    case unsupportedActivity
    case emptyWorkout
  }

  static func plan(_ workout: ProductCore.WatchWorkout, id: UUID) throws -> WorkoutPlan {
    guard workout.activity == "running" else { throw Failure.unsupportedActivity }
    guard !workout.blocks.isEmpty, workout.blocks.allSatisfy({ !$0.steps.isEmpty }) else { throw Failure.emptyWorkout }
    let location: HKWorkoutSessionLocationType = workout.location == "indoor" ? .indoor : .outdoor
    let custom = CustomWorkout(
      activity: .running, location: location, displayName: workout.displayName,
      warmup: workout.warmup.map { WorkoutStep(goal: goal($0.goal), alert: alert($0)) },
      blocks: workout.blocks.map { block in
        IntervalBlock(
          steps: block.steps.map { IntervalStep($0.kind == "recovery" ? .recovery : .work, goal: goal($0.goal), alert: alert($0)) },
          iterations: max(1, block.iterations))
      },
      cooldown: workout.cooldown.map { WorkoutStep(goal: goal($0.goal), alert: alert($0)) })
    return WorkoutPlan(.custom(custom), id: id)
  }

  /// Checks that the structure maps to WorkoutKit before the preview opens.
  static func validate(_ workout: ProductCore.WatchWorkout) throws {
    _ = try plan(workout, id: UUID())
  }

  static func message(_ error: any Error) -> String {
    switch error as? Failure {
    case .unsupportedActivity: return "不支持的运动类型"
    case .emptyWorkout: return "训练结构为空"
    case nil: return "手表不可用或系统版本不支持"
    }
  }

  private static func goal(_ g: ProductCore.WatchGoal) -> WorkoutGoal {
    switch g.type {
    case "time": if let s = g.seconds, s > 0 { return .time(s, .seconds) }
    case "distance": if let m = g.meters, m > 0 { return .distance(m, .meters) }
    default: break
    }
    return .open
  }

  private static func alert(_ step: ProductCore.WatchStep) -> (any WorkoutAlert)? {
    guard let r = step.speedRange, r.low > 0, r.high >= r.low else { return nil }
    let metric: WorkoutAlertMetric = step.speedMetric == "current" ? .current : .average
    let low = Measurement(value: r.low, unit: UnitSpeed.metersPerSecond)
    let high = Measurement(value: r.high, unit: UnitSpeed.metersPerSecond)
    return SpeedRangeAlert(target: low...high, metric: metric)
  }
}

/// A neutral request to preview a guided workout; holds no WorkoutKit type so
/// callers outside this directory can create it.
struct WatchPreviewRequest: Identifiable, Equatable {
  let id: UUID
  let workout: ProductCore.WatchWorkout
}

extension View {
  /// Presents the system workout preview (add to Apple Watch) for `request`.
  func watchWorkoutPreview(_ request: Binding<WatchPreviewRequest?>) -> some View {
    modifier(WatchWorkoutPreviewModifier(request: request))
  }
}

/// The preview hangs off a background view so presenting it never changes
/// the identity of the page; it is shown only after that view has mounted
/// with the plan, so SwiftUI sees a false-to-true presentation change.
private struct WatchWorkoutPreviewModifier: ViewModifier {
  @Binding var request: WatchPreviewRequest?
  @State private var plan: WorkoutPlan?
  @State private var shown = false
  func body(content: Content) -> some View {
    content
      .background {
        if let plan {
          Color.clear.workoutPreview(plan, isPresented: $shown)
            .task(id: plan.id) { shown = true }
        }
      }
      .onChange(of: request) { _, new in
        guard let new, let built = try? WatchWorkoutPublisher.plan(new.workout, id: new.id) else {
          shown = false
          plan = nil
          request = nil
          return
        }
        plan = built
      }
      .onChange(of: shown) { _, now in
        if !now { request = nil }
      }
  }
}
