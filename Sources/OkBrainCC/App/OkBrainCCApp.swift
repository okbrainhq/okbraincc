import AppKit
import Darwin
import Foundation
import UniformTypeIdentifiers

// The Go process owns all services and the loopback listener. The only IPC is
// between this instance and its own child; EOF also handles a crashed shell.
private struct BackendEvent: Decodable {
  var app, url, error, shutdown: String?
  var pick, currentPath: String?
  var id: UInt64?
}

@MainActor
final class AppDelegate: NSObject, NSApplicationDelegate {
  private var backend: Process?
  private var input: FileHandle?
  private var panel: NSOpenPanel?
  private var signals: [DispatchSourceSignal] = []
  private var menu: MenuBarController?
  private var url: URL?
  private var errorMessage: String?
  private var isTerminating = false

  func applicationDidFinishLaunching(_ notification: Notification) {
    NSApp.setActivationPolicy(.accessory)
    signal(SIGPIPE, SIG_IGN)
    for sig in [SIGTERM, SIGINT] {
      signal(sig, SIG_IGN)
      let source = DispatchSource.makeSignalSource(signal: sig, queue: .main)
      source.setEventHandler { NSApp.terminate(nil) }
      source.resume()
      signals.append(source)
    }
    NSWorkspace.shared.notificationCenter.addObserver(
      self, selector: #selector(wake), name: NSWorkspace.didWakeNotification, object: nil)
    menu = MenuBarController(
      getServerURL: { [weak self] in self?.url },
      getServerError: { [weak self] in self?.errorMessage },
      onRetryServer: { [weak self] in self?.start(open: true) }
    )
    start(open: CommandLine.arguments.contains("--open-ui"))
  }

  private func start(open: Bool) {
    guard !isTerminating, backend == nil else { return }
    errorMessage = nil
    menu?.refreshMenuState()
    let process = Process()
    let requests = Pipe(), events = Pipe()
    process.executableURL = OkBrainCCEntry.backendURL
    process.arguments = ["--menu"] + CommandLine.arguments.dropFirst()
    process.standardInput = requests
    process.standardOutput = events
    do {
      try process.run()
    } catch {
      errorMessage = error.localizedDescription
      menu?.refreshMenuState()
      return
    }
    backend = process
    input = requests.fileHandleForWriting
    Task {
      do {
        for try await line in events.fileHandleForReading.bytes.lines {
          let event = try JSONDecoder().decode(BackendEvent.self, from: Data(line.utf8))
          receive(event, open: open)
        }
      } catch {
        errorMessage = error.localizedDescription
      }
      try? input?.close()
      input = nil
      // A successful quit must wait for cleanup, including writer restoration.
      await Task.detached { process.waitUntilExit() }.value
      backend = nil
      url = nil
      panel?.cancel(nil)
      if isTerminating {
        ShutdownPanelController.shared.close()
        NSApp.reply(toApplicationShouldTerminate: true)
      } else {
        if errorMessage == nil { errorMessage = "Backend stopped. Open Control Center to retry." }
        menu?.refreshMenuState()
      }
    }
  }

  private func receive(_ event: BackendEvent, open: Bool) {
    if isTerminating {
      if let message = event.shutdown { ShutdownPanelController.shared.show(message: message) }
      return
    }
    if let name = event.app { menu?.configureStatusButton(appName: name) }
    if let error = event.error { errorMessage = error }
    if let address = event.url, let base = URL(string: address),
       base.scheme == "http", base.host == "127.0.0.1", base.port != nil {
      url = base
      if CommandLine.arguments.contains("--print-url") {
        FileHandle.standardOutput.write(Data("OKBRAINCC_URL=\(address)\n".utf8))
      }
      if open { NSWorkspace.shared.open(base) }
    }
    if let id = event.id, let kind = event.pick { pick(id: id, kind: kind, path: event.currentPath) }
    menu?.refreshMenuState()
  }

  private func send(_ message: [String: Any]) {
    guard let data = try? JSONSerialization.data(withJSONObject: message) else { return }
    try? input?.write(contentsOf: data + Data([10]))
  }

  @objc private func wake() { send(["wake": true]) }

  private func pick(id: UInt64, kind: String, path: String?) {
    let picker = NSOpenPanel()
    let directory = kind == "directory"
    picker.allowsMultipleSelection = false
    picker.canChooseFiles = !directory
    picker.canChooseDirectories = directory
    picker.prompt = directory ? "Select Folder" : "Choose"
    if kind == "okrun-app" {
      picker.allowedContentTypes = [.applicationBundle]
      picker.message = "Choose the OkrunVM application."
    }
    if let path, !path.isEmpty {
      let start = URL(fileURLWithPath: (path as NSString).expandingTildeInPath)
      picker.directoryURL = directory ? start : start.deletingLastPathComponent()
    }
    panel?.cancel(nil)
    panel = picker
    NSApp.activate(ignoringOtherApps: true)
    picker.begin { [weak self] result in
      guard let self, self.panel === picker else { return }
      self.panel = nil
      self.send(["id": id, "path": result == .OK ? (picker.url?.path ?? "") : ""])
    }
  }

  func applicationShouldTerminateAfterLastWindowClosed(_ sender: NSApplication) -> Bool { false }

  func applicationShouldTerminate(_ sender: NSApplication) -> NSApplication.TerminateReply {
    guard backend != nil else { return .terminateNow }
    if !isTerminating {
      isTerminating = true
      panel?.cancel(nil)
      ShutdownPanelController.shared.show(message: "Stopping services…")
      try? input?.close()
      input = nil
    }
    return .terminateLater
  }
}

@main
struct OkBrainCCEntry {
  static var backendURL: URL {
    Bundle.main.executableURL!.deletingLastPathComponent().appendingPathComponent("okbrainccd")
  }

  @MainActor
  static func main() {
    let command = CommandLine.arguments.dropFirst().drop(while: { ["--dev", "--prod"].contains($0) })
    if command.first == "local-ai" {
      // Preserve the caller's PID, stdio, exit code and signals. No NSApp.
      execv(backendURL.path, CommandLine.unsafeArgv)
      perror("Cannot start okbrainccd")
      exit(1)
    }
    umask(0o077)
    let app = NSApplication.shared
    let delegate = AppDelegate()
    app.delegate = delegate
    withExtendedLifetime(delegate) { app.run() }
  }
}
