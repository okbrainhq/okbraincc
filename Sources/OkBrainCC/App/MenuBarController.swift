import AppKit
import Foundation

@MainActor
final class MenuBarController: NSObject, NSMenuDelegate {
  private static let menuBarSymbolName = "slider.horizontal.3"

  private let statusItem: NSStatusItem
  private let menu: NSMenu

  private let openItem: NSMenuItem
  private let observabilityItem = NSMenuItem(title: "Observability", action: nil, keyEquivalent: "b")
  private let quitItem: NSMenuItem

  private let getServerURL: () -> URL?
  private let getServerError: () -> String?
  private let onRetryServer: () -> Void

  init(
    getServerURL: @escaping () -> URL?,
    getServerError: @escaping () -> String?,
    onRetryServer: @escaping () -> Void
  ) {
    self.getServerURL = getServerURL
    self.getServerError = getServerError
    self.onRetryServer = onRetryServer

    statusItem = NSStatusBar.system.statusItem(withLength: NSStatusItem.squareLength)
    let appName = Bundle.main.object(forInfoDictionaryKey: "CFBundleDisplayName") as? String ?? "OkBrainCC"
    menu = NSMenu(title: appName)
    menu.autoenablesItems = false

    openItem = NSMenuItem(title: "Open Control Center", action: nil, keyEquivalent: "o")
    quitItem = NSMenuItem(title: "Quit", action: nil, keyEquivalent: "q")

    super.init()

    configureStatusButton(appName: appName)
    configureMenu()
    refreshMenuState()
  }

  func configureStatusButton(appName: String) {
    menu.title = appName
    guard let button = statusItem.button else { return }
    if let image = NSImage(systemSymbolName: Self.menuBarSymbolName, accessibilityDescription: appName) {
      image.isTemplate = true
      button.image = image
    } else {
      button.title = appName.hasSuffix(" Dev") ? "CC·D" : "CC"
    }
    button.toolTip = appName
  }

  private func configureMenu() {
    menu.delegate = self

    openItem.target = self
    openItem.action = #selector(openControlCenter)

    observabilityItem.target = self
    observabilityItem.action = #selector(openObservability)

    quitItem.target = self
    quitItem.action = #selector(quitApp)

    menu.addItem(openItem)
    menu.addItem(observabilityItem)
    menu.addItem(.separator())
    menu.addItem(quitItem)

    statusItem.menu = menu
  }

  func refreshMenuState() {
    observabilityItem.isEnabled = getServerURL() != nil
    if let url = getServerURL() {
      openItem.isEnabled = true
      statusItem.button?.toolTip = "\(menu.title) — \(url.absoluteString)"
    } else if let error = getServerError() {
      openItem.isEnabled = true
      statusItem.button?.toolTip = "\(menu.title) — \(error)"
    } else {
      openItem.isEnabled = false
      statusItem.button?.toolTip = menu.title
    }
  }

  func menuWillOpen(_ menu: NSMenu) {
    refreshMenuState()
  }

  @objc private func openControlCenter() {
    if getServerURL() == nil, getServerError() != nil {
      onRetryServer()
      return
    }
    guard let url = getServerURL() else {
      NSSound.beep()
      return
    }
    if !NSWorkspace.shared.open(url) {
      NSSound.beep()
    }
  }

  @objc private func openObservability() {
    guard let base = getServerURL(), let url = URL(string: "#observability", relativeTo: base) else { return }
    if !NSWorkspace.shared.open(url.absoluteURL) { NSSound.beep() }
  }

  @objc private func quitApp() {
    NSApplication.shared.terminate(nil)
  }
}
