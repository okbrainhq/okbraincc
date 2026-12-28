import AppKit

@MainActor
final class ShutdownPanelController {
  static let shared = ShutdownPanelController()
  private var panel: NSPanel?
  private var messageLabel: NSTextField?

  private init() {}

  func show(message: String) {
    if let existingLabel = messageLabel {
      existingLabel.stringValue = message
      return
    }

    let panel = NSPanel(
      contentRect: NSRect(x: 0, y: 0, width: 360, height: 140),
      styleMask: [.utilityWindow, .nonactivatingPanel],
      backing: .buffered,
      defer: false
    )
    panel.isFloatingPanel = true
    panel.level = .modalPanel
    panel.title = Bundle.main.object(forInfoDictionaryKey: "CFBundleDisplayName") as? String ?? "OkBrainCC"
    panel.titlebarAppearsTransparent = true
    panel.isMovableByWindowBackground = true

    let container = NSView(frame: NSRect(x: 0, y: 0, width: 360, height: 140))

    let spinner = NSProgressIndicator()
    spinner.style = .spinning
    spinner.controlSize = .regular
    spinner.translatesAutoresizingMaskIntoConstraints = false
    spinner.startAnimation(nil)

    let titleLabel = NSTextField(labelWithString: message)
    titleLabel.font = NSFont.systemFont(ofSize: 13, weight: .semibold)
    titleLabel.alignment = .center
    titleLabel.lineBreakMode = .byWordWrapping
    titleLabel.maximumNumberOfLines = 2
    titleLabel.translatesAutoresizingMaskIntoConstraints = false

    let subtitleLabel = NSTextField(labelWithString: "Please wait while services stop.")
    subtitleLabel.font = NSFont.systemFont(ofSize: 11)
    subtitleLabel.textColor = .secondaryLabelColor
    subtitleLabel.alignment = .center
    subtitleLabel.translatesAutoresizingMaskIntoConstraints = false

    container.addSubview(spinner)
    container.addSubview(titleLabel)
    container.addSubview(subtitleLabel)

    NSLayoutConstraint.activate([
      spinner.centerXAnchor.constraint(equalTo: container.centerXAnchor),
      spinner.topAnchor.constraint(equalTo: container.topAnchor, constant: 24),

      titleLabel.leadingAnchor.constraint(equalTo: container.leadingAnchor, constant: 20),
      titleLabel.trailingAnchor.constraint(equalTo: container.trailingAnchor, constant: -20),
      titleLabel.topAnchor.constraint(equalTo: spinner.bottomAnchor, constant: 14),

      subtitleLabel.leadingAnchor.constraint(equalTo: container.leadingAnchor, constant: 20),
      subtitleLabel.trailingAnchor.constraint(equalTo: container.trailingAnchor, constant: -20),
      subtitleLabel.topAnchor.constraint(equalTo: titleLabel.bottomAnchor, constant: 6)
    ])

    panel.contentView = container

    if let screen = NSScreen.main ?? NSScreen.screens.first {
      let frame = screen.visibleFrame
      panel.setFrameOrigin(NSPoint(x: frame.midX - 180, y: frame.midY - 70))
    }

    panel.makeKeyAndOrderFront(nil)
    panel.orderFrontRegardless()

    self.panel = panel
    self.messageLabel = titleLabel
  }

  func close() {
    panel?.close()
    panel = nil
    messageLabel = nil
  }
}
