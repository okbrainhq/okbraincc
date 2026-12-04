import Darwin
import Foundation

struct LocalAISettings: Codable {
  static let defaultPort = 11535
  static let defaultModel = "qwen3:0.6b"
  var port = "\(defaultPort)"
  var modelPath: String? = nil
  var modelID = defaultModel

  var portNumber: Int? {
    guard let number = Int(port), (1...65535).contains(number) else { return nil }
    return number
  }

  var baseURL: String? {
    guard let portNumber else { return nil }
    return "http://127.0.0.1:\(portNumber)/v1"
  }
}

struct LocalAI {
  static let readyLine = "OKBRAINCC_LOCAL_AI_READY"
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

  func serve(settings: LocalAISettings, mock: Bool = false) throws -> Command {
    guard let port = settings.portNumber else { throw Failure("Enter a port between 1 and 65535.") }
    var arguments = ["serve", "--port", "\(port)", "--runtime", mock ? "mock" : "mlx-python",
                     "--model-id", mock ? "mock" : settings.modelID]
    if let path = settings.modelPath { arguments += ["--model-path", path] }
    return try runtime(arguments, mock: mock)
  }

  static func cli(_ args: [String]) throws {
    let usage = """
      Usage: OkBrainCC local-ai check | setup | download | serve [--port PORT]
                             [--runtime mlx-python|mock] [--chat-path FOLDER] [--chat-alias ID]
      The CLI shares the GUI's environment, model and default port, and serves only on 127.0.0.1.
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
