import Darwin
import Foundation

struct LocalAISetupFailure: Sendable {
  let step: String
  let reason: String
}

/// The pipe reader never waits for UI work. Only a bounded, redacted tail crosses the lock.
final class LocalAISetupStream: @unchecked Sendable {
  static let byteLimit = 64 * 1024
  private let lock = NSLock()
  private var tail = Data("Starting MLX setup…\n".utf8)
  private var trimmed = false
  private var revision = 0

  func snapshot(after previous: Int) -> (revision: Int, text: String)? {
    lock.lock()
    guard revision != previous else { lock.unlock(); return nil }
    let (version, bytes, clipped) = (revision, tail, trimmed)
    lock.unlock()
    // Trimming by bytes may land on a UTF-8 continuation byte.
    let start = bytes.firstIndex { $0 & 0xC0 != 0x80 } ?? bytes.endIndex
    let text = String(decoding: bytes[start...], as: UTF8.self)
    return (version, (clipped ? "[Earlier setup output was trimmed.]\n" : "") + text)
  }

  func start(_ child: Process, completion: @escaping @MainActor (LocalAISetupFailure?) -> Void) throws {
    var environment = child.environment ?? [:]
    environment["OKBRAINCC_SETUP_CONSOLE"] = "1"
    child.environment = environment
    let pipe = Pipe()
    let reader = pipe.fileHandleForReading
    child.standardOutput = pipe
    child.standardError = pipe
    defer { try? pipe.fileHandleForWriting.close() }
    do { try child.run() }
    catch { try? reader.close(); throw error }

    DispatchQueue.global(qos: .utility).async { [self] in
      var framer = LineFramer()
      var bytes = [UInt8](repeating: 0, count: 8192)
      // Use read(2) so even short writes are delivered without waiting to fill a block.
      while true {
        let count = bytes.withUnsafeMutableBytes { Darwin.read(reader.fileDescriptor, $0.baseAddress, $0.count) }
        if count < 0 && errno == EINTR { continue }
        if count <= 0 {
          append(framer.finish())
          if count < 0 { append(Data("[Could not read all setup output.]\n".utf8)) }
          break
        }
        append(framer.consume(bytes.prefix(count)))
      }
      try? reader.close()
      child.waitUntilExit()
      let success = child.terminationReason == .exit && child.terminationStatus == 0
      let failure: LocalAISetupFailure?
      let result: String
      if success {
        failure = nil
        result = "MLX setup complete. The runtime is ready.\n"
      } else if child.terminationReason == .uncaughtSignal {
        let reason = "Setup was interrupted by signal \(child.terminationStatus)."
        failure = LocalAISetupFailure(step: framer.step.title, reason: reason)
        result = "MLX setup failed. \(reason)\n"
      } else {
        let status = "exit code \(child.terminationStatus)"
        failure = LocalAISetupFailure(step: framer.step.title, reason: framer.reason ?? "Setup exited with code \(child.terminationStatus).")
        result = "MLX setup failed (\(status)).\n"
      }
      append(Data(result.utf8))
      DispatchQueue.main.async { completion(failure) }
    }
  }

  func recordLaunchFailure(_ error: Error) -> LocalAISetupFailure {
    let reason = Self.calloutReason(Self.redactURLs(error.localizedDescription))
    append(Data("Could not start MLX setup: \(reason)\n".utf8))
    return LocalAISetupFailure(step: "Starting setup", reason: reason)
  }

  private static func calloutReason(_ text: String) -> String {
    let compact = text.split(whereSeparator: \.isWhitespace).joined(separator: " ")
    let limit = 280
    return compact.count > limit ? String(compact.prefix(limit)) + "…" : compact
  }

  private func append(_ output: Data) {
    guard !output.isEmpty else { return }
    lock.lock()
    defer { lock.unlock() }
    tail.append(output)
    if tail.count > Self.byteLimit {
      tail = Data(tail.suffix(Self.byteLimit))
      trimmed = true
    }
    revision &+= 1
  }

  static func redactURLs(_ line: String) -> String {
    guard line.contains("://") else { return line }
    return urlPattern.stringByReplacingMatches(
      in: line, range: NSRange(line.startIndex..., in: line), withTemplate: "[URL redacted]"
    )
  }

  // Redact the entire URL, not just userinfo: tokens can also be in paths or queries.
  // Start once per scheme-like token and don't backtrack through long non-URL tokens.
  private static let urlPattern = try! NSRegularExpression(pattern: #"(?i)(?<![a-z0-9+.-])[a-z0-9+.-]*+://\S*"#)

  // These IDs come from setup.sh; keep them out of the user-visible transcript.
  private enum Step: String {
    case prepare, downloadUV, verifyUV, unpackUV, python, packages, metal

    var title: String {
      switch self {
      case .prepare: "Preparing the private runtime"
      case .downloadUV: "Downloading the pinned uv executable"
      case .verifyUV: "Verifying the uv download checksum"
      case .unpackUV: "Unpacking uv"
      case .python: "Preparing Python 3.12"
      case .packages: "Installing MLX LM and dependencies"
      case .metal: "Checking MLX on Metal"
      }
    }
  }

  private struct LineFramer {
    private static let lineLimit = 16 * 1024
    private static let stagePrefix = "OKBRAINCC_SETUP_STAGE="
    private static let diagnostic = try! NSRegularExpression(pattern:
      #"(?i)\b(?:error:|fatal:|caused by:|curl:|local ai:|(?:failed|could not|cannot|can't|unable to|permission denied|no space left|not found|no such file|did not match|timed out|unauthorized|forbidden|needs native)\b)"#)
    private(set) var step: Step = .prepare
    private(set) var reason: String?
    private var line: [UInt8] = []
    private var discarding = false
    private var afterCR = false

    mutating func consume(_ bytes: ArraySlice<UInt8>) -> Data {
      var output = Data()
      for byte in bytes {
        if byte == 10 || byte == 13 {
          if byte != 10 || !afterCR { emit(into: &output) }
          afterCR = byte == 13
        } else {
          afterCR = false
          guard !discarding else { continue }
          if line.count == Self.lineLimit {
            // Don't show a fragment of a record that might split a credential-bearing URL.
            line.removeAll(keepingCapacity: true)
            discarding = true
          } else { line.append(byte) }
        }
      }
      return output
    }

    mutating func finish() -> Data {
      var output = Data()
      if discarding || !line.isEmpty { emit(into: &output) }
      return output
    }

    private mutating func emit(into output: inout Data) {
      defer {
        line.removeAll(keepingCapacity: true)
        discarding = false
      }
      if discarding {
        output.append(contentsOf: "[Overlong setup output line omitted.]\n".utf8)
        return
      }
      let raw = String(decoding: line, as: UTF8.self)
      if raw.hasPrefix(Self.stagePrefix), let next = Step(rawValue: String(raw.dropFirst(Self.stagePrefix.count))) {
        step = next
        reason = nil
        return
      }
      let text = LocalAISetupStream.redactURLs(raw)
      if Self.diagnostic.firstMatch(in: text, range: NSRange(text.startIndex..., in: text)) != nil {
        reason = LocalAISetupStream.calloutReason(text)
      }
      output.append(contentsOf: text.utf8)
      output.append(10)
    }
  }
}
