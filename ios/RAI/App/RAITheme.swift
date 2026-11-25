import Metal
import ProductCore
import SwiftUI
import SyncCore
import UIKit

enum RAIRenderer {
  // Simulator hosts can have no Metal GPU. Keep native material/readability
  // available there; physical iPhones retain the system Liquid Glass path.
  static let metalAvailable: Bool = {
    #if targetEnvironment(simulator)
      return MTLCreateSystemDefaultDevice() != nil
    #else
      return true
    #endif
  }()
}

// MARK: - Design Tokens

/// One sRGB white component keeps text, materials, and charts on the same neutral scale.
enum RAIColors {
  static let primary = Color(white: 0.07)
  static let onDark = Color.white
  static let graphite = Color(white: 0.19)
  static let graphiteMid = Color(white: 0.31)
  static let secondary = Color(white: 0.36)
  static let tertiary = Color(white: 0.42)

  static let track = primary.opacity(0.09)
  static let trackStrong = primary.opacity(0.17)
  static let divider = primary.opacity(0.12)
  static let surfaceMuted = Color(white: 0.88)
  static let innerFill = primary.opacity(0.045)

  // Soft-white canvas with defined silver and graphite pools: the low-tint glass
  // cards need tonal edges behind them to refract, while the page stays light.
  static let backgroundTop = Color.white
  static let backgroundMid = Color(white: 0.975)
  static let backgroundBottom = Color(white: 0.94)
  static let ambientPearlSheen = Color.white
  static let ambientSilverShade = Color(white: 0.80).opacity(0.55)
  static let ambientGraphitePool = Color(white: 0.74).opacity(0.50)
  static let surface = Color(white: 0.98)
  static let translucentControlFill = surface.opacity(0.48)

  static let glassHighlightTop = Color.white.opacity(0.92)
  static let glassHighlightMid = Color.white.opacity(0.32)
  static let glassEdgeBottom = primary.opacity(0.10)
  static let glassInteractiveEdge = primary.opacity(0.16)

  // Highlights for small controls and the floating glass fallback.
  static let glassLevel1Top = Color.white.opacity(0.28)
  static let glassLevel4Top = Color.white.opacity(0.56)
  static let glassLevel4Bottom = surfaceMuted.opacity(0.28)

  static let glassFallbackProminentTop = Color.white.opacity(0.90)
  static let glassFallbackProminentBottom = Color(white: 0.94).opacity(0.70)

  static let glassInteractiveTint = Color.white.opacity(0.16)
  static let darkGlassTop = graphite.opacity(0.92)
  static let darkGlassBottom = primary.opacity(0.97)
  static let darkGlassTint = Color(white: 0.13)
  static let darkGlassHighlight = Color.white.opacity(0.42)
  static let darkGlassEdge = Color.black.opacity(0.30)

  static let statusNormalFill = primary.opacity(0.058)
  static let statusNormalBorder = primary.opacity(0.13)
  static let statusAttentionFill = primary.opacity(0.11)
  static let statusAttentionBorder = primary.opacity(0.24)
  static let statusDarkFill = Color(white: 0.15)
}

enum RAIRadius {
  static let sheetHero: CGFloat = 28
  static let card: CGFloat = 24
  static let tile: CGFloat = 22
  static let row: CGFloat = 20
  static let inner: CGFloat = 16
  static let control: CGFloat = 12
}

enum RAISpacing {
  static let pageHorizontal: CGFloat = 18
  static let pageTop: CGFloat = 8
  static let pageBottom: CGFloat = 22
  static let cardPadding: CGFloat = 18
  static let cardPaddingLarge: CGFloat = 20
  static let sectionGap: CGFloat = 14
  static let cardGap: CGFloat = 12
  static let itemGap: CGFloat = 8
}

enum RAIShadow {
  static let lightRadius: CGFloat = 4
  static let lightY: CGFloat = 1.5
  static let contentRadius: CGFloat = 8
  static let contentY: CGFloat = 3
  static let prominentRadius: CGFloat = 12
  static let prominentY: CGFloat = 4
  static let floatingRadius: CGFloat = 14
  static let floatingY: CGFloat = 5
}

enum RAITypography {
  static let pageTitle = Font.system(.largeTitle, design: .rounded, weight: .bold)
  static let heroNumber = Font.system(.largeTitle, design: .rounded, weight: .bold)
  static let tileNumber = Font.system(.title, design: .rounded, weight: .bold)
  static let sectionTitle = Font.headline
  static let rowTitle = Font.subheadline.weight(.semibold)
  static let caption = Font.caption
  static let micro = Font.caption2
}

enum RAIChartStyle {
  static let seriesSecondary = RAIColors.secondary
  static let track = RAIColors.track
  static let trackStrong = RAIColors.trackStrong
  static let gridLine = RAIColors.divider

  // The dashboard's sky-to-lavender accent carries across data visualizations.
  // Text stays graphite; only data marks carry colour.
  static let accentSky = Color(red: 0.58, green: 0.76, blue: 0.98)
  static let accentBlue = Color(red: 0.33, green: 0.54, blue: 0.95)
  static let accentLavender = Color(red: 0.63, green: 0.55, blue: 0.96)
  static let accentDeep = Color(red: 0.24, green: 0.38, blue: 0.86)
  static let arcGradient = LinearGradient(
    colors: [accentSky, accentBlue, accentLavender],
    startPoint: .leading,
    endPoint: .trailing
  )
  static let accentBarGradient = LinearGradient(
    colors: [accentBlue, accentLavender.opacity(0.85)],
    startPoint: .top,
    endPoint: .bottom
  )
  static let accentAreaGradient = LinearGradient(
    colors: [accentBlue.opacity(0.22), accentLavender.opacity(0.02)],
    startPoint: .top,
    endPoint: .bottom
  )
  static let accentRouteGradient = LinearGradient(
    colors: [accentBlue, accentLavender],
    startPoint: .topLeading,
    endPoint: .bottomTrailing
  )

  // Load focus steps: Sky (Low Aerobic) -> Blue (High Aerobic) -> Deep Lavender (Anaerobic) -> Translucent Track (Unclassified)
  static let intensityLow = accentSky
  static let intensityHigh = accentBlue
  static let intensityPeak = Color(red: 0.50, green: 0.38, blue: 0.90)
  static let intensityUnclassified = RAIColors.primary.opacity(0.11)

  static let scoreBands: [(Double, Color)] = [
    (0.33, accentSky),
    (0.66, accentBlue),
    (1.0, accentLavender),
  ]

  static func zoneFill(_ name: String) -> Color {
    switch name {
    case "Z1": return accentSky.opacity(0.24)
    case "Z2": return accentSky.opacity(0.38)
    case "Z3": return accentBlue.opacity(0.24)
    case "Z4": return accentLavender.opacity(0.28)
    case "Z5": return accentDeep.opacity(0.85)
    default: return RAIColors.statusNormalFill
    }
  }

  static func zoneForeground(_ name: String) -> Color {
    switch name {
    case "Z1": return RAIColors.graphite
    case "Z2", "Z3", "Z4": return RAIColors.primary
    case "Z5": return RAIColors.onDark
    default: return RAIColors.graphite
    }
  }
}

enum RAITheme {
  static let background = RAIColors.backgroundMid
  static let surface = RAIColors.surface
  static let surfaceMuted = RAIColors.surfaceMuted
  static let primary = RAIColors.primary
  static let secondary = RAIColors.secondary
  static let radius: CGFloat = RAIRadius.card
}

// MARK: - Glass Hierarchy & Unified Top-Left Lighting

enum RAIGlassLevel {
  case none      // Level 0: Ambient canvas
  case light     // Level 1: Secondary cards, compact charts, history rows, settings sections
  case standard  // Level 2: Standard dashboard / workout / training / statistics cards
  case prominent // Level 3: Hero metrics, today workout, onboarding guidance panel, summary headers
  case floating  // Level 4: Floating controls, tab dock, chart tooltips, modal accents
}

/// Shares the app palette with controls and presentations hosted by UIKit.
enum RAIAppAppearance {
  @MainActor
  static func configure() {
    let ink = UIColor(RAIColors.primary)
    let graphite = UIColor(RAIColors.graphite)
    let secondary = UIColor(RAIColors.secondary)

    UIWindow.appearance().tintColor = graphite
    UISwitch.appearance().onTintColor = graphite
    let navBar = UINavigationBar.appearance()
    navBar.tintColor = graphite
    if #unavailable(iOS 26) {
      let scrollEdgeNav = UINavigationBarAppearance()
      scrollEdgeNav.configureWithTransparentBackground()
      scrollEdgeNav.titleTextAttributes = [.foregroundColor: ink]
      scrollEdgeNav.largeTitleTextAttributes = [.foregroundColor: ink]

      let standardNav = UINavigationBarAppearance()
      standardNav.configureWithDefaultBackground()
      standardNav.backgroundEffect = UIBlurEffect(style: .systemThinMaterialLight)
      standardNav.backgroundColor = UIColor(RAIColors.surface.opacity(0.34))
      standardNav.shadowColor = ink.withAlphaComponent(0.08)
      standardNav.titleTextAttributes = scrollEdgeNav.titleTextAttributes
      standardNav.largeTitleTextAttributes = scrollEdgeNav.largeTitleTextAttributes
      navBar.scrollEdgeAppearance = scrollEdgeNav
      navBar.standardAppearance = standardNav
      navBar.compactAppearance = standardNav
    }

    let seg = UISegmentedControl.appearance()
    seg.selectedSegmentTintColor = UIColor.white.withAlphaComponent(0.78)
    seg.backgroundColor = ink.withAlphaComponent(0.09)
    let segMetrics = UIFontMetrics(forTextStyle: .footnote)
    seg.setTitleTextAttributes(
      [.foregroundColor: secondary, .font: segMetrics.scaledFont(for: UIFont.systemFont(ofSize: 13, weight: .medium))],
      for: .normal
    )
    seg.setTitleTextAttributes(
      [.foregroundColor: ink, .font: segMetrics.scaledFont(for: UIFont.systemFont(ofSize: 13, weight: .semibold))],
      for: .selected
    )
  }
}

/// Pearl-White to Silver Ambient Background with soft graphite pools, so the
/// translucent Liquid Glass cards always have depth to refract.
struct AmbientBackground: View {
  var body: some View {
    ZStack {
      LinearGradient(
        colors: [RAIColors.backgroundTop, RAIColors.backgroundMid, RAIColors.backgroundBottom],
        startPoint: .top,
        endPoint: .bottom
      )
      RadialGradient(
        colors: [RAIColors.ambientPearlSheen, .clear],
        center: UnitPoint(x: 0.16, y: 0.06),
        startRadius: 10,
        endRadius: 460
      )
      RadialGradient(
        colors: [RAIColors.ambientGraphitePool, .clear],
        center: UnitPoint(x: 0.92, y: 0.30),
        startRadius: 10,
        endRadius: 340
      )
      RadialGradient(
        colors: [RAIColors.ambientSilverShade, .clear],
        center: UnitPoint(x: 0.10, y: 0.72),
        startRadius: 20,
        endRadius: 520
      )
    }
    .ignoresSafeArea()
    .accessibilityHidden(true)
  }
}

enum RAIBackdrop {
  case ambient
  case home, activities, training, statistics, profile, workoutDetail
  /// Pushed detail pages: readiness and recovery, running fitness and field tests,
  /// training load and models, and workout / session / settings pages.
  case snowfield, dusk, meadow, forest

  var assetName: String? {
    switch self {
    case .ambient: nil
    case .home: "HomeBackground"
    case .activities: "ActivitiesBackground"
    case .training: "TrainingBackground"
    case .statistics: "StatisticsBackground"
    case .profile: "ProfileBackground"
    case .workoutDetail: "WorkoutDetailBackground"
    case .snowfield: "SnowfieldBackground"
    case .dusk: "DuskBackground"
    case .meadow: "MeadowBackground"
    case .forest: "ForestBackground"
    }
  }

  /// The tab illustrations fade into pale cloud below the figure; the detail
  /// illustrations are detailed edge to edge, so darker scenes get a light lift
  /// behind graphite text while keeping the illustration sharp for glass refraction.
  var veil: Double {
    switch self {
    case .snowfield: 0.25
    case .forest: 0.35
    case .meadow: 0.45
    default: 0
    }
  }
}

/// A fixed illustration behind scrolling content and system bars.
private struct IllustratedBackdrop: View {
  let image: UIImage
  var veil: Double = 0

  var body: some View {
    GeometryReader { geometry in
      let size = geometry.size
      ZStack {
        picture(size)
        if veil > 0 {
          LinearGradient(
            stops: [
              .init(color: .white.opacity(0.04 * veil), location: 0),
              .init(color: .white.opacity(0.02 * veil), location: 0.16),
              .init(color: .white.opacity(0.14 * veil), location: 0.45),
              .init(color: .white.opacity(0.22 * veil), location: 1),
            ],
            startPoint: .top,
            endPoint: .bottom
          )
        }
        LinearGradient(
          colors: [Color.white.opacity(0.34), Color.white.opacity(0.06), .clear],
          startPoint: .top,
          endPoint: UnitPoint(x: 0.5, y: 0.22)
        )
      }
      .frame(width: size.width, height: size.height)
      .clipped()
    }
    .ignoresSafeArea()
    .allowsHitTesting(false)
    .accessibilityHidden(true)
  }

  private func picture(_ size: CGSize) -> some View {
    Image(uiImage: image)
      .resizable()
      .scaledToFill()
      .frame(width: size.width, height: size.height)
      .clipped()
  }
}

private struct RAIInsideGlassKey: EnvironmentKey {
  static let defaultValue = false
}

private struct RAITappableGlassKey: EnvironmentKey {
  static let defaultValue = false
}

private struct RAIPhotoBackdropKey: EnvironmentKey {
  static let defaultValue = false
}

extension EnvironmentValues {
  /// True for content already drawn on a glass card. Glass cannot sample glass,
  /// so a nested card becomes a white inner panel instead of a second glass layer.
  var raiInsideGlass: Bool {
    get { self[RAIInsideGlassKey.self] }
    set { self[RAIInsideGlassKey.self] = newValue }
  }

  /// True inside a button label drawn with `RAIPressStyle`: the card is the tap target,
  /// so its native glass reacts to touch like system controls do.
  var raiTappableGlass: Bool {
    get { self[RAITappableGlassKey.self] }
    set { self[RAITappableGlassKey.self] = newValue }
  }

  /// True when the screen has an illustrated backdrop.
  var raiPhotoBackdrop: Bool {
    get { self[RAIPhotoBackdropKey.self] }
    set { self[RAIPhotoBackdropKey.self] = newValue }
  }
}

/// Clear Liquid Glass keeps the illustration visible through the card. A light
/// backing over illustrations softens contrast behind graphite text.
struct RAIGlassSurface: ViewModifier {
  var level: RAIGlassLevel = .standard
  var radius: CGFloat = RAIRadius.card
  @Environment(\.accessibilityReduceTransparency) private var reduceTransparency
  @Environment(\.raiInsideGlass) private var nested
  @Environment(\.raiTappableGlass) private var tappable
  @Environment(\.raiPhotoBackdrop) private var photoBackdrop

  func body(content: Content) -> some View {
    let shape = RoundedRectangle(cornerRadius: radius, style: .continuous)
    if level == .none {
      content
    } else if nested {
      content
        .background(nestedFill, in: shape)
        .overlay { shape.strokeBorder(Color.white.opacity(0.9), lineWidth: 0.75) }
        .overlay { shape.strokeBorder(RAIColors.divider, lineWidth: 0.5).padding(-0.5) }
    } else if #available(iOS 26, *), RAIRenderer.metalAvailable, !reduceTransparency {
      content
        .environment(\.raiInsideGlass, true)
        .background {
          let glass = Glass.clear.tint(Color.white.opacity(whiteTint))
          Color.clear
            .glassEffect(tappable ? glass.interactive() : glass, in: shape)
            .background(photoBackdrop ? Color.white.opacity(0.10) : .clear, in: shape)
        }
    } else {
      content
        .environment(\.raiInsideGlass, true)
        .background {
          backdrop(shape: shape)
            .overlay { internalReflection(shape: shape) }
            .shadow(
              color: reduceTransparency ? .clear : Color.black.opacity(shadowOpacity),
              radius: shadowRadius,
              x: 0,
              y: shadowY
            )
        }
        .overlay {
          rimStroke(shape: shape)
        }
    }
  }

  private var nestedFill: Color {
    if reduceTransparency { return RAIColors.surface }
    return Color.white.opacity(photoBackdrop ? 0.28 : 0.66)
  }

  /// White tint inside the native glass: just enough to lift dark text off the backdrop.
  /// Heavier tints cover the refraction and the card reads as a flat white panel.
  private var whiteTint: Double {
    switch level {
    case .none: return 0
    case .light: return 0.18
    case .standard: return 0.14
    case .prominent: return 0.10
    case .floating: return 0.06
    }
  }

  @ViewBuilder
  private func backdrop(shape: RoundedRectangle) -> some View {
    if reduceTransparency {
      shape.fill(RAIColors.surface)
    } else if RAIRenderer.metalAvailable {
      // Pre-iOS 26: frosted material plus the same white tint as the native glass.
      shape
        .fill(.ultraThinMaterial)
        .opacity(photoBackdrop ? 0.45 : 1)
        .overlay { shape.fill(Color.white.opacity(whiteTint)) }
    } else {
      shape.fill(
        LinearGradient(
          colors: [RAIColors.glassFallbackProminentTop, RAIColors.glassFallbackProminentBottom],
          startPoint: .topLeading,
          endPoint: .bottomTrailing
        )
      ).opacity(photoBackdrop ? 0.62 : 1)
    }
  }

  @ViewBuilder
  private func internalReflection(shape: RoundedRectangle) -> some View {
    if !reduceTransparency {
      shape.fill(
        LinearGradient(
          colors: [
            Color.white.opacity(reflectionTopOpacity),
            Color.white.opacity(reflectionMidOpacity),
            .clear,
          ],
          startPoint: .topLeading,
          endPoint: UnitPoint(x: 0.74, y: 0.68)
        )
      )
    }
  }

  @ViewBuilder
  private func rimStroke(shape: RoundedRectangle) -> some View {
    if reduceTransparency {
      shape.strokeBorder(RAIColors.statusNormalBorder, lineWidth: 1)
    } else {
      shape.strokeBorder(
        LinearGradient(
          colors: [
            Color.white.opacity(rimHighlightOpacity),
            RAIColors.glassHighlightMid,
            RAIColors.primary.opacity(rimBottomOpacity),
          ],
          startPoint: .topLeading,
          endPoint: .bottomTrailing
        ),
        lineWidth: level == .prominent || level == .floating ? 0.9 : 0.75
      )
    }
  }

  private var reflectionTopOpacity: Double {
    switch level {
    case .none: return 0
    case .light: return 0.22
    case .standard: return 0.28
    case .prominent: return 0.34
    case .floating: return 0.38
    }
  }

  private var reflectionMidOpacity: Double {
    switch level {
    case .none: return 0
    case .light: return 0.05
    case .standard: return 0.075
    case .prominent: return 0.095
    case .floating: return 0.11
    }
  }

  private var rimHighlightOpacity: Double {
    switch level {
    case .none: return 0
    case .light: return 0.84
    case .standard: return 0.92
    case .prominent, .floating: return 0.98
    }
  }

  private var rimBottomOpacity: Double {
    switch level {
    case .none: return 0
    case .light: return 0.055
    case .standard: return 0.075
    case .prominent: return 0.095
    case .floating: return 0.115
    }
  }

  private var shadowOpacity: Double {
    switch level {
    case .none: return 0
    case .light: return 0.018
    case .standard: return 0.028
    case .prominent: return 0.040
    case .floating: return 0.055
    }
  }

  private var shadowRadius: CGFloat {
    switch level {
    case .none: return 0
    case .light: return RAIShadow.lightRadius
    case .standard: return RAIShadow.contentRadius
    case .prominent: return RAIShadow.prominentRadius
    case .floating: return RAIShadow.floatingRadius
    }
  }

  private var shadowY: CGFloat {
    switch level {
    case .none: return 0
    case .light: return RAIShadow.lightY
    case .standard: return RAIShadow.contentY
    case .prominent: return RAIShadow.prominentY
    case .floating: return RAIShadow.floatingY
    }
  }
}

enum RAIControlGlassTone { case neutral, highlighted, dark }

struct RAIInteractiveGlassModifier<S: InsettableShape>: ViewModifier {
  let shape: S
  let tone: RAIControlGlassTone
  @Environment(\.accessibilityReduceTransparency) private var reduceTransparency
  @Environment(\.raiPhotoBackdrop) private var photoBackdrop

  func body(content: Content) -> some View {
    if reduceTransparency {
      content
        .background(tone == .dark ? RAIColors.primary : RAIColors.surface, in: shape)
        .overlay {
          shape.strokeBorder(
            tone == .highlighted ? RAIColors.statusAttentionBorder : RAIColors.statusNormalBorder,
            lineWidth: 1
          )
        }
    } else if #available(iOS 26.0, *), RAIRenderer.metalAvailable {
      let glass: Glass = switch tone {
      case .neutral: photoBackdrop ? .clear : .regular
      case .highlighted: .regular.tint(RAIColors.glassInteractiveTint)
      case .dark: .regular.tint(RAIColors.darkGlassTint)
      }
      content
        .glassEffect(glass.interactive(), in: shape)
        .background(photoBackdrop && tone == .neutral ? RAIColors.surface.opacity(0.28) : .clear, in: shape)
    } else if tone == .dark {
      content.background { RAIDarkGlassSurface(shape: shape) }
    } else {
      content
        .background {
          fallbackBackdrop
            .opacity(photoBackdrop ? 0.64 : 1)
            .overlay {
              shape.fill(
                LinearGradient(
                  colors: [Color.white.opacity(0.28), Color.white.opacity(0.06), .clear],
                  startPoint: .topLeading,
                  endPoint: .bottomTrailing
                )
              )
            }
            .shadow(
              color: Color.black.opacity(0.05),
              radius: RAIShadow.prominentRadius,
              x: 0,
              y: RAIShadow.contentY
            )
        }
        .overlay {
          shape.strokeBorder(
            LinearGradient(
              colors: [
                RAIColors.glassHighlightTop,
                RAIColors.glassHighlightMid,
                RAIColors.glassInteractiveEdge,
              ],
              startPoint: .topLeading,
              endPoint: .bottomTrailing
            ),
            lineWidth: 0.85
          )
        }
    }
  }

  @ViewBuilder
  private var fallbackBackdrop: some View {
    if RAIRenderer.metalAvailable {
      shape
        .fill(.ultraThinMaterial)
        .overlay {
          shape.fill(
            LinearGradient(
              colors: [RAIColors.glassLevel4Top, RAIColors.glassLevel4Bottom],
              startPoint: .topLeading,
              endPoint: .bottomTrailing
            )
          )
        }
    } else {
      shape.fill(
        LinearGradient(
          colors: [RAIColors.glassFallbackProminentTop, RAIColors.glassFallbackProminentBottom],
          startPoint: .topLeading,
          endPoint: .bottomTrailing
        )
      )
    }
  }
}

/// Dark Smoked Titanium Glass surface for Primary CTAs, Selected Dates & Key Indicators.
struct RAIDarkGlassSurface<S: InsettableShape>: View {
  let shape: S
  @Environment(\.accessibilityReduceTransparency) private var reduceTransparency

  var body: some View {
    if reduceTransparency {
      shape.fill(RAIColors.primary)
    } else {
      ZStack {
        if RAIRenderer.metalAvailable {
          shape.fill(.ultraThinMaterial)
        }
        shape.fill(
          LinearGradient(
            colors: [RAIColors.darkGlassTop, RAIColors.darkGlassBottom],
            startPoint: .topLeading,
            endPoint: .bottomTrailing
          )
        )
        shape.fill(
          LinearGradient(
            colors: [Color.white.opacity(0.20), Color.white.opacity(0.04), .clear],
            startPoint: .topLeading,
            endPoint: UnitPoint(x: 0.72, y: 0.62)
          )
        )
      }
      .overlay {
        shape.strokeBorder(
          LinearGradient(
            colors: [RAIColors.darkGlassHighlight, Color.white.opacity(0.14), RAIColors.darkGlassEdge],
            startPoint: .topLeading,
            endPoint: .bottomTrailing
          ),
          lineWidth: 0.85
        )
      }
      .shadow(color: Color.black.opacity(0.08), radius: 8, x: 0, y: 3)
    }
  }
}

/// Inner etched recess inside cards (no nested glass blur).
struct RAIInnerSurface: ViewModifier {
  var radius: CGFloat = RAIRadius.inner
  @Environment(\.accessibilityReduceTransparency) private var reduceTransparency
  @Environment(\.raiPhotoBackdrop) private var photoBackdrop

  func body(content: Content) -> some View {
    let shape = RoundedRectangle(cornerRadius: radius, style: .continuous)
    if photoBackdrop && !reduceTransparency {
      content
        .background(Color.white.opacity(0.24), in: shape)
        .overlay {
          shape.strokeBorder(
            LinearGradient(
              colors: [Color.white.opacity(0.68), RAIColors.divider],
              startPoint: .topLeading,
              endPoint: .bottomTrailing
            ),
            lineWidth: 0.65
          )
        }
    } else {
      content
        .background(RAIColors.innerFill, in: shape)
        .overlay { shape.strokeBorder(RAIColors.divider, lineWidth: 0.5) }
    }
  }
}

/// Keep grouped rows legible while letting some backdrop color show through.
struct RAIFormRowSurface: ViewModifier {
  @Environment(\.accessibilityReduceTransparency) private var reduceTransparency
  @Environment(\.raiPhotoBackdrop) private var photoBackdrop

  func body(content: Content) -> some View {
    content
      .listRowSeparatorTint(RAIColors.divider)
      .listRowBackground(surface)
  }

  @ViewBuilder private var surface: some View {
    if reduceTransparency {
      RAIColors.surface
    } else if photoBackdrop && RAIRenderer.metalAvailable {
      Rectangle()
        .fill(.ultraThinMaterial)
        .opacity(0.55)
        .overlay { RAIColors.surface.opacity(0.27) }
    } else if RAIRenderer.metalAvailable {
      Rectangle()
        .fill(.thinMaterial)
        .overlay { RAIColors.surface.opacity(0.3) }
    } else {
      RAIColors.surface.opacity(photoBackdrop ? 0.58 : 0.85)
    }
  }
}

/// Translucent status-bar scrim above scrolling tab content.
struct RAITopSafeAreaGlass: ViewModifier {
  @Environment(\.accessibilityReduceTransparency) private var reduceTransparency
  func body(content: Content) -> some View {
    content.safeAreaInset(edge: .top, spacing: 0) {
      Color.clear
        .frame(height: 0)
        .background {
          if reduceTransparency {
            RAIColors.surface.ignoresSafeArea(edges: .top)
          } else {
            LinearGradient(
              stops: [
                .init(color: .white.opacity(0.58), location: 0),
                .init(color: .white.opacity(0.38), location: 0.55),
                .init(color: .clear, location: 1),
              ],
              startPoint: .top,
              endPoint: .bottom
            ).ignoresSafeArea(edges: .top)
          }
        }
        .accessibilityHidden(true)
    }
  }
}

/// Sheet surface applying translucent glass material backdrop.
struct RAISheetSurface: ViewModifier {
  @Environment(\.accessibilityReduceTransparency) private var reduceTransparency
  func body(content: Content) -> some View {
    if #available(iOS 26, *), RAIRenderer.metalAvailable, !reduceTransparency {
      // The system sheet is already Liquid Glass; keep it native.
      content
    } else {
      content
        .presentationBackground(
          reduceTransparency || !RAIRenderer.metalAvailable
            ? AnyShapeStyle(RAIColors.surface)
            : AnyShapeStyle(.regularMaterial)
        )
        .presentationCornerRadius(RAIRadius.sheetHero)
    }
  }
}

/// Groups adjacent Level 4 interactive glass controls into a shared sampling container on iOS 26+.
struct RAIGlassGroup<Content: View>: View {
  var spacing: CGFloat = 10
  @ViewBuilder var content: () -> Content
  var body: some View {
    if #available(iOS 26.0, *), RAIRenderer.metalAvailable {
      GlassEffectContainer(spacing: spacing) { content() }
    } else {
      content()
    }
  }
}

extension View {
  func raiGlass(_ level: RAIGlassLevel = .standard, radius: CGFloat = RAIRadius.card) -> some View {
    modifier(RAIGlassSurface(level: level, radius: radius))
  }

  func raiInteractiveGlass<S: InsettableShape>(in shape: S, tone: RAIControlGlassTone = .neutral) -> some View {
    modifier(RAIInteractiveGlassModifier(shape: shape, tone: tone))
  }

  func raiInnerSurface(radius: CGFloat = RAIRadius.inner) -> some View {
    modifier(RAIInnerSurface(radius: radius))
  }

  func raiFormRow() -> some View {
    modifier(RAIFormRowSurface())
  }

  func raiPagePadding() -> some View {
    padding(.horizontal, RAISpacing.pageHorizontal)
      .padding(.top, RAISpacing.pageTop)
      .padding(.bottom, RAISpacing.pageBottom)
  }

  func raiSheet() -> some View {
    modifier(RAISheetSurface())
  }

  func raiScreen(_ backdrop: RAIBackdrop = .ambient) -> some View {
    let image = backdrop.assetName.flatMap { UIImage(named: $0) }
    return frame(maxWidth: .infinity, maxHeight: .infinity)
      .background {
        if let image {
          IllustratedBackdrop(image: image, veil: backdrop.veil)
        } else {
          AmbientBackground()
        }
      }
      .environment(\.raiPhotoBackdrop, image != nil)
      .toolbarColorScheme(.light, for: .navigationBar)
      .foregroundStyle(RAIColors.primary)
      .tint(RAIColors.graphite)
      .modifier(RAITabMaterialFallback())
  }

  func raiTabScreen(_ backdrop: RAIBackdrop) -> some View {
    raiScreen(backdrop)
      .toolbar(.hidden, for: .navigationBar)
      .modifier(RAITopSafeAreaGlass())
  }

  /// Adds a Done button above numeric/decimal keyboards that otherwise have no dismiss key on iPhone.
  func raiKeyboardDoneToolbar() -> some View {
    toolbar {
      ToolbarItemGroup(placement: .keyboard) {
        Spacer()
        Button("完成") {
          UIApplication.shared.sendAction(#selector(UIResponder.resignFirstResponder), to: nil, from: nil, for: nil)
        }
        .font(.subheadline.weight(.semibold))
        .foregroundStyle(RAIColors.primary)
      }
    }
  }
}

// MARK: - Controls & Shared Monochrome Components

struct RAIPageHeading: View {
  let title: String

  var body: some View {
    Text(title)
      .font(RAITypography.pageTitle)
      .foregroundStyle(RAIColors.primary)
      .frame(maxWidth: .infinity, alignment: .leading)
      .accessibilityAddTraits(.isHeader)
  }
}

struct RAIPressStyle: ButtonStyle {
  @Environment(\.accessibilityReduceMotion) private var reduced
  func makeBody(configuration: Configuration) -> some View {
    configuration.label
      .environment(\.raiTappableGlass, true)
      .scaleEffect(configuration.isPressed && !reduced ? 0.982 : 1)
      .opacity(configuration.isPressed ? 0.88 : 1)
      .animation(reduced ? nil : .easeInOut(duration: 0.16), value: configuration.isPressed)
  }
}

struct CardHeading: View {
  let title: String, icon: String
  var body: some View {
    Label {
      Text(title).foregroundStyle(RAIColors.primary)
    } icon: {
      Image(systemName: icon).foregroundStyle(RAIColors.graphite)
    }
    .font(RAITypography.sectionTitle)
    .accessibilityAddTraits(.isHeader)
  }
}

struct MetricText: View {
  let value: String, unit: String
  var body: some View {
    HStack(alignment: .firstTextBaseline, spacing: 4) {
      Text(value)
        .font(RAITypography.pageTitle)
        .monospacedDigit()
        .foregroundStyle(RAIColors.primary)
      Text(unit).font(.subheadline).foregroundStyle(RAIColors.secondary)
    }
    .minimumScaleFactor(0.7)
  }
}

struct EmptyCard: View {
  let title: String, detail: String
  var icon: String? = nil
  var body: some View {
    VStack(alignment: .leading, spacing: 10) {
      if let icon {
        HStack(spacing: 10) {
          Image(systemName: icon)
            .font(.title3.weight(.semibold))
            .foregroundStyle(RAIColors.graphite)
            .frame(width: 36, height: 36)
            .raiInnerSurface(radius: RAIRadius.control)
          Text(title).font(.headline).foregroundStyle(RAIColors.primary)
        }
      } else {
        Text(title).font(.headline).foregroundStyle(RAIColors.primary)
      }
      Text(detail).font(.subheadline).foregroundStyle(RAIColors.secondary)
        .fixedSize(horizontal: false, vertical: true)
    }
    .frame(maxWidth: .infinity, alignment: .leading)
    .padding(22)
    .raiGlass(.light)
  }
}

/// Primary CTA button: Dark Smoked Titanium Glass capsule with optical specular sheen.
struct RAIPrimaryButton: View {
  let title: String, icon: String
  var action: () -> Void
  @Environment(\.isEnabled) private var enabled

  var body: some View {
    Button(action: action) {
      Label(title, systemImage: icon)
        .font(.headline)
        .frame(maxWidth: .infinity)
        .padding(.vertical, 16)
        .foregroundStyle(RAIColors.onDark)
        .raiInteractiveGlass(in: Capsule(), tone: .dark)
        .contentShape(Capsule())
        .opacity(enabled ? 1 : 0.42)
    }
    .buttonStyle(RAIInteractiveGlassButtonStyle())
    .tint(RAIColors.primary)
  }
}

/// Press feedback for controls that already carry `.raiInteractiveGlass`:
/// avoids stacking a duplicate scale animation on top of iOS 26 interactive Liquid Glass.
struct RAIInteractiveGlassButtonStyle: ButtonStyle {
  @Environment(\.accessibilityReduceMotion) private var reduced
  @Environment(\.accessibilityReduceTransparency) private var reduceTransparency

  private var usesNativeInteractiveGlass: Bool {
    if #available(iOS 26.0, *) {
      return RAIRenderer.metalAvailable && !reduceTransparency
    }
    return false
  }

  func makeBody(configuration: Configuration) -> some View {
    configuration.label
      .scaleEffect(configuration.isPressed && !reduced && !usesNativeInteractiveGlass ? 0.982 : 1)
      .opacity(configuration.isPressed && !usesNativeInteractiveGlass ? 0.88 : 1)
      .animation(reduced || usesNativeInteractiveGlass ? nil : .easeInOut(duration: 0.16), value: configuration.isPressed)
  }
}

/// Secondary action pill using Interactive Silver Glass (Level 4).
struct RAISecondaryButtonStyle: ButtonStyle {
  @Environment(\.isEnabled) private var enabled
  func makeBody(configuration: Configuration) -> some View {
    configuration.label
      .font(.subheadline.weight(.semibold))
      .padding(.horizontal, 16)
      .frame(minHeight: 44)
      .foregroundStyle(RAIColors.primary)
      .raiInteractiveGlass(in: Capsule())
      .contentShape(Capsule())
      .opacity(enabled ? (configuration.isPressed ? 0.72 : 1) : 0.42)
  }
}

/// Action row inside a Form: high-contrast graphite ink, dimmed while disabled.
struct RAIFormButtonStyle: ButtonStyle {
  @Environment(\.isEnabled) private var enabled
  func makeBody(configuration: Configuration) -> some View {
    configuration.label
      .fontWeight(.medium)
      .foregroundStyle(RAIColors.primary)
      .frame(maxWidth: .infinity, alignment: .leading)
      .contentShape(Rectangle())
      .opacity(enabled ? (configuration.isPressed ? 0.6 : 1) : 0.38)
  }
}

/// One-line navigation row drawn as a Light/Standard Glass card, with graphite icon and chevron.
struct RAIRowLabel: View {
  let title: String, icon: String
  var detail: String?
  var level: RAIGlassLevel = .light
  var body: some View {
    HStack(spacing: 12) {
      Image(systemName: icon)
        .font(.body.weight(.semibold))
        .foregroundStyle(RAIColors.graphite)
        .frame(width: 28)
      VStack(alignment: .leading, spacing: 2) {
        Text(title).font(.headline).foregroundStyle(RAIColors.primary)
        if let detail {
          Text(detail)
            .font(.caption)
            .foregroundStyle(RAIColors.secondary)
            .multilineTextAlignment(.leading)
        }
      }
      Spacer(minLength: 0)
      Image(systemName: "chevron.right")
        .font(.caption.weight(.semibold))
        .foregroundStyle(RAIColors.tertiary)
    }
    .foregroundStyle(RAIColors.primary)
    .padding(18)
    .frame(maxWidth: .infinity, alignment: .leading)
    .raiGlass(level, radius: RAIRadius.row)
  }
}

/// Key-value row inside a glass card that stacks cleanly at accessibility text sizes.
struct RAIFactRow: View {
  let title: String
  let value: String
  @Environment(\.dynamicTypeSize) private var typeSize

  var body: some View {
    let layout = typeSize.isAccessibilitySize
      ? AnyLayout(VStackLayout(alignment: .leading, spacing: 3))
      : AnyLayout(HStackLayout(alignment: .firstTextBaseline, spacing: 12))
    layout {
      Text(title)
        .font(.subheadline)
        .foregroundStyle(RAIColors.secondary)
        .fixedSize(horizontal: false, vertical: true)
      if !typeSize.isAccessibilitySize { Spacer(minLength: 8) }
      Text(value)
        .font(.subheadline.weight(.medium))
        .monospacedDigit()
        .foregroundStyle(RAIColors.primary)
        .multilineTextAlignment(typeSize.isAccessibilitySize ? .leading : .trailing)
        .fixedSize(horizontal: false, vertical: true)
    }
    .frame(maxWidth: .infinity, alignment: .leading)
    .accessibilityElement(children: .combine)
  }
}

/// Unified monochrome status notice expressed through typography weight, icon, and surface contrast.
struct RAINotice: View {
  enum Kind { case info, warning }
  let text: String
  var kind: Kind = .warning
  var body: some View {
    HStack(alignment: .top, spacing: 10) {
      Image(systemName: kind == .warning ? "exclamationmark.triangle.fill" : "info.circle.fill")
        .font(.subheadline.weight(.semibold))
        .foregroundStyle(kind == .warning ? RAIColors.primary : RAIColors.graphite)
        .accessibilityHidden(true)
      Text(text)
        .font(kind == .warning ? .footnote.weight(.medium) : .footnote)
        .foregroundStyle(RAIColors.primary)
        .fixedSize(horizontal: false, vertical: true)
      Spacer(minLength: 0)
    }
    .padding(14)
    .frame(maxWidth: .infinity, alignment: .leading)
    .raiGlass(.light, radius: RAIRadius.inner)
  }
}

/// Translucent monochrome glass badge for status & phase labels.
struct RAITag: View {
  enum Tone { case neutral, emphasis, attention }
  let text: String
  var tone: Tone = .neutral
  var icon: String? = nil

  var body: some View {
    HStack(spacing: 4) {
      if let icon {
        Image(systemName: icon)
          .font(.caption2.weight(.semibold))
      }
      Text(text)
        .font(.caption2.weight(tone == .neutral ? .medium : .semibold))
    }
    .padding(.horizontal, 8)
    .padding(.vertical, 4)
    .background {
      if tone == .attention {
        RAIDarkGlassSurface(shape: Capsule())
      } else {
        Capsule()
          .fill(tone == .emphasis ? RAIColors.statusAttentionFill : RAIColors.statusNormalFill)
          .overlay {
            Capsule()
              .strokeBorder(
                LinearGradient(
                  colors: [
                    Color.white.opacity(0.65),
                    tone == .emphasis ? RAIColors.statusAttentionBorder : RAIColors.statusNormalBorder,
                  ],
                  startPoint: .topLeading,
                  endPoint: .bottomTrailing
                ),
                lineWidth: 0.65
              )
          }
      }
    }
    .foregroundStyle(foregroundColor)
  }

  private var foregroundColor: Color {
    switch tone {
    case .neutral: return RAIColors.graphite
    case .emphasis: return RAIColors.primary
    case .attention: return RAIColors.onDark
    }
  }
}

/// Shared Gauge Marker: White Glass Core + Graphite Edge + Specular Highlight.
struct RAIGaugeMarker: View {
  var size: CGFloat = 14
  var strokeWidth: CGFloat = 2.5
  var body: some View {
    Circle()
      .fill(
        RadialGradient(
          colors: [Color.white, RAIColors.surface, RAIColors.surfaceMuted],
          center: UnitPoint(x: 0.32, y: 0.28),
          startRadius: 1,
          endRadius: size
        )
      )
      .frame(width: size, height: size)
      .overlay {
        Circle()
          .stroke(RAIColors.graphite, lineWidth: strokeWidth)
      }
      .overlay {
        Circle()
          .strokeBorder(Color.white.opacity(0.75), lineWidth: 0.7)
          .padding(1)
      }
      .shadow(color: Color.black.opacity(0.14), radius: 2, x: 0, y: 1)
  }
}

struct RAITabMaterialFallback: ViewModifier {
  @Environment(\.accessibilityReduceTransparency) private var reduceTransparency
  func body(content: Content) -> some View {
    if RAIRenderer.metalAvailable && !reduceTransparency {
      content
    } else {
      content
        .toolbarBackground(.visible, for: .tabBar)
        .toolbarBackground(
          reduceTransparency ? RAIColors.surface : RAIColors.backgroundMid,
          for: .tabBar
        )
    }
  }
}

/// Lays children out left to right and wraps to a new line when the row is full,
/// so short tag lists are always fully visible instead of scrolling off the edge.
struct RAIFlowLayout: Layout {
  var spacing: CGFloat = 6
  var lineSpacing: CGFloat = 6

  func sizeThatFits(proposal: ProposedViewSize, subviews: Subviews, cache: inout ()) -> CGSize {
    let rows = rows(for: subviews, width: proposal.width ?? .infinity)
    let width = rows.map(\.width).max() ?? 0
    let height = rows.map(\.height).reduce(0, +) + lineSpacing * CGFloat(max(rows.count - 1, 0))
    return CGSize(width: width, height: height)
  }

  func placeSubviews(in bounds: CGRect, proposal: ProposedViewSize, subviews: Subviews, cache: inout ()) {
    var y = bounds.minY
    let childProposal = ProposedViewSize(width: bounds.width.isFinite ? bounds.width : nil, height: nil)
    for row in rows(for: subviews, width: bounds.width) {
      var x = bounds.minX
      for i in row.indices {
        let measured = subviews[i].sizeThatFits(childProposal)
        let size = CGSize(
          width: bounds.width.isFinite ? min(measured.width, bounds.width) : measured.width,
          height: measured.height
        )
        subviews[i].place(at: CGPoint(x: x, y: y + (row.height - size.height) / 2), proposal: ProposedViewSize(size))
        x += size.width + spacing
      }
      y += row.height + lineSpacing
    }
  }

  private struct Row { var indices: [Int] = []; var width: CGFloat = 0; var height: CGFloat = 0 }

  private func rows(for subviews: Subviews, width: CGFloat) -> [Row] {
    var rows: [Row] = []
    var current = Row()
    let childProposal = ProposedViewSize(width: width.isFinite ? width : nil, height: nil)
    for i in subviews.indices {
      let measured = subviews[i].sizeThatFits(childProposal)
      let size = CGSize(
        width: width.isFinite ? min(measured.width, width) : measured.width,
        height: measured.height
      )
      let next = current.indices.isEmpty ? size.width : current.width + spacing + size.width
      if next > width, !current.indices.isEmpty {
        rows.append(current)
        current = Row(indices: [i], width: size.width, height: size.height)
      } else {
        current.indices.append(i)
        current.width = next
        current.height = max(current.height, size.height)
      }
    }
    if !current.indices.isEmpty { rows.append(current) }
    return rows
  }
}
