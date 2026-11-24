import Foundation

/// Display-only coordinate projection for Apple MapKit.
///
/// HealthKit routes and the RAI server store canonical WGS-84 coordinates so
/// distance, elevation and model inputs never depend on a map provider. On
/// mainland China basemaps (AutoNavi / GCJ-02), Apple MapKit does not shift
/// developer-supplied polylines or annotations automatically, so mainland
/// coordinates are converted to GCJ-02 at display time while coordinates
/// outside mainland China (including Hong Kong, Macau and Taiwan) stay raw.
public enum MapCoordinate {
  public struct Point: Equatable, Sendable {
    public let latitude: Double
    public let longitude: Double

    public init(latitude: Double, longitude: Double) {
      self.latitude = latitude
      self.longitude = longitude
    }
  }

  private struct Region: Sendable {
    let west: Double
    let east: Double
    let south: Double
    let north: Double

    func contains(latitude: Double, longitude: Double) -> Bool {
      latitude >= south && latitude <= north && longitude >= west && longitude <= east
    }
  }

  // Bounding boxes covering mainland China (including Hainan) minus Hong Kong,
  // Macau, Taiwan and adjacent foreign areas.
  private static let mainlandInclude: [Region] = [
    Region(west: 79.4462, east: 96.3300, south: 42.8899, north: 49.2204),
    Region(west: 109.6872, east: 135.0002, south: 45.4478, north: 54.1415),
    Region(west: 73.1246, east: 124.1433, south: 35.8618, north: 42.8899),
    Region(west: 82.9684, east: 135.0885, south: 39.3762, north: 45.4478),
    Region(west: 78.5877, east: 122.8434, south: 22.1500, north: 35.8618),
    Region(west: 99.0000, east: 106.0125, south: 21.1400, north: 22.1500),
    Region(west: 106.0125, east: 107.8000, south: 21.8500, north: 22.1500),
    Region(west: 107.8000, east: 121.1600, south: 18.1632, north: 22.1500),
  ]

  private static let mainlandExclude: [Region] = [
    // Hong Kong (keeping Shenzhen north of the Shenzhen River inside mainland).
    Region(west: 113.8250, east: 114.4410, south: 22.1430, north: 22.5020),
    Region(west: 114.1300, east: 114.4410, south: 22.5020, north: 22.5450),
    // Macau (keeping Zhuhai north of Gongbei inside mainland).
    Region(west: 113.5270, east: 113.5980, south: 22.1050, north: 22.2170),
    // Taiwan and Penghu.
    Region(west: 119.3000, east: 122.1000, south: 21.8500, north: 25.3500),
    // Northern India / Nepal / Bhutan / Bangladesh / northern Myanmar south of Tibet.
    Region(west: 78.5877, east: 97.3500, south: 22.1500, north: 27.9500),
    // Northern Vietnam (Red River Delta).
    Region(west: 102.0000, east: 106.0125, south: 21.1400, north: 21.7000),
    // Korean Peninsula & Sea of Japan corners overlapping the northeast box.
    Region(west: 124.5000, east: 135.0885, south: 39.3762, north: 41.3000),
    Region(west: 130.7000, east: 135.0885, south: 41.3000, north: 42.6500),
  ]

  private static let semiMajorAxis = 6_378_245.0
  private static let eccentricitySquared = 0.00669342162296594323

  /// Returns true when the coordinate falls inside mainland China, where
  /// Apple MapKit renders AutoNavi's GCJ-02 basemap.
  public static func isInMainlandChina(latitude: Double, longitude: Double) -> Bool {
    guard latitude.isFinite, longitude.isFinite,
          (-90.0...90.0).contains(latitude), (-180.0...180.0).contains(longitude)
    else { return false }
    guard mainlandInclude.contains(where: { $0.contains(latitude: latitude, longitude: longitude) }) else {
      return false
    }
    return !mainlandExclude.contains(where: { $0.contains(latitude: latitude, longitude: longitude) })
  }

  /// Projects a WGS-84 coordinate for MapKit display. Mainland China coordinates
  /// are shifted to GCJ-02; all other coordinates are returned unchanged.
  public static func forMapDisplay(latitude: Double, longitude: Double) -> Point {
    guard isInMainlandChina(latitude: latitude, longitude: longitude) else {
      return Point(latitude: latitude, longitude: longitude)
    }
    var dLat = transformLat(longitude - 105.0, latitude - 35.0)
    var dLon = transformLon(longitude - 105.0, latitude - 35.0)
    let radLat = latitude / 180.0 * .pi
    var magic = sin(radLat)
    magic = 1.0 - eccentricitySquared * magic * magic
    let sqrtMagic = sqrt(magic)
    dLat = (dLat * 180.0) / ((semiMajorAxis * (1.0 - eccentricitySquared)) / (magic * sqrtMagic) * .pi)
    dLon = (dLon * 180.0) / (semiMajorAxis / sqrtMagic * cos(radLat) * .pi)
    return Point(latitude: latitude + dLat, longitude: longitude + dLon)
  }

  private static func transformLat(_ x: Double, _ y: Double) -> Double {
    var ret = -100.0 + 2.0 * x + 3.0 * y + 0.2 * y * y + 0.1 * x * y + 0.2 * sqrt(abs(x))
    ret += (20.0 * sin(6.0 * x * .pi) + 20.0 * sin(2.0 * x * .pi)) * 2.0 / 3.0
    ret += (20.0 * sin(y * .pi) + 40.0 * sin(y / 3.0 * .pi)) * 2.0 / 3.0
    ret += (160.0 * sin(y / 12.0 * .pi) + 320.0 * sin(y * .pi / 30.0)) * 2.0 / 3.0
    return ret
  }

  private static func transformLon(_ x: Double, _ y: Double) -> Double {
    var ret = 300.0 + x + 2.0 * y + 0.1 * x * x + 0.1 * x * y + 0.1 * sqrt(abs(x))
    ret += (20.0 * sin(6.0 * x * .pi) + 20.0 * sin(2.0 * x * .pi)) * 2.0 / 3.0
    ret += (20.0 * sin(x * .pi) + 40.0 * sin(x / 3.0 * .pi)) * 2.0 / 3.0
    ret += (150.0 * sin(x / 12.0 * .pi) + 300.0 * sin(x / 30.0 * .pi)) * 2.0 / 3.0
    return ret
  }
}
