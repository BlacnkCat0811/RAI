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

  /// A closed ring of (latitude, longitude) vertices, tested by ray casting.
  private struct Polygon: Sendable {
    let vertices: [(lat: Double, lon: Double)]
    let bounds: Region

    init(_ vertices: [(lat: Double, lon: Double)]) {
      self.vertices = vertices
      bounds = Region(
        west: vertices.map(\.lon).min()!, east: vertices.map(\.lon).max()!,
        south: vertices.map(\.lat).min()!, north: vertices.map(\.lat).max()!)
    }

    func contains(latitude: Double, longitude: Double) -> Bool {
      guard bounds.contains(latitude: latitude, longitude: longitude) else { return false }
      var inside = false
      var j = vertices.count - 1
      for i in vertices.indices {
        let a = vertices[i], b = vertices[j]
        if (a.lat > latitude) != (b.lat > latitude),
           longitude < (b.lon - a.lon) * (latitude - a.lat) / (b.lat - a.lat) + a.lon {
          inside.toggle()
        }
        j = i
      }
      return inside
    }
  }

  // Areas inside `mainlandInclude` that are not on the mainland basemap.
  // Land borders follow the river or boundary line closely (cities sit right
  // on both banks); sea borders run mid-channel. Roughly 200–500 m accuracy,
  // which is enough for a display shift of the same order.
  private static let mainlandExcludePolygons: [Polygon] = [
    // Hong Kong: Deep Bay mid-channel (Shekou and Shenzhen Bay Park stay on
    // the mainland), the Shenzhen River and Sha Tau Kok, then Mirs Bay with
    // Ping Chau; the Dapeng peninsula and Neilingding stay outside.
    Polygon([
      (22.130, 113.820), (22.360, 113.820), (22.400, 113.840), (22.455, 113.920),
      (22.480, 113.955), (22.495, 113.980), (22.503, 114.010), (22.503, 114.030),
      (22.505, 114.045), (22.508, 114.060), (22.515, 114.066), (22.519, 114.072),
      (22.520, 114.085), (22.518, 114.095), (22.522, 114.100), (22.530, 114.112),
      (22.537, 114.125), (22.540, 114.135), (22.548, 114.150), (22.555, 114.165),
      (22.557, 114.180), (22.556, 114.200), (22.548, 114.215), (22.543, 114.225),
      (22.552, 114.240), (22.565, 114.300), (22.568, 114.400), (22.562, 114.445),
      (22.130, 114.445),
    ]),
    // Macau: peninsula, Taipa, Cotai and Coloane. Gongbei, Wanzai, Hengqin
    // (Shizimen and the Hengqin port) and the Zhuhai port of the
    // Hong Kong–Zhuhai–Macau Bridge stay on the mainland.
    Polygon([
      (22.2165, 113.537), (22.2165, 113.552), (22.212, 113.562), (22.212, 113.578),
      (22.195, 113.585), (22.160, 113.600), (22.105, 113.600), (22.105, 113.549),
      (22.145, 113.549), (22.165, 113.545), (22.172, 113.545), (22.182, 113.528),
      (22.195, 113.532), (22.205, 113.535),
    ]),
    // Taiwan with Penghu, Green Island and Orchid Island; the Fujian coastal
    // islands (Nanri, Pingtan) stay on the mainland.
    Polygon([
      (21.800, 120.400), (22.250, 120.200), (23.100, 119.250), (23.850, 119.250),
      (24.300, 120.350), (25.150, 120.950), (25.450, 121.500), (25.450, 122.100),
      (24.600, 122.050), (23.500, 121.700), (22.700, 121.600), (21.900, 121.700),
      (21.800, 121.000),
    ]),
    // North Korea north of the include box's 39.38°N edge. The Yalu and Tumen
    // line is drawn slightly on the Korean side so Dandong, Hushan, Ji'an,
    // Linjiang, Changbai and Tumen stay on the mainland; on the lower Tumen
    // the Chinese bank (Quanhe, Fangchuan) is the east one.
    Polygon([
      (39.300, 124.250), (39.800, 124.300), (40.050, 124.420), (40.120, 124.450),
      (40.200, 124.560), (40.420, 124.950), (40.700, 125.450), (40.860, 125.950),
      (41.030, 126.220), (41.300, 126.550), (41.600, 126.800), (41.760, 126.950),
      (41.680, 127.300), (41.520, 127.750), (41.380, 128.100), (41.390, 128.250),
      (41.600, 128.320), (41.850, 128.200), (42.000, 128.100), (42.000, 128.400),
      (42.100, 128.900), (42.180, 129.250), (42.400, 129.550), (42.600, 129.780),
      (42.930, 129.920), (42.950, 130.050), (42.800, 130.200), (42.600, 130.420),
      (42.430, 130.575), (42.380, 130.630), (42.290, 130.700), (42.200, 130.800),
      (39.300, 130.800),
    ]),
  ]

  private static let mainlandExclude: [Region] = [
    // Kinmen (Greater and Lesser) and Matsu (Nangan/Beigan, Juguang, Dongyin).
    Region(west: 118.270, east: 118.480, south: 24.380, north: 24.520),
    Region(west: 118.200, east: 118.270, south: 24.390, north: 24.460),
    Region(west: 119.900, east: 120.030, south: 26.130, north: 26.250),
    Region(west: 119.920, east: 119.990, south: 25.930, north: 26.000),
    Region(west: 120.450, east: 120.530, south: 26.340, north: 26.400),
    // Northern India / Nepal / Bhutan / Bangladesh / northern Myanmar south of Tibet.
    Region(west: 78.5877, east: 97.3500, south: 22.1500, north: 27.9500),
    // Northern Vietnam (Red River Delta).
    Region(west: 102.0000, east: 106.0125, south: 21.1400, north: 21.7000),
    // Russian Primorye corner overlapping the northeast box.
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
      && !mainlandExcludePolygons.contains(where: { $0.contains(latitude: latitude, longitude: longitude) })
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
