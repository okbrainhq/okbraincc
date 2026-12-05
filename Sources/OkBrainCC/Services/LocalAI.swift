import Darwin
import Foundation

struct LocalAISettings: Codable {
  static let defaultBindIP = "127.0.0.1"
  static let defaultPort = 11535
  static let defaultModel = "qwen3:0.6b"
  var bindIP = defaultBindIP
  var port = "\(defaultPort)"
  var modelPath: String? = nil
  var modelID = defaultModel

  private enum CodingKeys: String, CodingKey { case bindIP, port, modelPath, modelID }

  init() {}

  init(from decoder: Decoder) throws {
    let values = try decoder.container(keyedBy: CodingKeys.self)
    // Only a missing key (settings from before bind IP was added) gets the default.
    if values.contains(.bindIP) { bindIP = try values.decode(String.self, forKey: .bindIP) }
    port = try values.decode(String.self, forKey: .port)
    modelPath = try values.decodeIfPresent(String.self, forKey: .modelPath)
    modelID = try values.decode(String.self, forKey: .modelID)
  }

  var endpoint: Result<LocalAIEndpoint, LocalAI.Failure> {
    LocalAIEndpoint.validate(bindIP: bindIP, port: port)
  }
}

struct LocalAIEndpoint: Equatable {
  let ip: String
  let port: Int
  let isLoopback: Bool
  private let isIPv6: Bool

  private init(ip: String, port: Int, isLoopback: Bool, isIPv6: Bool) {
    self.ip = ip
    self.port = port
    self.isLoopback = isLoopback
    self.isIPv6 = isIPv6
  }

  var authority: String { "\(isIPv6 ? "[\(ip)]" : ip):\(port)" }
  var baseURL: String { "http://\(authority)/v1" }

  static func validate(bindIP: String, port: String) -> Result<Self, LocalAI.Failure> {
    guard let port = Int(port), (1...65535).contains(port) else {
      return .failure(.init("Enter a port between 1 and 65535."))
    }
    let ip = bindIP.trimmingCharacters(in: .whitespacesAndNewlines)
    let invalid = LocalAI.Failure("Enter a specific IPv4 or unscoped IPv6 bind IP. Wildcards, hostnames and link-local IPv6 addresses are not supported.")
    guard !ip.utf8.contains(0) else { return .failure(invalid) }

    var v4 = in_addr()
    if inet_pton(AF_INET, ip, &v4) == 1 {
      let bits = UInt32(bigEndian: v4.s_addr)
      guard bits != 0, bits != .max, bits >> 28 != 0xE else { return .failure(invalid) }
      return .success(Self(ip: ip, port: port, isLoopback: bits >> 24 == 127, isIPv6: false))
    }

    var v6 = in6_addr()
    guard inet_pton(AF_INET6, ip, &v6) == 1 else { return .failure(invalid) }
    let bytes = withUnsafeBytes(of: v6) { Array($0) }
    let isMapped = bytes.prefix(10).allSatisfy { $0 == 0 } && bytes[10] == 0xff && bytes[11] == 0xff
    let isLinkLocal = bytes[0] == 0xfe && (bytes[1] & 0xc0) == 0x80
    guard bytes.contains(where: { $0 != 0 }), bytes[0] != 0xff, !isMapped, !isLinkLocal else {
      return .failure(invalid)
    }
    var buffer = [CChar](repeating: 0, count: Int(INET6_ADDRSTRLEN))
    guard inet_ntop(AF_INET6, &v6, &buffer, socklen_t(buffer.count)) != nil else { return .failure(invalid) }
    let canonical = String(decoding: buffer.prefix { $0 != 0 }.map { UInt8(bitPattern: $0) }, as: UTF8.self)
    let isLoopback = bytes.prefix(15).allSatisfy { $0 == 0 } && bytes[15] == 1
    return .success(Self(ip: canonical, port: port, isLoopback: isLoopback, isIPv6: true))
  }
}

struct LocalAI {
  static let readyPrefix = "OKBRAINCC_LOCAL_AI_READY "
  static let modelRepo = "mlx-community/Qwen3-0.6B-4bit"
  static var supportsMLX: Bool {
    #if arch(arm64)
    true
    #else
    false
    #endif
  }

  struct Command {
    let executable: String
    var arguments: [String]
    var environment: [String: String]

    func process() -> Process {
      let process = Process()
      process.executableURL = URL(fileURLWithPath: executable)
      process.arguments = arguments
      process.environment = environment
      return process
    }

    // Replace the headless launcher, so Ctrl-C/SIGTERM goes straight to the runtime.
    func execute() throws {
      let argv = ([executable] + arguments).map { strdup($0) } + [nil]
      let envp = environment.map { strdup("\($0.key)=\($0.value)") } + [nil]
      defer { argv.forEach { free($0) }; envp.forEach { free($0) } }
      _ = execve(executable, argv, envp)
      let code = errno
      throw Failure("Could not run \(executable): \(String(cString: strerror(code)))")
    }
  }

  struct Failure: LocalizedError {
    let errorDescription: String?
    init(_ message: String) { errorDescription = message }
  }

  let root: URL
  init(root: URL? = nil) {
    let override = ProcessInfo.processInfo.environment["OKBRAINCC_LOCAL_AI_HOME"].flatMap { value in
      value.isEmpty ? nil : value
    }.map {
      URL(fileURLWithPath: $0, isDirectory: true).standardizedFileURL
    }
    self.root = root ?? override ?? FileManager.default.homeDirectoryForCurrentUser
      .appendingPathComponent("Library/Application Support/OkBrainCC\(AppEnvironment.current.stateDirectorySuffix)/LocalAI", isDirectory: true)
  }

  var settingsURL: URL { root.appendingPathComponent("settings.json") }
  var python: String { root.appendingPathComponent("venv/bin/python").path }
  var model: URL { root.appendingPathComponent("models/qwen3-0.6b-4bit") }
  var hasDownloadedModel: Bool {
    FileManager.default.fileExists(atPath: model.appendingPathComponent(".okbraincc-download-complete").path)
  }

  func load() throws -> LocalAISettings {
    guard FileManager.default.fileExists(atPath: settingsURL.path) else { return LocalAISettings() }
    return try JSONDecoder().decode(LocalAISettings.self, from: Data(contentsOf: settingsURL))
  }

  func save(_ settings: LocalAISettings) throws {
    try prepareRoot()
    try JSONEncoder().encode(settings).write(to: settingsURL, options: .atomic)
    try FileManager.default.setAttributes([.posixPermissions: 0o600], ofItemAtPath: settingsURL.path)
  }

  func prepareRoot() throws {
    try FileManager.default.createDirectory(at: root, withIntermediateDirectories: true,
                                            attributes: [.posixPermissions: 0o700])
    try FileManager.default.setAttributes([.posixPermissions: 0o700], ofItemAtPath: root.path)
  }

  private func resource(_ name: String) throws -> String {
    if let url = Bundle.main.url(forResource: name, withExtension: nil, subdirectory: "LocalAI") { return url.path }
    if Bundle.main.bundleURL.pathExtension != "app" {
      let path = URL(fileURLWithPath: #filePath).deletingLastPathComponent().deletingLastPathComponent()
        .deletingLastPathComponent().deletingLastPathComponent().appendingPathComponent("scripts/deploy/LocalAI/\(name)")
      if FileManager.default.fileExists(atPath: path.path) { return path.path }
    }
    throw Failure("Missing Local AI resource \(name). Rebuild the app bundle.")
  }

  private var environment: [String: String] {
    var env = ["PATH": "/usr/bin:/bin:/usr/sbin:/sbin", "HOME": root.path,
               "HF_HOME": root.appendingPathComponent("cache/huggingface").path,
               "HF_HUB_DISABLE_TELEMETRY": "1", "HF_HUB_DISABLE_IMPLICIT_TOKEN": "1",
               "HF_HUB_ENABLE_HF_TRANSFER": "0"]
    for key in ["TMPDIR", "HTTP_PROXY", "HTTPS_PROXY", "ALL_PROXY", "NO_PROXY", "SSL_CERT_FILE", "SSL_CERT_DIR"] {
      env[key] = ProcessInfo.processInfo.environment[key]
    }
    return env
  }

  func setup() throws -> Command {
    guard Self.supportsMLX else { throw Failure("MLX needs the native Apple silicon build of OkBrainCC.") }
    try prepareRoot()
    return Command(executable: "/bin/bash", arguments: [try resource("setup.sh"), root.path], environment: environment)
  }

  func runtime(_ arguments: [String], mock: Bool = false) throws -> Command {
    let executable = mock ? "/usr/bin/python3" : python
    guard FileManager.default.isExecutableFile(atPath: executable) else {
      throw Failure(mock ? "Mock testing requires /usr/bin/python3 (Xcode Command Line Tools)." : "Set up the MLX runtime first.")
    }
    return Command(executable: executable, arguments: ["-I", "-u", try resource("local_ai.py")] + arguments, environment: environment)
  }

  func download() throws -> Command {
    try prepareRoot()
    return try runtime(["download", model.path])
  }

  func serve(settings: LocalAISettings, approvedEndpoint: LocalAIEndpoint? = nil, mock: Bool = false) throws -> Command {
    let endpoint = try settings.endpoint.get()
    guard endpoint.isLoopback || approvedEndpoint == endpoint else {
      throw Failure("Confirm trusted-network access before starting Local AI at \(endpoint.baseURL).")
    }
    var arguments = ["serve", "--port", "\(endpoint.port)", "--bind-ip", endpoint.ip,
                     "--runtime", mock ? "mock" : "mlx-python", "--model-id", mock ? "mock" : settings.modelID]
    if !endpoint.isLoopback { arguments.append("--allow-non-loopback") }
    if let path = settings.modelPath { arguments += ["--model-path", path] }
    return try runtime(arguments, mock: mock)
  }

  static func cli(_ args: [String]) throws {
    let usage = """
      Usage: OkBrainCC local-ai check | setup | download | serve [--port PORT]
                             [--runtime mlx-python|mock] [--chat-path FOLDER] [--chat-alias ID]
      The CLI shares the GUI's environment, saved model and port. It always binds to 127.0.0.1, independently of the GUI's bind IP.
      Set OKBRAINCC_ENV=dev for a raw SwiftPM binary to use the dev profile.
      """
    if args.isEmpty || args == ["--help"] { print(usage); return }
    let local = LocalAI()
    let command: Command
    switch args[0] {
    case "check" where args.count == 1: command = try local.runtime(["check"])
    case "setup" where args.count == 1: command = try local.setup()
    case "download" where args.count == 1: command = try local.download()
    case "serve":
      var settings = try local.load()
      // Non-loopback binding is a GUI-only choice and requires confirmation each time.
      settings.bindIP = LocalAISettings.defaultBindIP
      // The CLI download shares files without overwriting the GUI's selected model.
      if settings.modelPath == nil, local.hasDownloadedModel {
        settings.modelPath = local.model.path
      }
      var mock = false
      var seen = Set<String>()
      var options = args.dropFirst().makeIterator()
      while let flag = options.next() {
        guard seen.insert(flag).inserted, let value = options.next(), !value.hasPrefix("--") else { throw Failure(usage) }
        switch flag {
        case "--port": settings.port = value
        case "--chat-path": settings.modelPath = URL(fileURLWithPath: (value as NSString).expandingTildeInPath).path
        case "--chat-alias": settings.modelID = value
        case "--runtime" where ["mlx-python", "mock"].contains(value): mock = value == "mock"
        default: throw Failure(usage)
        }
      }
      command = try local.serve(settings: settings, mock: mock)
    default: throw Failure(usage)
    }
    try command.execute()
  }
}
