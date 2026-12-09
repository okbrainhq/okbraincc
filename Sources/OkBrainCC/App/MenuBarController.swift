import AppKit
import Foundation

@MainActor
final class MenuBarController: NSObject, NSMenuDelegate {
  private let statusItem: NSStatusItem
  private let menu: NSMenu

  private let serverStatusItem: NSMenuItem
  private let serviceSummaryItem: NSMenuItem
  private let openItem: NSMenuItem
  private let copyURLItem: NSMenuItem
  private let retryServerItem: NSMenuItem
  private let sectionsSubmenuItem: NSMenuItem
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
    let appName = AppEnvironment.current.isDevelopment ? "OkBrainCC Dev" : "OkBrainCC"
    menu = NSMenu(title: appName)
    menu.autoenablesItems = false

    serverStatusItem = NSMenuItem(title: "Starting web server…", action: nil, keyEquivalent: "")
    serverStatusItem.isEnabled = false

    serviceSummaryItem = NSMenuItem(title: "", action: nil, keyEquivalent: "")
    serviceSummaryItem.isEnabled = false

    openItem = NSMenuItem(title: "Open Control Center", action: nil, keyEquivalent: "o")
    copyURLItem = NSMenuItem(title: "Copy URL", action: nil, keyEquivalent: "")
    retryServerItem = NSMenuItem(title: "Retry Web Server", action: nil, keyEquivalent: "")
    sectionsSubmenuItem = NSMenuItem(title: "Open Section", action: nil, keyEquivalent: "")
    quitItem = NSMenuItem(title: "Quit \(appName)", action: nil, keyEquivalent: "q")

    super.init()

    configureStatusButton(appName: appName)
    configureMenu()
    refreshMenuState()
  }

  private func configureStatusButton(appName: String) {
    guard let button = statusItem.button else { return }
    if let image = NSImage(systemSymbolName: "brain.head.profile", accessibilityDescription: appName) {
      image.isTemplate = true
      button.image = image
    } else {
      button.title = AppEnvironment.current.isDevelopment ? "CC·D" : "CC"
    }
    button.toolTip = appName
  }

  private func configureMenu() {
    menu.delegate = self

    openItem.target = self
    openItem.action = #selector(openControlCenter)

    copyURLItem.target = self
    copyURLItem.action = #selector(copyURL)

    retryServerItem.target = self
    retryServerItem.action = #selector(retryServer)

    quitItem.target = self
    quitItem.action = #selector(quitApp)

    let sectionsMenu = NSMenu(title: "Open Section")
    let sectionRoutes: [(String, String)] = [
      ("Start OKRun", "start-okrun"),
      ("OKProxy Client", "okproxy"),
      ("OKRun Local Switch", "local-switch"),
      ("Backup: Prodbox", "backup-prodbox"),
      ("Backup: Sandbox", "backup-sandbox"),
      ("DB Maintenance", "db-maintenance"),
      ("Local AI", "local-ai")
    ]
    for (title, slug) in sectionRoutes {
      let item = NSMenuItem(title: title, action: #selector(openSection(_:)), keyEquivalent: "")
      item.target = self
      item.representedObject = slug
      sectionsMenu.addItem(item)
    }
    sectionsSubmenuItem.submenu = sectionsMenu

    menu.addItem(serverStatusItem)
    menu.addItem(serviceSummaryItem)
    menu.addItem(.separator())
    menu.addItem(openItem)
    menu.addItem(sectionsSubmenuItem)
    menu.addItem(copyURLItem)
    menu.addItem(retryServerItem)
    menu.addItem(.separator())
    menu.addItem(quitItem)

    statusItem.menu = menu
  }

  func refreshMenuState() {
    let envTag = AppEnvironment.current.displayName
    if let url = getServerURL() {
      let hostPort = "\(url.host ?? "127.0.0.1"):\(url.port ?? 0)"
      serverStatusItem.title = "\(envTag) · \(hostPort)"
      openItem.isEnabled = true
      copyURLItem.isEnabled = true
      sectionsSubmenuItem.isEnabled = true
      retryServerItem.isHidden = true
      statusItem.button?.toolTip = "\(menu.title) — \(url.absoluteString)"
    } else if let error = getServerError() {
      serverStatusItem.title = "Server Error: \(error)"
      openItem.isEnabled = false
      copyURLItem.isEnabled = false
      sectionsSubmenuItem.isEnabled = false
      retryServerItem.isHidden = false
      retryServerItem.isEnabled = true
      statusItem.button?.toolTip = "\(menu.title) — \(error)"
    } else {
      serverStatusItem.title = "\(envTag) · Starting…"
      openItem.isEnabled = false
      copyURLItem.isEnabled = false
      sectionsSubmenuItem.isEnabled = false
      retryServerItem.isHidden = true
    }

    serviceSummaryItem.title = buildServiceSummary()
  }

  private func buildServiceSummary() -> String {
    let proxyStatus = OKProxyClientStore.shared.status.title
    let switchStatus = OKRunLocalSwitchStore.shared.status.title
    let aiStatus: String
    switch LocalAIStore.shared.activity {
    case .serving: aiStatus = "Running"
    case .starting: aiStatus = "Starting"
    case .stopping: aiStatus = "Stopping"
    case .setup: aiStatus = "Setup"
    case .download: aiStatus = "Downloading"
    case .checking: aiStatus = "Checking"
    case nil: aiStatus = LocalAIStore.shared.serverFailed ? "Failed" : "Stopped"
    }
    return "Proxy: \(proxyStatus) · Switch: \(switchStatus) · AI: \(aiStatus)"
  }

  func menuWillOpen(_ menu: NSMenu) {
    refreshMenuState()
  }

  @objc private func openControlCenter() {
    guard let url = getServerURL() else {
      NSSound.beep()
      return
    }
    if !NSWorkspace.shared.open(url) {
      NSSound.beep()
    }
  }

  @objc private func openSection(_ sender: NSMenuItem) {
    guard let baseURL = getServerURL(),
          let slug = sender.representedObject as? String,
          let targetURL = URL(string: "\(baseURL.absoluteString)#\(slug)") else {
      NSSound.beep()
      return
    }
    if !NSWorkspace.shared.open(targetURL) {
      NSSound.beep()
    }
  }

  @objc private func copyURL() {
    guard let url = getServerURL() else {
      NSSound.beep()
      return
    }
    NSPasteboard.general.clearContents()
    NSPasteboard.general.setString(url.absoluteString, forType: .string)
  }

  @objc private func retryServer() {
    onRetryServer()
    refreshMenuState()
  }

  @objc private func quitApp() {
    NSApplication.shared.terminate(nil)
  }
}
