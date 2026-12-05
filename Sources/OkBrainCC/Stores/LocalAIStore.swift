import Darwin
import SwiftUI

@MainActor
final class LocalAIConsoleOutput: ObservableObject {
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
  @Published private(set) var serverFailed = false
  let setupConsole = LocalAIConsoleOutput()
  let serverConsole = LocalAIConsoleOutput()
  private let serverStream = LocalAIServerStream()
  private var serverRefresh: Task<Void, Never>?
  private var serverRevision = -1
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
      launchServer(endpoint, approvedEndpoint: approvedEndpoint)
    }
  }

  private func launchServer(_ endpoint: LocalAIEndpoint, approvedEndpoint: LocalAIEndpoint?) {
    serverFailed = false
    activeEndpoint = endpoint
    activity = .starting
    message = "Starting Local AI and loading the model…"
    serverStream.begin(at: endpoint)
    refreshServerConsole()
    do {
      let child = try local.serve(settings: settings, approvedEndpoint: approvedEndpoint).process()
      process = child
      try serverStream.start(child, endpoint: endpoint) { [weak self] in
        guard let self, self.process === child else { return }
        self.finishServer(child, endpoint: endpoint)
      }
      serverRefresh = Task { [weak self] in
        while !Task.isCancelled {
          do { try await Task.sleep(for: .milliseconds(100)) }
          catch { break }
          guard let self else { return }
          self.refreshServerConsole()
        }
      }
    } catch {
      let reason = (error as? LocalAI.Failure)?.errorDescription ?? "Could not launch the server process."
      message = "Could not start Local AI at \(endpoint.baseURL): \(reason)"
      serverStream.append(message)
      serverFailed = true
      process = nil
      activeEndpoint = nil
      activity = nil
      refreshServerConsole()
    }
  }

  private func refreshServerConsole() {
    guard let snapshot = serverStream.snapshot(after: serverRevision) else { return }
    serverRevision = snapshot.revision
    serverConsole.text = snapshot.text
    if snapshot.readiness == .ready, activity == .starting, let endpoint = activeEndpoint {
      activity = .serving
      message = "Local AI is running at \(endpoint.baseURL)."
    }
  }

  private func finishServer(_ child: Process, endpoint: LocalAIEndpoint) {
    serverRefresh?.cancel()
    serverRefresh = nil
    refreshServerConsole()
    let result = child.terminationReason == .uncaughtSignal
      ? "signal \(child.terminationStatus)" : "exit code \(child.terminationStatus)"
    if activity == .stopping {
      message = "Local AI stopped at \(endpoint.baseURL)."
      serverStream.append("Local AI stopped (\(result)).")
    } else {
      let problem = activity == .starting ? "Local AI could not start" : "Local AI exited unexpectedly"
      message = "\(problem) at \(endpoint.baseURL). See the Server Console."
      serverStream.append("\(problem) (\(result)).")
      serverFailed = true
    }
    activeEndpoint = nil
    activity = nil
    process = nil
    refreshServerConsole()
  }

  func stop() {
    guard canStop, let process, process.isRunning else { return }
    activity = .stopping
    message = "Stopping Local AI…"
    serverStream.stop()
    refreshServerConsole()
  }

  func stopForAppTermination() async {
    guard let process, process.isRunning else { return }
    if activity == .setup { cancelSetup() }
    else if canStop { stop() }
    else if activeEndpoint == nil { process.terminate() }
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
      process = nil
      activity = nil
      message = error.localizedDescription
    }
  }

  private func consume(_ data: Data, child: Process) {
    guard process === child else { return }
    pendingOutput.append(data)
    while let newline = pendingOutput.firstIndex(of: 10) {
      let line = String(decoding: pendingOutput[..<newline], as: UTF8.self)
      pendingOutput.removeSubrange(...newline)
      appendLog(line + "\n")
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
    process = nil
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
      break // Server lifecycle and output use the dedicated server stream.
    }
  }
}
