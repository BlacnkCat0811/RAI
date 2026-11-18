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

/// Neutral monochrome Pearl / Silver / Graphite palette. Zero decorative hue.
enum RAIColors {
  // Level 1 — Primary Ink (hero metrics, titles, primary labels)
  static let primary = Color(red: 0.075, green: 0.078, blue: 0.086)
  static let onDark = Color(red: 0.976, green: 0.980, blue: 0.984)

  // Level 2 — Graphite (icons, card titles, active data, selected controls)
  static let graphite = Color(red: 0.196, green: 0.204, blue: 0.220)
  static let graphiteMid = Color(red: 0.329, green: 0.341, blue: 0.361)

  // Level 3 — Secondary Gray (units, captions, timestamps, inactive controls)
  static let secondary = Color(red: 0.439, green: 0.451, blue: 0.471)
  static let tertiary = Color(red: 0.576, green: 0.588, blue: 0.608)

  // Level 4 — Silver Track, Dividers & Inner Recess
  static let track = Color(red: 0.07, green: 0.08, blue: 0.10).opacity(0.085)
  static let trackStrong = Color(red: 0.07, green: 0.08, blue: 0.10).opacity(0.15)
  static let divider = Color(red: 0.07, green: 0.08, blue: 0.10).opacity(0.095)
  static let surfaceMuted = Color(red: 0.898, green: 0.902, blue: 0.914)
  static let innerFill = Color(red: 0.07, green: 0.08, blue: 0.10).opacity(0.045)
  static let innerStroke = Color.white.opacity(0.55)

  // Level 5 — Pearl White & Silver Ambient Environment (#F8F8F9 / #F3F3F4 / #ECEDEF)
  static let backgroundTop = Color(red: 0.973, green: 0.973, blue: 0.976)       // #F8F8F9
  static let backgroundMid = Color(red: 0.953, green: 0.953, blue: 0.957)       // #F3F3F5
  static let backgroundBottom = Color(red: 0.922, green: 0.925, blue: 0.933)    // #EBECF0
  static let ambientPearlSheen = Color.white.opacity(0.60)
  static let ambientSilverShade = Color(red: 0.855, green: 0.863, blue: 0.878).opacity(0.45)
  static let surface = Color(red: 0.976, green: 0.980, blue: 0.984)

  // Unified Top-Left Lighting Optical Rim & Specular Highlights
  static let glassHighlightTop = Color.white.opacity(0.92)
  static let glassHighlightMid = Color.white.opacity(0.32)
  static let glassEdgeBottom = Color(red: 0.10, green: 0.11, blue: 0.13).opacity(0.085)
  static let glassInteractiveEdge = Color(red: 0.10, green: 0.11, blue: 0.13).opacity(0.11)

  // Frosted Glass Glaze Tints (balanced translucency so background depth refracts cleanly)
  static let glassLevel1Top = Color.white.opacity(0.28)
  static let glassLevel1Bottom = Color(red: 0.935, green: 0.938, blue: 0.948).opacity(0.14)
  static let glassLevel2Top = Color.white.opacity(0.36)
  static let glassLevel2Bottom = Color(red: 0.935, green: 0.938, blue: 0.948).opacity(0.18)
  static let glassLevel3Top = Color.white.opacity(0.44)
  static let glassLevel3Bottom = Color(red: 0.945, green: 0.948, blue: 0.958).opacity(0.24)
  static let glassLevel4Top = Color.white.opacity(0.56)
  static let glassLevel4Bottom = Color(red: 0.945, green: 0.950, blue: 0.960).opacity(0.28)

  // No-Metal Fallback Translucent Surfaces
  static let glassFallbackLightTop = Color.white.opacity(0.68)
  static let glassFallbackLightBottom = Color(red: 0.940, green: 0.943, blue: 0.953).opacity(0.56)
  static let glassFallbackStandardTop = Color.white.opacity(0.76)
  static let glassFallbackStandardBottom = Color(red: 0.945, green: 0.948, blue: 0.957).opacity(0.64)
  static let glassFallbackProminentTop = Color.white.opacity(0.84)
  static let glassFallbackProminentBottom = Color(red: 0.950, green: 0.953, blue: 0.961).opacity(0.74)

  // Interactive & Dark Smoked Titanium Glass
  static let glassInteractiveTint = Color.white.opacity(0.16)
  static let darkGlassTop = Color(red: 0.21, green: 0.22, blue: 0.24).opacity(0.82)
  static let darkGlassBottom = Color(red: 0.09, green: 0.095, blue: 0.11).opacity(0.90)
  static let darkGlassTint = Color(red: 0.16, green: 0.17, blue: 0.19).opacity(0.72)
  static let darkGlassHighlight = Color.white.opacity(0.42)
  static let darkGlassEdge = Color.black.opacity(0.30)

  // Ambient Shadows (minimal separation only; glass reads via sheen + rim even without shadow)
  static let glassShadow = Color.black.opacity(0.028)
  static let glassInteractiveShadow = Color.black.opacity(0.05)

  static let formRowFallback = Color.white.opacity(0.62)

  // Monochrome Semantic Tones (contrast, weight, border — zero color)
  static let statusNormalFill = Color(red: 0.07, green: 0.08, blue: 0.10).opacity(0.058)
  static let statusNormalBorder = Color(red: 0.07, green: 0.08, blue: 0.10).opacity(0.105)
  static let statusAttentionFill = Color(red: 0.07, green: 0.08, blue: 0.10).opacity(0.11)
  static let statusAttentionBorder = Color(red: 0.07, green: 0.08, blue: 0.10).opacity(0.24)
  static let statusDarkFill = Color(red: 0.145, green: 0.153, blue: 0.165)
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
  static let pageVertical: CGFloat = 16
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
  static let heroNumber = Font.system(size: 58, weight: .bold, design: .rounded)
  static let tileNumber = Font.system(size: 30, weight: .bold, design: .rounded)
  static let sectionTitle = Font.headline
  static let rowTitle = Font.subheadline.weight(.semibold)
  static let caption = Font.caption
  static let micro = Font.caption2
}

enum RAIChartStyle {
  static let seriesPrimary = RAIColors.primary
  static let seriesGraphite = RAIColors.graphite
  static let seriesSecondary = RAIColors.secondary
  static let track = RAIColors.track
  static let trackStrong = RAIColors.trackStrong
  static let gridLine = RAIColors.divider

  static let barGradient = LinearGradient(
    colors: [RAIColors.graphite, RAIColors.graphiteMid],
    startPoint: .top,
    endPoint: .bottom
  )
  static let areaGradient = LinearGradient(
    colors: [RAIColors.graphite.opacity(0.16), RAIColors.graphite.opacity(0.01)],
    startPoint: .top,
    endPoint: .bottom
  )
  static let arcGradient = LinearGradient(
    colors: [RAIColors.graphiteMid, RAIColors.primary],
    startPoint: .leading,
    endPoint: .trailing
  )

  // Distinct Monochrome Load Focus Steps:
  // Pale Silver (Low Aerobic) -> Medium Graphite (High Aerobic) -> Obsidian (Anaerobic) -> Translucent Track (Unclassified)
  static let intensityLow = Color(red: 0.71, green: 0.72, blue: 0.75)
  static let intensityHigh = Color(red: 0.39, green: 0.41, blue: 0.44)
  static let intensityPeak = RAIColors.primary
  static let intensityUnclassified = Color(red: 0.07, green: 0.08, blue: 0.10).opacity(0.11)

  static let scoreBands: [(Double, Color)] = [
    (0.33, RAIColors.primary.opacity(0.38)),
    (0.66, RAIColors.primary.opacity(0.68)),
    (1.0, RAIColors.primary),
  ]

  static func zoneFill(_ name: String) -> Color {
    switch name {
    case "Z1": return RAIColors.primary.opacity(0.055)
    case "Z2": return RAIColors.primary.opacity(0.09)
    case "Z3": return RAIColors.primary.opacity(0.13)
    case "Z4": return RAIColors.primary.opacity(0.19)
    case "Z5": return RAIColors.statusDarkFill
    default: return RAIColors.graphiteMid
    }
  }

  static func zoneForeground(_ name: String) -> Color {
    switch name {
    case "Z1": return RAIColors.secondary
    case "Z2", "Z3": return RAIColors.graphite
    case "Z4": return RAIColors.primary
    case "Z5": return RAIColors.onDark
    default: return RAIColors.onDark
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

/// Configures native iOS monochrome material appearance for Navigation Bars,
/// Tab Bars (fallback pre-iOS 26), and Segmented Controls.
enum RAIAppAppearance {
  @MainActor
  static func configure() {
    let ink = UIColor(red: 0.075, green: 0.078, blue: 0.086, alpha: 1)
    let graphite = UIColor(red: 0.196, green: 0.204, blue: 0.220, alpha: 1)
    let secondary = UIColor(red: 0.439, green: 0.451, blue: 0.471, alpha: 1)

    let scrollEdgeNav = UINavigationBarAppearance()
    scrollEdgeNav.configureWithTransparentBackground()
    scrollEdgeNav.titleTextAttributes = [.foregroundColor: ink]
    scrollEdgeNav.largeTitleTextAttributes = [.foregroundColor: ink]

    let standardNav = UINavigationBarAppearance()
    standardNav.configureWithDefaultBackground()
    standardNav.backgroundEffect = UIBlurEffect(style: .systemThinMaterialLight)
    standardNav.backgroundColor = UIColor(red: 0.965, green: 0.968, blue: 0.973, alpha: 0.34)
    standardNav.shadowColor = UIColor(red: 0.07, green: 0.08, blue: 0.10, alpha: 0.08)
    standardNav.titleTextAttributes = [.foregroundColor: ink]
    standardNav.largeTitleTextAttributes = [.foregroundColor: ink]

    let navBar = UINavigationBar.appearance()
    navBar.scrollEdgeAppearance = scrollEdgeNav
    navBar.standardAppearance = standardNav
    navBar.compactAppearance = standardNav
    navBar.tintColor = graphite

    let seg = UISegmentedControl.appearance()
    seg.selectedSegmentTintColor = UIColor(red: 0.985, green: 0.988, blue: 0.992, alpha: 0.95)
    seg.backgroundColor = UIColor(red: 0.07, green: 0.08, blue: 0.10, alpha: 0.065)
    seg.setTitleTextAttributes([.foregroundColor: secondary, .font: UIFont.systemFont(ofSize: 13, weight: .medium)], for: .normal)
    seg.setTitleTextAttributes([.foregroundColor: ink, .font: UIFont.systemFont(ofSize: 13, weight: .semibold)], for: .selected)
  }
}

/// Pearl-White to Silver Ambient Background providing visible depth for translucent Liquid Glass.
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
        colors: [RAIColors.ambientSilverShade, .clear],
        center: UnitPoint(x: 0.88, y: 0.84),
        startRadius: 20,
        endRadius: 520
      )
    }
    .ignoresSafeArea()
    .accessibilityHidden(true)
  }
}

/// Multi-level Liquid Glass container implementing Unified Top-Left Lighting:
/// Material base + translucent neutral glaze + internal top-left specular sheen + directional glass rim + whisper shadow.
struct RAIGlassSurface: ViewModifier {
  var level: RAIGlassLevel = .standard
  var radius: CGFloat = RAIRadius.card
  @Environment(\.accessibilityReduceTransparency) private var reduceTransparency

  func body(content: Content) -> some View {
    if level == .none {
      content
    } else {
      let shape = RoundedRectangle(cornerRadius: radius, style: .continuous)
      content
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

  @ViewBuilder
  private func backdrop(shape: RoundedRectangle) -> some View {
    if reduceTransparency {
      shape.fill(RAIColors.surface)
    } else if RAIRenderer.metalAvailable {
      shape
        .fill(level == .prominent || level == .floating ? .thinMaterial : .ultraThinMaterial)
        .overlay {
          shape.fill(
            LinearGradient(
              colors: glazeColors,
              startPoint: .topLeading,
              endPoint: .bottomTrailing
            )
          )
        }
    } else {
      shape.fill(
        LinearGradient(
          colors: fallbackColors,
          startPoint: .topLeading,
          endPoint: .bottomTrailing
        )
      )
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
            Color(red: 0.08, green: 0.09, blue: 0.11).opacity(rimBottomOpacity),
          ],
          startPoint: .topLeading,
          endPoint: .bottomTrailing
        ),
        lineWidth: level == .prominent || level == .floating ? 0.9 : 0.75
      )
    }
  }

  private var glazeColors: [Color] {
    switch level {
    case .none: return [.clear]
    case .light: return [RAIColors.glassLevel1Top, RAIColors.glassLevel1Bottom]
    case .standard: return [RAIColors.glassLevel2Top, RAIColors.glassLevel2Bottom]
    case .prominent: return [RAIColors.glassLevel3Top, RAIColors.glassLevel3Bottom]
    case .floating: return [RAIColors.glassLevel4Top, RAIColors.glassLevel4Bottom]
    }
  }

  private var fallbackColors: [Color] {
    switch level {
    case .none: return [.clear]
    case .light: return [RAIColors.glassFallbackLightTop, RAIColors.glassFallbackLightBottom]
    case .standard: return [RAIColors.glassFallbackStandardTop, RAIColors.glassFallbackStandardBottom]
    case .prominent, .floating: return [RAIColors.glassFallbackProminentTop, RAIColors.glassFallbackProminentBottom]
    }
  }

  private var reflectionTopOpacity: Double {
    switch level {
    case .none: return 0
    case .light: return 0.14
    case .standard: return 0.22
    case .prominent: return 0.30
    case .floating: return 0.38
    }
  }

  private var reflectionMidOpacity: Double {
    switch level {
    case .none: return 0
    case .light: return 0.03
    case .standard: return 0.055
    case .prominent: return 0.08
    case .floating: return 0.10
    }
  }

  private var rimHighlightOpacity: Double {
    switch level {
    case .none: return 0
    case .light: return 0.74
    case .standard: return 0.88
    case .prominent, .floating: return 0.96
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

/// Glass Level 4 — Floating Interactive Glass: crisp optical highlight & native
/// iOS 26 Liquid Glass capsule/circle interactions where available.
struct RAIInteractiveGlassModifier<S: InsettableShape>: ViewModifier {
  let shape: S
  var prominent: Bool = false
  @Environment(\.accessibilityReduceTransparency) private var reduceTransparency

  func body(content: Content) -> some View {
    if reduceTransparency {
      content
        .background(RAIColors.surface, in: shape)
        .overlay {
          shape.strokeBorder(
            prominent ? RAIColors.statusAttentionBorder : RAIColors.statusNormalBorder,
            lineWidth: 1
          )
        }
    } else if #available(iOS 26.0, *), RAIRenderer.metalAvailable {
      content.glassEffect(
        prominent
          ? .regular.tint(RAIColors.glassInteractiveTint).interactive()
          : .regular.interactive(),
        in: shape
      )
    } else {
      content
        .background {
          fallbackBackdrop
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
  func body(content: Content) -> some View {
    let shape = RoundedRectangle(cornerRadius: radius, style: .continuous)
    content
      .background(RAIColors.innerFill, in: shape)
      .overlay { shape.strokeBorder(RAIColors.divider, lineWidth: 0.5) }
  }
}

/// Level 1 translucent Form/List section backdrop matching Glass hierarchy.
struct RAIFormRowSurface: ViewModifier {
  @Environment(\.accessibilityReduceTransparency) private var reduceTransparency
  func body(content: Content) -> some View {
    content.listRowBackground(rowBackdrop)
  }

  @ViewBuilder
  private var rowBackdrop: some View {
    if reduceTransparency {
      RAIColors.surface
    } else if RAIRenderer.metalAvailable {
      Rectangle()
        .fill(.ultraThinMaterial)
        .overlay {
          LinearGradient(
            colors: [Color.white.opacity(0.30), Color.white.opacity(0.12)],
            startPoint: .topLeading,
            endPoint: .bottomTrailing
          )
        }
    } else {
      RAIColors.formRowFallback
    }
  }
}

/// Translucent top safe-area scrim on Home where the system navigation bar is hidden.
struct RAITopSafeAreaGlass: ViewModifier {
  @Environment(\.accessibilityReduceTransparency) private var reduceTransparency
  func body(content: Content) -> some View {
    content.safeAreaInset(edge: .top, spacing: 0) {
      Color.clear
        .frame(height: 0)
        .background {
          if !reduceTransparency && RAIRenderer.metalAvailable {
            Rectangle()
              .fill(.ultraThinMaterial)
              .overlay {
                LinearGradient(
                  colors: [RAIColors.backgroundTop.opacity(0.38), RAIColors.backgroundTop.opacity(0.08)],
                  startPoint: .top,
                  endPoint: .bottom
                )
              }
              .ignoresSafeArea(edges: .top)
          } else {
            RAIColors.backgroundTop.opacity(0.92)
              .ignoresSafeArea(edges: .top)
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
    content
      .presentationBackground(
        reduceTransparency || !RAIRenderer.metalAvailable
          ? AnyShapeStyle(RAIColors.surface)
          : AnyShapeStyle(.regularMaterial)
      )
      .presentationCornerRadius(RAIRadius.sheetHero)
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

  func raiInteractiveGlass<S: InsettableShape>(in shape: S, prominent: Bool = false) -> some View {
    modifier(RAIInteractiveGlassModifier(shape: shape, prominent: prominent))
  }

  func raiInnerSurface(radius: CGFloat = RAIRadius.inner) -> some View {
    modifier(RAIInnerSurface(radius: radius))
  }

  func raiFormRow() -> some View {
    modifier(RAIFormRowSurface())
  }

  func raiTopSafeAreaGlass() -> some View {
    modifier(RAITopSafeAreaGlass())
  }

  func raiSheet() -> some View {
    modifier(RAISheetSurface())
  }

  func raiScreen() -> some View {
    frame(maxWidth: .infinity, maxHeight: .infinity)
      .background { AmbientBackground() }
      .toolbarColorScheme(.light, for: .navigationBar)
      .foregroundStyle(RAIColors.primary)
      .tint(RAIColors.graphite)
      .modifier(RAITabMaterialFallback())
  }
}

// MARK: - Controls & Shared Monochrome Components

struct RAIPressStyle: ButtonStyle {
  @Environment(\.accessibilityReduceMotion) private var reduced
  func makeBody(configuration: Configuration) -> some View {
    configuration.label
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
  }
}

struct MetricText: View {
  let value: String, unit: String
  var body: some View {
    HStack(alignment: .firstTextBaseline, spacing: 4) {
      Text(value)
        .font(.system(.largeTitle, design: .rounded, weight: .bold))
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
        .background { RAIDarkGlassSurface(shape: Capsule()) }
        .opacity(enabled ? 1 : 0.42)
    }
    .buttonStyle(RAIPressStyle())
    .tint(RAIColors.primary)
  }
}

/// Secondary action pill using Interactive Silver Glass (Level 4).
struct RAISecondaryButtonStyle: ButtonStyle {
  @Environment(\.isEnabled) private var enabled
  func makeBody(configuration: Configuration) -> some View {
    configuration.label
      .font(.subheadline.weight(.semibold))
      .padding(.horizontal, 16)
      .frame(minHeight: 40)
      .foregroundStyle(RAIColors.primary)
      .raiInteractiveGlass(in: Capsule())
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

struct RecordedBars: View {
  let values: [(String, Double?)]
  @ScaledMetric(relativeTo: .caption2) private var labelHeight = 18.0
  var body: some View {
    GeometryReader { geometry in
      let maximum = values.compactMap { $0.1 }.max() ?? 0
      let plotHeight = max(0, geometry.size.height - labelHeight)
      HStack(alignment: .bottom, spacing: 5) {
        ForEach(Array(values.enumerated()), id: \.offset) { _, entry in
          VStack(spacing: 4) {
            ZStack(alignment: .bottom) {
              Color.clear
              if let value = entry.1 {
                RoundedRectangle(cornerRadius: 3)
                  .fill(RAIChartStyle.barGradient)
                  .frame(
                    width: 12,
                    height: maximum > 0 ? plotHeight * CGFloat(max(0, value) / maximum) : 0
                  )
              } else {
                Text("–").font(.caption2).foregroundStyle(RAIColors.secondary)
              }
            }
            .frame(height: plotHeight)
            Text(entry.0)
              .font(.caption2)
              .foregroundStyle(RAIColors.secondary)
              .lineLimit(1)
              .minimumScaleFactor(0.6)
          }
          .frame(maxWidth: .infinity)
          .accessibilityElement(children: .ignore)
          .accessibilityLabel(entry.0 + "，" + ProductFormat.decimal(entry.1, digits: 1))
        }
      }
    }
  }
}
