import Foundation

/// A session-scoped transcript. The managed server is a direct child; there is no log file to tail.
/// Only closed, typed records can reach the transcript, even if a child writes other output.
final class LocalAIServerStream: @unchecked Sendable {
  static let lineLimit = 300
  private static let eventPrefix = "OKBRAINCC_LOCAL_AI_EVENT "
  enum Readiness { case waiting, ready, mismatched }
  struct Snapshot {
    let revision: Int
    let text: String
    let readiness: Readiness
  }

  private let lock = NSLock()
  private var revision = 0
  private var lines: [String] = []
  private var trimmed = false
  private var readiness = Readiness.waiting
  private var stopRequested = false

  func begin(at endpoint: LocalAIEndpoint) {
    lock.lock()
    readiness = .waiting
    stopRequested = false
    appendLocked("Starting Local AI at \(endpoint.baseURL)…")
    lock.unlock()
  }

  func stop() {
    lock.lock()
    stopRequested = true
    appendLocked("Stopping Local AI…")
    lock.unlock()
  }

  func append(_ message: String) {
    lock.lock()
    appendLocked(message)
    lock.unlock()
  }

  private func appendLocked(_ message: String) {
    lines.append(message)
    if lines.count > Self.lineLimit {
      lines.removeFirst(lines.count - Self.lineLimit)
      trimmed = true
    }
    revision &+= 1
  }

  func snapshot(after previous: Int) -> Snapshot? {
    lock.lock()
    guard revision != previous else { lock.unlock(); return nil }
    let (version, tail, clipped, state) = (revision, lines, trimmed, readiness)
    lock.unlock()
    let text = (clipped ? "[Earlier server output was trimmed.]\n" : "") + tail.joined(separator: "\n")
    return Snapshot(revision: version, text: text, readiness: state)
  }

  private var shouldStop: Bool {
    lock.lock()
    defer { lock.unlock() }
    return stopRequested || readiness == .mismatched
  }

  private func receive(_ record: String, endpoint: LocalAIEndpoint) {
    if record.hasPrefix(LocalAI.readyPrefix) {
      lock.lock()
      defer { lock.unlock() }
      guard !stopRequested, readiness != .mismatched else { return }
      if record != LocalAI.readyPrefix + endpoint.baseURL {
        readiness = .mismatched
        appendLocked("Unexpected listener endpoint; expected \(endpoint.baseURL). Stopping the server.")
      } else if readiness == .waiting {
        readiness = .ready
        appendLocked("Ready · \(endpoint.baseURL)")
      }
    } else if let event = Self.render(record, endpoint: endpoint) {
      append(event)
    }
  }

  func start(_ child: Process, endpoint: LocalAIEndpoint,
             completion: @escaping @MainActor () -> Void) throws {
    var environment = child.environment ?? ProcessInfo.processInfo.environment
    environment["OKBRAINCC_SERVER_CONSOLE"] = "1"
    child.environment = environment
    // Framing runs only on the pipe reader. Don't queue raw bytes or per-line UI work.
    var line: [UInt8] = []
    var discarded = false
    try LocalAIProcessOutput.start(child, isCancelled: { [self] in shouldStop }) { [self] bytes in
      for byte in bytes {
        if byte == 10 {
          if !discarded, !line.isEmpty { receive(String(decoding: line, as: UTF8.self), endpoint: endpoint) }
          line.removeAll(keepingCapacity: true)
          discarded = false
        } else if !discarded {
          // Never accept a fragment of an overlong or non-ASCII record.
          if line.count == 256 || !(32...126).contains(byte) { discarded = true }
          else { line.append(byte) }
        }
      }
    } onExit: { [self] _, readFailed in
      // An incomplete record is not valid wire output, even if it looks plausible.
      if readFailed { append("Could not read all server output.") }
      DispatchQueue.main.async { completion() }
    }
  }

  private static let messages = [
    "binding": "Preparing listener…",
    "loading": "Loading model and tokenizer…",
    "health": "Checking the bound listener…",
    "generating": "Chat request accepted; generating…",
    "chat-disconnected": "Chat response interrupted by a disconnect or timeout.",
    "chat-failed": "Chat generation failed.",
    "request-interrupted": "Request handling was interrupted.",
    "model-id": "Invalid API model ID. Use 1–128 letters, numbers, or . _ : / - characters.",
    "model-missing": "Download or select a model first.",
    "model-folder": "Choose an MLX LM chat folder with config, tokenizer and safetensors weights.",
    "model-template": "This model has no chat template; choose a chat/instruction model.",
    "model-load": "Could not load the model or tokenizer. Check that the model is compatible with MLX LM.",
    "runtime-unavailable": "MLX runtime is unavailable. Check or reinstall the MLX runtime.",
    "health-failed": "Startup health check failed.",
    "configuration-invalid": "Invalid server configuration.",
    "server-failed": "Local AI server failed unexpectedly.",
  ]
  private static let listenerActions = ["create": "create a listener for", "bind": "bind", "listen": "listen at"]
  private static let listenerReasons = ["in-use": "Address already in use", "unavailable": "Address not available",
                                       "denied": "Permission denied", "failed": "Socket operation failed"]
  private static let routes = ["GET /health", "GET /v1/models", "POST /v1/chat/completions", "Other request"]

  private static func render(_ record: String, endpoint: LocalAIEndpoint) -> String? {
    guard record.hasPrefix(eventPrefix) else { return nil }
    let event = String(record.dropFirst(eventPrefix.count))
    if let message = messages[event] { return message }
    for (stage, action) in listenerActions where event.hasPrefix(stage + "-") {
      if let reason = listenerReasons[String(event.dropFirst(stage.count + 1))] {
        return "Could not \(action) \(endpoint.baseURL): \(reason)."
      }
    }
    for route in routes {
      let prefix = "http \(route) "
      guard event.hasPrefix(prefix) else { continue }
      let digits = event.dropFirst(prefix.count).utf8
      guard digits.count == 3, digits.allSatisfy({ (48...57).contains($0) }),
            let status = Int(event.suffix(3)), (100...599).contains(status),
            !(route == "GET /health" && status == 200) else { return nil }
      return "\(route) → \(status)"
    }
    return nil
  }
}
