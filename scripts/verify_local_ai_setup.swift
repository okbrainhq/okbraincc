import Foundation

// Run by scripts/test.sh using swiftc (works with Command Line Tools alone).
@main
@MainActor
struct VerifyLocalAISetup {
  static func main() async throws {
    try await testOutputIsLiveAndFailureSurvivesChattyChild()
    print("Local AI setup: live stdout/stderr, URL redaction, busy guard, chatty child and failed-step diagnostic passed")
    try await testSilentFailureReportsCurrentStepAndExitCode()
    print("Local AI setup: failed-step exit-code fallback passed")
    try await testLaunchFailureAndSuccessfulRetryRetainResults()
    print("Local AI setup: launch failure, successful retry and retained output passed")
    try await testInheritedPipeDoesNotBlockCompletion()
    try await testSetupTimeoutAndCancellation()
    try await testAutomaticCheckTimeoutUnblocksSetup()
    print("Local AI setup: inherited output, closed stdin, hung process timeout, cancellation and check recovery passed")
    try await testBindSettingsAndLaunch()
    print("Local AI server: saved/default address, input validation, approval, launch endpoint and failure reporting passed (no sockets)")
  }

  private static func expect(_ condition: Bool, _ message: String = "unexpected result",
                             file: StaticString = #file, line: UInt = #line) {
    precondition(condition, message, file: file, line: line)
  }

  private static func expectEqual<T: Equatable>(_ actual: T, _ expected: T,
                                                 file: StaticString = #file, line: UInt = #line) {
    expect(actual == expected, "expected \(expected), got \(actual)", file: file, line: line)
  }
  private static func testOutputIsLiveAndFailureSurvivesChattyChild() async throws {
    let root = try makeTempRoot()
    defer { try? FileManager.default.removeItem(at: root) }
    let store = LocalAIStore(local: LocalAI(root: root))
    let release = root.appendingPathComponent("release")
    let wroteBurst = root.appendingPathComponent("wrote-burst")

    store.runSetup {
      fakeCommand(#"""
        set -e
        [[ "$OKBRAINCC_SETUP_CONSOLE" == 1 ]]
        printf 'OKBRAINCC_SETUP_STAGE=python\n'
        printf 'stdout: preparing Python\342'
        printf '\200\246\n'
        printf 'stderr: index https://test-user:' >&2
        /bin/sleep 0.2
        printf 'test-password@private.invalid/simple?token=test-token\r\n' >&2
        for ((i=0; i<400; i++)); do
          if [[ -f "$1" ]]; then break; fi
          /bin/sleep 0.05
        done
        [[ -f "$1" ]] || exit 99
        printf 'OKBRAINCC_SETUP_STAGE=packages\n'
        /usr/bin/awk 'BEGIN {
          for (i=0; i<65000; i++) printf "chatty %06d....................................................................................................................\n", i
          printf "https://test-user:"
          for (i=0; i<20000; i++) printf "x"
          print "test-long-password@private.invalid"
        }'
        printf 'error: unable to fetch wheel from https://private.invalid/test-path-token' >&2
        touch "$2"
        exit 23
        """#, arguments: [release.path, wroteBurst.path])
    }

    let live = await waitUntil {
      store.setupConsole.text.contains("stdout: preparing Python…\n") &&
        store.setupConsole.text.contains("stderr: index [URL redacted]\n")
    }
    expect(live, "Both streams should be visible before the fake child is released")
    expectEqual(store.activity, .setup)
    expect(!(store.setupConsole.text.contains("test-password")))
    expect(!(store.setupConsole.text.contains("test-token")))
    expect(!(store.setupConsole.text.contains("test-user")))
    expect(!(store.setupConsole.text.contains("private.invalid")))
    store.runSetup { preconditionFailure("Must not start a second setup while one is running") }

    try Data().write(to: release)
    expect(waitForFileWithoutUI(wroteBurst), "The child must write several MiB without any main actor progress")
    let finished = await waitUntil { !store.busy }
    expect(finished)
    expect(!(store.runtimeReady))
    expect(store.message.contains("Setup Console"))
    expectEqual(store.setupFailure?.step, "Installing MLX LM and dependencies")
    expectEqual(store.setupFailure?.reason, "error: unable to fetch wheel from [URL redacted]")
    let output = store.setupConsole.text
    expect(!(output.contains("OKBRAINCC_SETUP_STAGE=")))
    expect(output.hasPrefix("[Earlier setup output was trimmed.]\n"))
    expect(output.utf8.count <= LocalAISetupStream.byteLimit + 40)
    expect(output.contains("[Overlong setup output line omitted.]\n"))
    expect(!(output.contains("test-long-password")))
    expect(!(output.contains("test-path-token")))
    expect(output.hasSuffix("error: unable to fetch wheel from [URL redacted]\nMLX setup failed (exit code 23).\n"))
  }

  private static func testSilentFailureReportsCurrentStepAndExitCode() async throws {
    let root = try makeTempRoot()
    defer { try? FileManager.default.removeItem(at: root) }
    let store = LocalAIStore(local: LocalAI(root: root))
    store.runSetup {
      fakeCommand(#"""
        printf 'OKBRAINCC_SETUP_STAGE=packages\nerror: recovered from a package mirror error\n'
        printf 'OKBRAINCC_SETUP_STAGE=metal\nChecking MLX on Metal…\n'
        exit 17
        """#)
    }
    let finished = await waitUntil { !store.busy }
    expect(finished)
    expectEqual(store.setupFailure?.step, "Checking MLX on Metal")
    expectEqual(store.setupFailure?.reason, "Setup exited with code 17.")
    expect(store.setupConsole.text.contains("recovered from a package mirror error"))
    expect(store.setupConsole.text.hasSuffix("MLX setup failed (exit code 17).\n"))
  }

  private static func testLaunchFailureAndSuccessfulRetryRetainResults() async throws {
    let root = try makeTempRoot()
    defer { try? FileManager.default.removeItem(at: root) }
    let store = LocalAIStore(local: LocalAI(root: root))
    store.runSetup {
      LocalAI.Command(executable: root.appendingPathComponent("not-an-executable").path, arguments: [], environment: [:])
    }
    expect(!(store.busy))
    expect(!(store.runtimeReady))
    expectEqual(store.setupFailure?.step, "Starting setup")
    expect(!(store.setupFailure?.reason.isEmpty ?? true))
    expect(store.setupConsole.text.contains("Could not start MLX setup:"))

    store.runSetup { fakeCommand(#"printf 'Metal check passed\n'"#) }
    let completed = await waitUntil { !store.busy }
    expect(completed)
    expect(store.runtimeReady)
    let completedOutput = store.setupConsole.text
    expect(!(completedOutput.contains("Could not start")))
    expect(completedOutput.hasSuffix("Metal check passed\nMLX setup complete. The runtime is ready.\n"))

    // A later runtime check uses the separate, existing Local AI Log and does not clear setup output.
    if LocalAI.supportsMLX {
      let python = root.appendingPathComponent("venv/bin/python")
      try FileManager.default.createDirectory(at: python.deletingLastPathComponent(), withIntermediateDirectories: true)
      try Data("#!/bin/bash\nprintf 'post-setup check\\n'\n".utf8).write(to: python)
      try FileManager.default.setAttributes([.posixPermissions: 0o700], ofItemAtPath: python.path)
      store.check()
      let checked = await waitUntil { !store.busy }
      expect(checked)
      expectEqual(store.logs, "post-setup check\n")
      expectEqual(store.setupConsole.text, completedOutput)
    }
  }

  private static func testInheritedPipeDoesNotBlockCompletion() async throws {
    let root = try makeTempRoot()
    defer { try? FileManager.default.removeItem(at: root) }
    let store = LocalAIStore(local: LocalAI(root: root))
    store.runSetup {
      fakeCommand(#"""
        if read -r input; then exit 43; fi
        /bin/sleep 6 &
        printf 'final diagnostic without a newline' >&2
        exit 19
        """#)
    }
    let finished = await waitUntil(seconds: 3) { !store.busy }
    expect(finished, "Direct child exit must complete setup while a descendant has stdout open")
    expectEqual(store.setupFailure?.reason, "Setup exited with code 19.")
    expect(store.setupConsole.text.contains("final diagnostic without a newline\n"))
  }

  private static func testSetupTimeoutAndCancellation() async throws {
    let root = try makeTempRoot()
    defer { try? FileManager.default.removeItem(at: root) }
    let store = LocalAIStore(local: LocalAI(root: root))
    store.runSetup(timeout: .seconds(1)) {
      fakeCommand(#"""
        trap '' TERM
        printf 'OKBRAINCC_SETUP_STAGE=metal\nChecking MLX on Metal…\n'
        exec /bin/sleep 8
        """#)
    }
    let timedOut = await waitUntil(seconds: 5) { !store.busy }
    expect(timedOut, "A setup that ignores TERM must not leave the store busy")
    expectEqual(store.setupFailure?.step, "Checking MLX on Metal")
    expect(store.setupFailure?.reason.contains("time limit") == true)
    expect(!store.runtimeReady)

    store.runSetup {
      fakeCommand(#"""
        printf 'Waiting for packages\n'
        /bin/sleep 2
        printf 'Still downloading packages\n'
        exec /bin/sleep 8
        """#)
    }
    let running = await waitUntil(seconds: 5) { store.setupConsole.text.contains("Still downloading packages") }
    expect(running && store.activity == .setup, "Setup with no injected deadline must keep reporting progress")
    store.cancelSetup()
    expect(store.setupCancelling)
    let cancelled = await waitUntil(seconds: 4) { !store.busy }
    expect(cancelled)
    expect(!store.setupCancelling && !store.runtimeReady && store.setupFailure == nil)
    expect(store.setupConsole.text.hasSuffix("MLX setup cancelled. You can run setup again.\n"))
    store.runSetup { fakeCommand("exit 0") }
    let retried = await waitUntil { !store.busy }
    expect(retried && store.runtimeReady)
  }

  private static func testAutomaticCheckTimeoutUnblocksSetup() async throws {
    guard LocalAI.supportsMLX else { return }
    let root = try makeTempRoot()
    defer { try? FileManager.default.removeItem(at: root) }
    let store = LocalAIStore(local: LocalAI(root: root))
    let python = root.appendingPathComponent("venv/bin/python")
    try FileManager.default.createDirectory(at: python.deletingLastPathComponent(), withIntermediateDirectories: true)
    try Data("#!/bin/bash\nexec /bin/sleep 8\n".utf8).write(to: python)
    try FileManager.default.setAttributes([.posixPermissions: 0o700], ofItemAtPath: python.path)
    store.check(timeout: .milliseconds(250))
    expectEqual(store.activity, .checking)
    let checked = await waitUntil(seconds: 4) { !store.busy }
    expect(checked && !store.runtimeReady && store.message.contains("timed out"))
    store.runSetup { fakeCommand("exit 0") }
    let completed = await waitUntil { !store.busy }
    expect(completed && store.runtimeReady)
  }

  private static func testBindSettingsAndLaunch() async throws {
    let root = try makeTempRoot()
    defer { try? FileManager.default.removeItem(at: root) }
    let local = LocalAI(root: root)
    let defaults = try local.load().endpoint.get()
    expectEqual(defaults.baseURL, "http://127.0.0.1:11535/v1")
    expect(defaults.isLoopback)
    try Data(#"{"port":"11536","modelID":"test"}"#.utf8).write(to: local.settingsURL)
    let legacy = try local.load().endpoint.get()
    expectEqual(legacy.baseURL, "http://127.0.0.1:11536/v1")

    var settings = try local.load()
    for ip in ["", "localhost", "0.0.0.0", "::", "0:0:0:0:0:0:0:0", "*", "127.1", "127.0.0.1:80",
               "127.0.0.1\0suffix", "256.0.0.1", "[::1]", "::ffff:127.0.0.1", "fe80::1", "fe80::1%en0",
               "224.0.0.1", "ff02::1", "255.255.255.255"] {
      settings.bindIP = ip
      expect((try? settings.endpoint.get()) == nil, "Accepted invalid IP: \(ip)")
    }
    settings.bindIP = "127.0.0.2"
    let alternateLoopback = try settings.endpoint.get()
    expect(alternateLoopback.isLoopback)
    settings.bindIP = " 0:0:0:0:0:0:0:1 "
    let ipv6 = try settings.endpoint.get()
    expectEqual(ipv6.baseURL, "http://[::1]:11536/v1")
    expect(ipv6.isLoopback)
    settings.port = "0"
    expect((try? settings.endpoint.get()) == nil)
    settings.port = "11536"

    // These documentation addresses only go into a fake shell executable, never a real server.
    settings.bindIP = "192.0.2.7"
    settings.modelPath = root.path
    try local.save(settings)
    let endpoint = try local.load().endpoint.get()
    expect(!endpoint.isLoopback)
    expectEqual(endpoint.baseURL, "http://192.0.2.7:11536/v1")
    expect((try? local.serve(settings: settings)) == nil)

    let store = LocalAIStore(local: local)
    store.runSetup { fakeCommand("exit 0") }
    let ready = await waitUntil { store.runtimeReady }
    expect(ready)
    store.start()
    expect(!store.busy && store.message.contains("Confirm trusted-network access"))
    store.settings.port = "11537"
    store.start(approvedEndpoint: endpoint)
    expect(!store.busy && store.message.contains("endpoint changed"))
    store.settings.port = settings.port
    store.start(approvedEndpoint: endpoint)
    expect(!store.busy && store.activeEndpoint == nil && store.message.contains(endpoint.baseURL))
    expect(store.message.contains("Set up the MLX runtime first"))

    let python = URL(fileURLWithPath: local.python)
    try FileManager.default.createDirectory(at: python.deletingLastPathComponent(), withIntermediateDirectories: true)
    func writeFakeRuntime(_ script: String) throws {
      try Data(("#!/bin/bash\n" + script + "\n").utf8).write(to: python)
      try FileManager.default.setAttributes([.posixPermissions: 0o700], ofItemAtPath: python.path)
    }
    try writeFakeRuntime(#"""
      [[ "$4 $5 $6 $7 $8 ${13}" == "serve --port 11536 --bind-ip 192.0.2.7 --allow-non-loopback" ]] || exit 12
      printf 'OKBRAINCC_LOCAL_AI_READY http://192.0.2.7:11536/v1\n'
      exec /bin/sleep 10
      """#)
    let command = try local.serve(settings: settings, approvedEndpoint: endpoint)
    expect(command.arguments.contains("--allow-non-loopback"))
    store.start(approvedEndpoint: endpoint)
    expectEqual(store.activeEndpoint, endpoint)
    expect(store.message.contains(endpoint.baseURL))
    let serving = await waitUntil(seconds: 3) { store.activity == .serving }
    expect(serving && store.message.contains(endpoint.baseURL))
    store.stop()
    let stopped = await waitUntil { !store.busy }
    expect(stopped && store.activeEndpoint == nil && store.message.contains(endpoint.baseURL))

    try writeFakeRuntime("echo 'Could not bind \(endpoint.baseURL): address not available' >&2; exit 1")
    store.start(approvedEndpoint: endpoint)
    let failed = await waitUntil { !store.busy }
    expect(failed && store.activeEndpoint == nil && store.message.contains(endpoint.baseURL))
    expect(store.logs.contains("address not available"))

    try writeFakeRuntime("echo 'OKBRAINCC_LOCAL_AI_READY http://127.0.0.1:11536/v1'; exec /bin/sleep 10")
    store.start(approvedEndpoint: endpoint)
    let mismatched = await waitUntil(seconds: 3) { !store.busy }
    expect(mismatched && store.activeEndpoint == nil && store.logs.contains("Unexpected listener endpoint"))

    try Data(#"{"port":"11536","modelID":"test","bindIP":null}"#.utf8).write(to: local.settingsURL)
    expect((try? local.load()) == nil)
    let malformed = LocalAIStore(local: local)
    expect((try? malformed.settings.endpoint.get()) == nil)
  }

  private static func makeTempRoot() throws -> URL {
    let root = FileManager.default.temporaryDirectory.appendingPathComponent("okbraincc-setup-test-\(UUID())")
    try FileManager.default.createDirectory(at: root, withIntermediateDirectories: false)
    return root
  }

  private static func fakeCommand(_ script: String, arguments: [String] = []) -> LocalAI.Command {
    LocalAI.Command(executable: "/bin/bash", arguments: ["-c", script, "fake-setup"] + arguments,
                    environment: ["PATH": "/usr/bin:/bin"])
  }

  private static func waitForFileWithoutUI(_ file: URL) -> Bool {
    let deadline = ContinuousClock.now + .seconds(10)
    while ContinuousClock.now < deadline {
      if FileManager.default.fileExists(atPath: file.path) { return true }
      Thread.sleep(forTimeInterval: 0.02)
    }
    return false
  }

  private static func waitUntil(seconds: Int = 12, _ condition: () -> Bool) async -> Bool {
    let deadline = ContinuousClock.now + .seconds(seconds)
    while ContinuousClock.now < deadline {
      if condition() { return true }
      try? await Task.sleep(for: .milliseconds(20))
    }
    return false
  }
}
