import AppKit
import Darwin
import Foundation

@MainActor
final class AppDelegate: NSObject, NSApplicationDelegate {
  private var isTerminating = false
  private var httpServer: LocalHTTPServer?
  private var serverError: String?
  private var menuBarController: MenuBarController?
  private var termSource: DispatchSourceSignal?
  private var intSource: DispatchSourceSignal?

  func applicationDidFinishLaunching(_ notification: Notification) {
    NSApp.setActivationPolicy(.accessory)

    installSignalHandlers()

    // Initialize all stores before accepting HTTP requests so MainActor handlers
    // can never re-enter a store singleton's dispatch_once during launch.
    OKRunLauncher.launchConfiguredAppIfNeeded()
    BackupAgentStore.shared.startScheduler()
    DBMaintenanceStore.shared.startScheduler()
    OKProxyClientStore.shared.startIfEnabled()
    OKRunLocalSwitchStore.shared.startIfEnabled()
    _ = LocalAIStore.shared

    startWebServer()

    menuBarController = MenuBarController(
      getServerURL: { [weak self] in self?.httpServer?.baseURL },
      getServerError: { [weak self] in self?.serverError },
      onRetryServer: { [weak self] in self?.startWebServer() }
    )

    if ProcessInfo.processInfo.arguments.contains("--open-ui"),
       let url = httpServer?.baseURL {
      NSWorkspace.shared.open(url)
    }
  }

  private func startWebServer() {
    httpServer?.stop()
    httpServer = nil
    serverError = nil

    let server = LocalHTTPServer { request in
      await ControlCenterAPI.shared.handle(request)
    }

    ControlCenterAPI.shared.configure(
      portProvider: { [weak server] in server?.boundPort ?? 0 },
      csrfTokenProvider: { [weak server] in server?.csrfToken ?? "" }
    )

    do {
      let port = try LocalHTTPServer.configuredPort()
      try server.start(port: port)
      httpServer = server
      if ProcessInfo.processInfo.arguments.contains("--print-url"), let url = server.baseURL {
        let line = "OKBRAINCC_URL=\(url.absoluteString)\n"
        FileHandle.standardOutput.write(Data(line.utf8))
      }
    } catch {
      serverError = error.localizedDescription
      FileHandle.standardError.write(Data("OkBrainCC web server error: \(error.localizedDescription)\n".utf8))
    }

    menuBarController?.refreshMenuState()
  }

  private func installSignalHandlers() {
    termSource = makeQuitSignalSource(SIGTERM)
    intSource = makeQuitSignalSource(SIGINT)
  }

  private func makeQuitSignalSource(_ sig: Int32) -> DispatchSourceSignal {
    signal(sig, SIG_IGN)
    let source = DispatchSource.makeSignalSource(signal: sig, queue: .main)
    source.setEventHandler {
      RunLoop.main.perform(inModes: [.common]) {
        NSApp.terminate(nil)
      }
    }
    source.resume()
    return source
  }

  func applicationShouldTerminateAfterLastWindowClosed(_ sender: NSApplication) -> Bool {
    false
  }

  func applicationShouldTerminate(_ sender: NSApplication) -> NSApplication.TerminateReply {
    guard !isTerminating else { return .terminateLater }
    isTerminating = true

    AppState.shared.isShuttingDown = true
    AppState.shared.shutdownMessage = "Stopping services…"
    ShutdownPanelController.shared.show(message: "Stopping services…")

    httpServer?.stop()
    httpServer = nil

    Task {
      await LocalAIStore.shared.stopForAppTermination()
      if DBMaintenanceStore.shared.activeRunID != nil {
        ShutdownPanelController.shared.show(message: "Stopping maintenance and restoring configured writers…")
        await DBMaintenanceStore.shared.stopForAppTermination()
      }
      await OKProxyClientStore.shared.stopForAppTermination()
      await OKRunLocalSwitchStore.shared.stopForAppTermination()
      ShutdownPanelController.shared.close()
      NSApplication.shared.reply(toApplicationShouldTerminate: true)
    }

    return .terminateLater
  }
}

@main
struct OkBrainCCEntry {
  @MainActor
  static func main() {
    let args = Array(CommandLine.arguments.dropFirst())
    let commandArgs = Array(args.drop(while: { ["--dev", "--prod"].contains($0) }))
    if commandArgs.first == "local-ai" {
      do { try LocalAI.cli(Array(commandArgs.dropFirst())) }
      catch {
        FileHandle.standardError.write(Data("Local AI: \(error.localizedDescription)\n".utf8))
        exit(1)
      }
      return
    }

    umask(0o077)
    let app = NSApplication.shared
    app.setActivationPolicy(.accessory)
    let delegate = AppDelegate()
    app.delegate = delegate
    withExtendedLifetime(delegate) {
      app.run()
    }
  }
}
