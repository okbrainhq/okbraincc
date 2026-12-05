import Darwin
import SwiftUI

@MainActor
final class LocalAISetupConsole: ObservableObject {
  @Published fileprivate(set) var text = ""
}

@MainActor
final class LocalAIStore: ObservableObject {
  static let shared = LocalAIStore(local: LocalAI())
  enum Activity { case checking, setup, download, starting, serving, stopping }
  @Published var settings = LocalAISettings()
  @Published private(set) var activity: Activity?
  @Published private(set) var runtimeReady = false
  @Published private(set) var message = "Set up the runtime, then choose a chat model."
  @Published private(set) var logs = ""
  @Published private(set) var setupFailure: LocalAISetupFailure?
  @Published private(set) var setupCancelling = false
  @Published private(set) var activeEndpoint: LocalAIEndpoint?
  let setupConsole = LocalAISetupConsole()
  private let local: LocalAI
  private var setupStream: LocalAISetupStream?
  private var process: Process?
  private var pendingOutput = Data()
  private var setupRefresh: Task<Void, Never>?
  private var setupRevision = -1

  init(local: LocalAI) {
    self.local = local
    do {
      settings = try local.load()
      if settings.modelPath == nil, local.hasDownloadedModel { settings.modelPath = local.model.path }
    } catch {
      // Require an explicit IP rather than launch with defaults after a settings read failure.
      settings.bindIP = ""
      message = "Could not read Local AI settings: \(error.localizedDescription)"
    }
  }

  var busy: Bool { activity != nil }
  var canStop: Bool { activity == .starting || activity == .serving }

  func check(timeout: Duration = .seconds(60)) {
    guard LocalAI.supportsMLX, !busy, FileManager.default.isExecutableFile(atPath: local.python) else { return }
    run(.checking, "Checking the private MLX runtime…", timeout: timeout) { try local.runtime(["check"]) }
  }

  func setup() { runSetup { try local.setup() } }

  func runSetup(timeout: Duration? = nil, _ command: () throws -> LocalAI.Command) {
    guard !busy else { return }
    let stream = LocalAISetupStream()
    setupStream = stream
    setupRevision = -1
    setupFailure = nil
    setupCancelling = false
    refreshSetupConsole(stream)
    logs = ""
    activity = .setup
    message = "Setting up MLX…"
    do {
      let child = try command().process()
      process = child
      try stream.start(child, timeout: timeout) { [weak self] failure, cancelled in
        guard let self, self.process === child else { return }
        self.setupRefresh?.cancel()
        self.setupRefresh = nil
        self.refreshSetupConsole(stream)
        self.finishSetup(failure: failure, cancelled: cancelled)
      }
      // Poll the bounded snapshot; the reader does not queue a UI callback for every write.
      setupRefresh = Task { [weak self] in
        while !Task.isCancelled {
          do { try await Task.sleep(for: .milliseconds(100)) }
          catch { break }
          guard let self else { return }
          self.refreshSetupConsole(stream)
        }
      }
    } catch {
      let failure = stream.recordLaunchFailure(error)
      refreshSetupConsole(stream)
      finishSetup(failure: failure)
    }
  }

  private func refreshSetupConsole(_ stream: LocalAISetupStream) {
    guard let snapshot = stream.snapshot(after: setupRevision) else { return }
    setupRevision = snapshot.revision
    setupConsole.text = snapshot.text
  }

  func cancelSetup() {
    guard activity == .setup, !setupCancelling else { return }
    setupCancelling = true
    message = "Cancelling MLX setup…"
    setupStream?.cancel()
  }

  private func finishSetup(failure: LocalAISetupFailure?, cancelled: Bool = false) {
    process = nil
    setupStream = nil
    setupCancelling = false
    setupFailure = failure
    runtimeReady = failure == nil && !cancelled
    activity = nil
    if cancelled { message = "MLX setup cancelled. You can run setup again." }
    else { message = failure == nil ? "MLX runtime is ready." : "MLX setup failed. See the Setup Console for details." }
  }

  func download() {
    guard runtimeReady else { return }
    run(.download, "Downloading the starter model…") { try local.download() }
  }

  func setModel(_ url: URL) {
    settings.modelPath = url.path
    settings.modelID = LocalAISettings.defaultModel
    if save() { message = "Selected \(url.lastPathComponent)." }
  }

  func start(approvedEndpoint: LocalAIEndpoint? = nil) {
    guard !busy, runtimeReady, settings.modelPath != nil else { return }
    switch settings.endpoint {
    case .failure(let error):
      message = error.localizedDescription
    case .success(let endpoint):
      if let approvedEndpoint, approvedEndpoint != endpoint {
        message = "The endpoint changed to \(endpoint.baseURL). Review it before starting Local AI."
        return
      }
      guard endpoint.isLoopback || approvedEndpoint != nil else {
        message = "Confirm trusted-network access before starting Local AI at \(endpoint.baseURL)."
        return
      }
      guard save() else { return }
      activeEndpoint = endpoint
      run(.starting, "Starting Local AI at \(endpoint.baseURL) and loading the model…") {
        try local.serve(settings: settings, approvedEndpoint: approvedEndpoint)
      }
    }
  }

  func stop() {
    guard let process, process.isRunning else { return }
    activity = .stopping
    message = activeEndpoint.map { "Stopping Local AI at \($0.baseURL)…" } ?? "Stopping Local AI…"
    process.terminate()
  }

  func stopForAppTermination() async {
    guard let process, process.isRunning else { return }
    if activity == .setup { cancelSetup() }
    else { stop() }
    for _ in 0..<30 where process.isRunning { try? await Task.sleep(for: .milliseconds(100)) }
    if process.isRunning { kill(process.processIdentifier, SIGKILL) }
  }

  @discardableResult
  func save() -> Bool {
    do { try local.save(settings); return true }
    catch { message = "Could not save Local AI settings: \(error.localizedDescription)"; return false }
  }

  private func run(_ kind: Activity, _ status: String, timeout: Duration? = nil,
                   command: () throws -> LocalAI.Command) {
    guard !busy else { return }
    do {
      let child = try command().process()
      pendingOutput.removeAll()
      logs = ""
      process = child
      activity = kind
      message = status
      try LocalAIProcessOutput.start(child, timeout: timeout) { [weak self] bytes in
        let chunk = Data(bytes)
        DispatchQueue.main.async { self?.consume(chunk, child: child) }
      } onExit: { [weak self] stop, _ in
        DispatchQueue.main.async { self?.finished(child, kind: kind, timedOut: stop == .timedOut) }
      }
    } catch {
      let endpoint = activeEndpoint
      process = nil
      activeEndpoint = nil
      activity = nil
      message = endpoint.map { "Could not start Local AI at \($0.baseURL): \(error.localizedDescription)" }
        ?? error.localizedDescription
    }
  }

  private func consume(_ data: Data, child: Process) {
    guard process === child else { return }
    pendingOutput.append(data)
    while let newline = pendingOutput.firstIndex(of: 10) {
      let line = String(decoding: pendingOutput[..<newline], as: UTF8.self)
      pendingOutput.removeSubrange(...newline)
      if let endpoint = activeEndpoint, line.hasPrefix(LocalAI.readyPrefix) {
        guard activity == .starting else { continue }
        if line == LocalAI.readyPrefix + endpoint.baseURL {
          activity = .serving
          message = "Local AI is running at \(endpoint.baseURL)."
        } else {
          appendLog("Unexpected listener endpoint; expected \(endpoint.baseURL). Stopping the server.\n\(line)\n")
          if child.isRunning { child.terminate() }
          return
        }
      } else {
        appendLog(line + "\n")
      }
    }
    if pendingOutput.count > 16_384 { pendingOutput.removeAll() }
  }

  private func appendLog(_ text: String) {
    logs.append(text.replacingOccurrences(of: "\r", with: "\n"))
    if logs.count > 12_000 { logs = String(logs.suffix(12_000)) }
  }

  private func finished(_ child: Process, kind: Activity, timedOut: Bool) {
    guard process === child else { return }
    appendLog(String(decoding: pendingOutput, as: UTF8.self))
    pendingOutput.removeAll()
    let stopped = activity == .stopping
    let wasStarting = activity == .starting
    let endpoint = activeEndpoint
    process = nil
    activeEndpoint = nil
    activity = nil
    let success = !timedOut && child.terminationReason == .exit && child.terminationStatus == 0
    switch kind {
    case .checking, .setup:
      runtimeReady = success
      if timedOut {
        message = "The MLX runtime check timed out. Run Set Up MLX to repair the runtime."
        appendLog("\nMLX runtime check timed out.\n")
      } else {
        message = success ? "MLX runtime is ready." : "MLX is not ready. Run Set Up MLX or check the log."
      }
    case .download:
      if success { setModel(local.model) }
      else { message = "Download failed. Check the log, then retry to resume." }
    case .starting, .serving, .stopping:
      let location = endpoint.map { " at \($0.baseURL)" } ?? ""
      if stopped { message = "Local AI stopped\(location)." }
      else if wasStarting { message = "Local AI could not start\(location). Check the log for details." }
      else { message = "Local AI exited\(location). Check the log for details." }
    }
  }
}
