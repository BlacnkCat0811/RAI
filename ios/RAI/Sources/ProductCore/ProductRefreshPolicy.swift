import Foundation

/// When the home refreshes on its own. There is no fixed polling: the home is
/// read when the App comes to the foreground (throttled), after an upload
/// (backing off until the server shows the result) and while the server
/// recomputes today's model release (backing off until it is published).
public enum ProductRefreshPolicy {
  /// A return to the foreground within this time of the last successful
  /// refresh reads nothing, unless something was uploaded or is pending since.
  public static let foregroundInterval: TimeInterval = 60

  public static func foregroundRefreshDue(lastSuccess: Date?, lastUpload: Date?, hasPendingWrites: Bool, now: Date) -> Bool {
    guard let lastSuccess, !hasPendingWrites else { return true }
    if let lastUpload, lastUpload >= lastSuccess { return true }
    let age = now.timeIntervalSince(lastSuccess)
    return age < 0 || age >= foregroundInterval
  }

  /// Home refreshes after an upload, as delays between them (about 2.5 min in
  /// all). Ingest takes about a second and today's warm recompute about one
  /// more, so the result usually shows at the first or second step.
  public static let afterUploadDelays: [TimeInterval] = [3, 5, 10, 20, 40, 60]
  /// Only uploads this recent are followed.
  public static let followUploadWithin: TimeInterval = 180

  /// Athlete re-reads while today's release is recomputed: quick at first,
  /// then every 15 s, for about 4 minutes in all.
  public static let recomputeDelays: [TimeInterval] = [3, 5, 8, 12] + Array(repeating: 15, count: 14)
}

extension ProductSnapshot {
  /// Whether this refresh shows the server has taken in an upload made when
  /// `before` was on screen: the Workout list or the athlete model changed, or
  /// the athlete model is being recomputed (its own watch takes over then).
  public func showsUploadResult(since before: ProductSnapshot) -> Bool {
    athleteUpdating || workouts != before.workouts || athlete != before.athlete
  }
}
