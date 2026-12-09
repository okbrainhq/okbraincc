import AppKit
import Foundation
import UniformTypeIdentifiers

@MainActor
final class ControlCenterAPI {
  static let shared = ControlCenterAPI()
  private static let localAINetworkWarning =
    "Anyone who can reach this address can use the API. There is no authentication or HTTPS; prompts and responses are sent in cleartext. Use only on a trusted network. Do not expose it to the internet."

  private var portProvider: () -> UInt16 = { 0 }
  private var csrfTokenProvider: () -> String = { "" }

  private var okrunLaunchStatus: String = "idle"
  private var okrunLaunchMessage: String?

  private init() {}

  func configure(portProvider: @escaping () -> UInt16, csrfTokenProvider: @escaping () -> String) {
    self.portProvider = portProvider
    self.csrfTokenProvider = csrfTokenProvider
  }

  nonisolated func handle(_ request: HTTPRequest) async -> HTTPResponse {
    if request.method == "GET" || request.method == "HEAD" {
      if !request.path.hasPrefix("/api/") {
        let token = await MainActor.run { self.csrfTokenProvider() }
        if let asset = WebUIAssets.serve(path: request.path, csrfToken: token) {
          return asset
        }
        return .error("Not found.", status: 404)
      }
    }

    return await handleAPI(request)
  }

  func handleAPI(_ request: HTTPRequest) async -> HTTPResponse {
    let path = request.path
    let method = request.method

    // Health & Full State
    if method == "GET" && path == "/api/health" {
      let port = portProvider()
      return .json([
        "ok": true,
        "app": AppEnvironment.current.isDevelopment ? "OkBrainCC Dev" : "OkBrainCC",
        "env": AppEnvironment.current.rawValue,
        "envDisplay": AppEnvironment.current.displayName,
        "port": Int(port),
        "url": port > 0 ? "http://127.0.0.1:\(port)/" : "",
        "isShuttingDown": AppState.shared.isShuttingDown,
        "mockMode": isMockMode
      ])
    }

    if method == "GET" && path == "/api/state" {
      return .json(buildStateSnapshot(query: request.query))
    }

    // Start OKRun
    if method == "POST" && path == "/api/okrun/settings" {
      guard let json = parseJSONObject(request.body) else { return .error("Invalid JSON body.") }
      let defaults = AppEnvironment.userDefaults
      if let reset = json["resetDefault"] as? Bool, reset {
        defaults.set(OKRunLauncher.defaultAppURL.path, forKey: OKRunLauncher.appPathKey)
        okrunLaunchStatus = "idle"
        okrunLaunchMessage = nil
      }
      if let appPath = json["appPath"] as? String {
        let trimmed = appPath.trimmingCharacters(in: .whitespacesAndNewlines)
        if !trimmed.isEmpty {
          defaults.set(trimmed, forKey: OKRunLauncher.appPathKey)
          okrunLaunchStatus = "idle"
          okrunLaunchMessage = nil
        }
      }
      if let autorun = json["autorunEnabled"] as? Bool {
        defaults.set(autorun, forKey: OKRunLauncher.autorunEnabledKey)
      }
      return .json(["ok": true, "okrun": buildOKRunState()])
    }

    if method == "POST" && path == "/api/okrun/start" {
      let url = OKRunLauncher.configuredAppURL()
      okrunLaunchStatus = "launching"
      okrunLaunchMessage = nil

      let result: Result<Void, OKRunLaunchError> = await withCheckedContinuation { continuation in
        OKRunLauncher.launch(at: url) { launchResult in
          continuation.resume(returning: launchResult)
        }
      }

      switch result {
      case .success:
        okrunLaunchStatus = "launched"
        okrunLaunchMessage = "Started"
        return .json(["ok": true, "okrun": buildOKRunState()])
      case .failure(let error):
        okrunLaunchStatus = "failed"
        okrunLaunchMessage = error.localizedDescription
        return .json([
          "ok": false,
          "error": error.localizedDescription,
          "okrun": buildOKRunState()
        ], status: 400)
      }
    }

    // OKProxy Client
    if method == "POST" && path == "/api/okproxy/settings" {
      guard let json = parseJSONObject(request.body) else { return .error("Invalid JSON body.") }
      applyOKProxySettings(json)
      return .json(["ok": true, "okproxy": buildOKProxyState()])
    }

    if method == "POST" && path == "/api/okproxy/enabled" {
      guard let json = parseJSONObject(request.body),
            let enabled = json["enabled"] as? Bool else {
        return .error("Expected { enabled: boolean }.")
      }
      if enabled, let settingsObj = json["settings"] as? [String: Any] {
        applyOKProxySettings(settingsObj)
      }
      OKProxyClientStore.shared.setEnabled(enabled)
      return .json(["ok": true, "okproxy": buildOKProxyState()])
    }

    if method == "POST" && path == "/api/okproxy/start" {
      if let json = parseJSONObject(request.body),
         let settingsObj = json["settings"] as? [String: Any] {
        applyOKProxySettings(settingsObj)
      }
      OKProxyClientStore.shared.startClient()
      return .json(["ok": true, "okproxy": buildOKProxyState()])
    }

    if method == "POST" && path == "/api/okproxy/stop" {
      OKProxyClientStore.shared.stopClient()
      return .json(["ok": true, "okproxy": buildOKProxyState()])
    }

    if method == "POST" && path == "/api/okproxy/install-node" {
      OKProxyClientStore.shared.installNodeJS()
      return .json(["ok": true, "okproxy": buildOKProxyState()])
    }

    if method == "POST" && path == "/api/okproxy/update-node" {
      OKProxyClientStore.shared.updateNodeJS()
      return .json(["ok": true, "okproxy": buildOKProxyState()])
    }

    if method == "POST" && path == "/api/okproxy/setup" {
      OKProxyClientStore.shared.downloadAndSetup()
      return .json(["ok": true, "okproxy": buildOKProxyState()])
    }

    if method == "POST" && path == "/api/okproxy/update" {
      OKProxyClientStore.shared.updateOKProxy()
      return .json(["ok": true, "okproxy": buildOKProxyState()])
    }

    if method == "POST" && path == "/api/okproxy/refresh" {
      OKProxyClientStore.shared.refreshNodeStatus()
      OKProxyClientStore.shared.refreshInstallationStatus()
      OKProxyClientStore.shared.refreshLogs()
      return .json(["ok": true, "okproxy": buildOKProxyState()])
    }

    // OKRun Local Switch
    if method == "POST" && path == "/api/switch/settings" {
      guard let json = parseJSONObject(request.body) else { return .error("Invalid JSON body.") }
      applySwitchSettings(json)
      return .json(["ok": true, "localSwitch": buildSwitchState()])
    }

    if method == "POST" && path == "/api/switch/enabled" {
      guard let json = parseJSONObject(request.body),
            let enabled = json["enabled"] as? Bool else {
        return .error("Expected { enabled: boolean }.")
      }
      if enabled, let settingsObj = json["settings"] as? [String: Any] {
        applySwitchSettings(settingsObj)
      }
      OKRunLocalSwitchStore.shared.setEnabled(enabled)
      return .json(["ok": true, "localSwitch": buildSwitchState()])
    }

    if method == "POST" && path == "/api/switch/start" {
      if let json = parseJSONObject(request.body),
         let settingsObj = json["settings"] as? [String: Any] {
        applySwitchSettings(settingsObj)
      }
      OKRunLocalSwitchStore.shared.startSwitch()
      return .json(["ok": true, "localSwitch": buildSwitchState()])
    }

    if method == "POST" && path == "/api/switch/stop" {
      OKRunLocalSwitchStore.shared.stopSwitch()
      return .json(["ok": true, "localSwitch": buildSwitchState()])
    }

    if method == "POST" && path == "/api/switch/install-node" {
      OKRunLocalSwitchStore.shared.installNodeJS()
      return .json(["ok": true, "localSwitch": buildSwitchState()])
    }

    if method == "POST" && path == "/api/switch/update-node" {
      OKRunLocalSwitchStore.shared.updateNodeJS()
      return .json(["ok": true, "localSwitch": buildSwitchState()])
    }

    if method == "POST" && path == "/api/switch/setup" {
      OKRunLocalSwitchStore.shared.downloadAndSetup()
      return .json(["ok": true, "localSwitch": buildSwitchState()])
    }

    if method == "POST" && path == "/api/switch/update" {
      OKRunLocalSwitchStore.shared.updateOKRunSwitch()
      return .json(["ok": true, "localSwitch": buildSwitchState()])
    }

    if method == "POST" && path == "/api/switch/refresh" {
      OKRunLocalSwitchStore.shared.refreshNodeStatus()
      OKRunLocalSwitchStore.shared.refreshInstallationStatus()
      OKRunLocalSwitchStore.shared.refreshLogs()
      return .json(["ok": true, "localSwitch": buildSwitchState()])
    }

    // Backups (/api/backups/<systemId>/<action>)
    if path.hasPrefix("/api/backups/") {
      let segments = path.dropFirst("/api/backups/".count).split(separator: "/").map(String.init)
      guard segments.count == 2, let systemID = BackupSystemID(rawValue: segments[0]) else {
        return .error("Unknown backup system or endpoint.", status: 404)
      }
      let action = segments[1]
      let store = BackupAgentStore.shared

      if method == "GET" && action == "item" {
        let itemId = request.query["itemId"] ?? ""
        let date = request.query["date"] ?? ""
        if itemId.hasPrefix("snapshot-") {
          let snapDate = String(itemId.dropFirst("snapshot-".count))
          store.loadBackupDetails(systemID: systemID, backupID: snapDate)
          // Wait briefly if filesystem load is asynchronous and not yet cached
          for _ in 0..<15 {
            if store.runLogs[systemID]?[snapDate] != nil { break }
            try? await Task.sleep(nanoseconds: 25_000_000)
          }
          let components = store.components(forBackupDate: snapDate, systemID: systemID).map(encodeBackupComponent)
          let log = store.logText(forBackupDate: snapDate, systemID: systemID)
          return .json(["itemId": itemId, "date": snapDate, "components": components, "log": log])
        } else if itemId.hasPrefix("run-"), let uuid = UUID(uuidString: String(itemId.dropFirst("run-".count))) {
          let components: [[String: Any]]
          if !date.isEmpty {
            store.loadBackupDetails(systemID: systemID, backupID: date)
            components = store.components(forBackupDate: date, systemID: systemID).map(encodeBackupComponent)
          } else {
            components = []
          }
          let log = store.logText(for: uuid, systemID: systemID)
          return .json(["itemId": itemId, "date": date, "components": components, "log": log])
        }
        return .error("Invalid backup item identifier.", status: 400)
      }

      if method == "POST" && action == "refresh" {
        store.loadBackupData(systemID: systemID, force: true)
        return .json(["ok": true, "backup": buildBackupSystemState(systemID: systemID)])
      }

      if method == "POST" && action == "run" {
        let runID = store.runBackup(systemID: systemID)
        return .json([
          "ok": true,
          "runId": jsonNull(runID?.uuidString),
          "itemId": jsonNull(runID.map { "run-\($0.uuidString)" }),
          "backup": buildBackupSystemState(systemID: systemID)
        ])
      }

      if method == "POST" && action == "stop" {
        store.stopRun(systemID: systemID)
        return .json(["ok": true, "backup": buildBackupSystemState(systemID: systemID)])
      }

      if method == "POST" && action == "restore" {
        guard let json = parseJSONObject(request.body),
              let date = json["date"] as? String, !date.isEmpty,
              let optionId = json["optionId"] as? String,
              let confirmed = json["confirmed"] as? Bool, confirmed else {
          return .error("Restore requires date, optionId, and confirmed: true.")
        }
        let definition = BackupSystemDefinition.definition(for: systemID)
        guard let option = definition.restoreOptions.first(where: { $0.id == optionId }) else {
          return .error("Unknown restore option: \(optionId).")
        }
        let runID = store.runRestore(systemID: systemID, date: date, option: option)
        return .json([
          "ok": true,
          "runId": jsonNull(runID?.uuidString),
          "itemId": jsonNull(runID.map { "run-\($0.uuidString)" }),
          "backup": buildBackupSystemState(systemID: systemID)
        ])
      }

      if method == "POST" && action == "settings" {
        guard let json = parseJSONObject(request.body) else { return .error("Invalid JSON body.") }
        if let remoteHost = json["remoteHost"] as? String {
          let trimmed = remoteHost.trimmingCharacters(in: .whitespacesAndNewlines)
          if trimmed.isEmpty {
            return .error("SSH host cannot be empty.")
          }
          store.updateRemoteHost(systemID: systemID, host: trimmed)
        }
        let isEnabled = json["isEnabled"] as? Bool
        let intervalMinutes = json["intervalMinutes"] as? Int
        let retentionCount = json["retentionCount"] as? Int
        if isEnabled != nil || intervalMinutes != nil || retentionCount != nil {
          store.updateSchedule(
            systemID: systemID,
            isEnabled: isEnabled,
            intervalMinutes: intervalMinutes,
            retentionCount: retentionCount
          )
        }
        return .json(["ok": true, "backup": buildBackupSystemState(systemID: systemID)])
      }

      return .error("Method not allowed.", status: 405)
    }

    // DB Maintenance
    if method == "GET" && path.hasPrefix("/api/db-maintenance/runs/") {
      let rawId = String(path.dropFirst("/api/db-maintenance/runs/".count))
      guard let uuid = UUID(uuidString: rawId),
            let run = DBMaintenanceStore.shared.runs.first(where: { $0.id == uuid }) else {
        return .error("Maintenance run not found.", status: 404)
      }
      return .json(encodeDBRun(run, includeLog: true))
    }

    if method == "POST" && path == "/api/db-maintenance/refresh" {
      DBMaintenanceStore.shared.refreshRuns()
      return .json(["ok": true, "dbMaintenance": buildDBMaintenanceState(selectedRunID: nil)])
    }

    if method == "POST" && path == "/api/db-maintenance/cleanup" {
      let runID = DBMaintenanceStore.shared.runCleanup()
      return .json([
        "ok": true,
        "runId": jsonNull(runID?.uuidString),
        "dbMaintenance": buildDBMaintenanceState(selectedRunID: runID)
      ])
    }

    if method == "POST" && path == "/api/db-maintenance/vacuum" {
      guard let json = parseJSONObject(request.body),
            let confirmed = json["confirmed"] as? Bool, confirmed else {
        return .error("Vacuum requires explicit confirmation ({ confirmed: true }).", status: 400)
      }
      let runID = DBMaintenanceStore.shared.runVacuum(confirmed: true)
      return .json([
        "ok": true,
        "runId": jsonNull(runID?.uuidString),
        "dbMaintenance": buildDBMaintenanceState(selectedRunID: runID)
      ])
    }

    if method == "POST" && path == "/api/db-maintenance/stop" {
      DBMaintenanceStore.shared.stopRun()
      return .json(["ok": true, "dbMaintenance": buildDBMaintenanceState(selectedRunID: DBMaintenanceStore.shared.activeRunID)])
    }

    if method == "POST" && path == "/api/db-maintenance/settings" {
      guard let json = parseJSONObject(request.body) else { return .error("Invalid JSON body.") }
      let store = DBMaintenanceStore.shared
      let host = (json["remoteHost"] as? String) ?? store.remoteHost
      let enabled = (json["isEnabled"] as? Bool) ?? store.schedule.isEnabled
      let retentionDays = (json["retentionDays"] as? Int) ?? store.schedule.retentionDays
      var safety = store.safety
      if let database = json["database"] as? String { safety.database = database }
      if let uploads = json["uploadsDirectory"] as? String { safety.uploadsDirectory = uploads }
      if let writers = json["writerServices"] as? String { safety.writerServices = writers }

      if let error = store.updateConfiguration(host: host, safety: safety) {
        return .error(error, status: 400)
      }
      store.updateSchedule(isEnabled: enabled, retentionDays: retentionDays)
      return .json(["ok": true, "dbMaintenance": buildDBMaintenanceState(selectedRunID: nil)])
    }

    // Local AI
    if method == "POST" && path == "/api/local-ai/check" {
      LocalAIStore.shared.check()
      return .json(["ok": true, "localAI": buildLocalAIState()])
    }

    if method == "POST" && path == "/api/local-ai/setup" {
      LocalAIStore.shared.setup()
      return .json(["ok": true, "localAI": buildLocalAIState()])
    }

    if method == "POST" && path == "/api/local-ai/cancel-setup" {
      LocalAIStore.shared.cancelSetup()
      return .json(["ok": true, "localAI": buildLocalAIState()])
    }

    if method == "POST" && path == "/api/local-ai/download" {
      LocalAIStore.shared.download()
      return .json(["ok": true, "localAI": buildLocalAIState()])
    }

    if method == "POST" && path == "/api/local-ai/select-model" {
      guard let json = parseJSONObject(request.body),
            let path = json["path"] as? String,
            !path.trimmingCharacters(in: .whitespacesAndNewlines).isEmpty else {
        return .error("Expected { path: string }.")
      }
      let store = LocalAIStore.shared
      guard !store.busy else { return .error("Cannot select model while Local AI is busy.", status: 409) }
      let expanded = (path.trimmingCharacters(in: .whitespacesAndNewlines) as NSString).expandingTildeInPath
      store.setModel(URL(fileURLWithPath: expanded, isDirectory: true))
      return .json(["ok": true, "localAI": buildLocalAIState()])
    }

    if method == "POST" && path == "/api/local-ai/settings" {
      guard let json = parseJSONObject(request.body) else { return .error("Invalid JSON body.") }
      let store = LocalAIStore.shared
      guard !store.busy else { return .error("Cannot change settings while Local AI is busy.", status: 409) }
      if let bindIP = json["bindIP"] as? String { store.settings.bindIP = bindIP }
      if let port = json["port"] as? String { store.settings.port = port }
      if let modelID = json["modelID"] as? String { store.settings.modelID = modelID }
      if let modelPath = json["modelPath"] as? String {
        let trimmed = modelPath.trimmingCharacters(in: .whitespacesAndNewlines)
        if trimmed.isEmpty {
          store.settings.modelPath = nil
        } else {
          store.settings.modelPath = (trimmed as NSString).expandingTildeInPath
        }
      }
      let saved = store.save()
      return .json(["ok": saved, "localAI": buildLocalAIState()], status: saved ? 200 : 500)
    }

    if method == "POST" && path == "/api/local-ai/start" {
      let store = LocalAIStore.shared
      if let json = parseJSONObject(request.body) {
        if !store.busy {
          if let bindIP = json["bindIP"] as? String { store.settings.bindIP = bindIP }
          if let port = json["port"] as? String { store.settings.port = port }
          if let modelID = json["modelID"] as? String { store.settings.modelID = modelID }
        }
        switch store.settings.endpoint {
        case .failure(let err):
          return .error(err.localizedDescription, status: 400)
        case .success(let endpoint):
          let confirmed = (json["confirmNonLoopback"] as? Bool) == true
          let expectedBaseURL = json["expectedBaseURL"] as? String
          if !endpoint.isLoopback {
            if !confirmed || (expectedBaseURL != nil && expectedBaseURL != endpoint.baseURL) {
              return .json([
                "ok": false,
                "requiresConfirmation": true,
                "baseURL": endpoint.baseURL,
                "warning": Self.localAINetworkWarning,
                "localAI": buildLocalAIState()
              ], status: 409)
            }
            store.start(approvedEndpoint: endpoint)
          } else {
            store.start()
          }
          return .json(["ok": true, "localAI": buildLocalAIState()])
        }
      } else {
        switch store.settings.endpoint {
        case .failure(let err):
          return .error(err.localizedDescription, status: 400)
        case .success(let endpoint):
          if !endpoint.isLoopback {
            return .json([
              "ok": false,
              "requiresConfirmation": true,
              "baseURL": endpoint.baseURL,
              "warning": Self.localAINetworkWarning,
              "localAI": buildLocalAIState()
            ], status: 409)
          }
          store.start()
          return .json(["ok": true, "localAI": buildLocalAIState()])
        }
      }
    }

    if method == "POST" && path == "/api/local-ai/stop" {
      LocalAIStore.shared.stop()
      return .json(["ok": true, "localAI": buildLocalAIState()])
    }

    // Native macOS Helpers (strictly allowlisted)
    if method == "POST" && path == "/api/system/pick-path" {
      guard let json = parseJSONObject(request.body),
            let kind = json["kind"] as? String else {
        return .error("Expected { kind: 'okrun-app' | 'file' | 'directory' }.")
      }
      let currentPath = json["currentPath"] as? String
      return handlePickPath(kind: kind, currentPath: currentPath)
    }

    if method == "POST" && path == "/api/system/open-dir" {
      guard let json = parseJSONObject(request.body),
            let target = json["target"] as? String else {
        return .error("Expected { target: string }.")
      }
      switch target {
      case "okproxy-install":
        OKProxyClientStore.shared.openInstallDirectory()
      case "okproxy-logs":
        OKProxyClientStore.shared.openLogDirectory()
      case "switch-install":
        OKRunLocalSwitchStore.shared.openInstallDirectory()
      case "switch-logs":
        OKRunLocalSwitchStore.shared.openLogDirectory()
      case "backup-prodbox":
        BackupAgentStore.shared.openBackupDirectory(for: .prodbox)
      case "backup-sandbox":
        BackupAgentStore.shared.openBackupDirectory(for: .prodboxSandbox)
      default:
        return .error("Unknown directory target: \(target).", status: 400)
      }
      return .json(["ok": true])
    }

    return .error("API route not found.", status: 404)
  }

  // MARK: - State Builders

  func buildStateSnapshot(query: [String: String]) -> [String: Any] {
    let port = portProvider()
    let selectedDBRunID = query["dbRunId"].flatMap(UUID.init(uuidString:))

    if let backupSystemRaw = query["backupSystem"], let systemID = BackupSystemID(rawValue: backupSystemRaw) {
      if BackupAgentStore.shared.status(for: systemID) == nil &&
          !BackupAgentStore.shared.loadingSystemIDs.contains(systemID) {
        BackupAgentStore.shared.loadBackupData(systemID: systemID)
      }
    }

    return [
      "app": [
        "name": AppEnvironment.current.isDevelopment ? "OkBrainCC Dev" : "OkBrainCC",
        "env": AppEnvironment.current.rawValue,
        "envDisplay": AppEnvironment.current.displayName,
        "port": Int(port),
        "url": port > 0 ? "http://127.0.0.1:\(port)/" : "",
        "address": port > 0 ? "127.0.0.1:\(port)" : "",
        "isShuttingDown": AppState.shared.isShuttingDown,
        "shutdownMessage": AppState.shared.shutdownMessage,
        "mockMode": isMockMode
      ],
      "okrun": buildOKRunState(),
      "okproxy": buildOKProxyState(),
      "localSwitch": buildSwitchState(),
      "backups": [
        "prodbox": buildBackupSystemState(systemID: .prodbox),
        "prodboxSandbox": buildBackupSystemState(systemID: .prodboxSandbox)
      ],
      "dbMaintenance": buildDBMaintenanceState(selectedRunID: selectedDBRunID),
      "localAI": buildLocalAIState()
    ]
  }

  private var isMockMode: Bool {
    ProcessInfo.processInfo.arguments.contains("--mock-backups") ||
      ProcessInfo.processInfo.environment["OKBRAINCC_BACKUP_MOCK"] == "1"
  }

  private func buildOKRunState() -> [String: Any] {
    let url = OKRunLauncher.configuredAppURL()
    return [
      "appPath": url.path,
      "defaultAppPath": OKRunLauncher.defaultAppURL.path,
      "autorunEnabled": OKRunLauncher.isAutorunEnabled(),
      "appExists": OKRunLauncher.appExists(at: url),
      "launchStatus": okrunLaunchStatus,
      "launchMessage": jsonNull(okrunLaunchMessage)
    ]
  }

  private func buildOKProxyState() -> [String: Any] {
    let store = OKProxyClientStore.shared
    let (statusKind, statusTitle, statusDetail) = describeProxyStatus(store.status)
    return [
      "isEnabled": store.isEnabled,
      "isInstalled": store.isInstalled,
      "isBusy": store.isBusy,
      "isRunning": store.isClientRunning,
      "canConfigure": store.canConfigure,
      "canRun": store.canRun,
      "status": [
        "kind": statusKind,
        "title": statusTitle,
        "detail": jsonNull(statusDetail)
      ],
      "nodeStatus": [
        "state": String(describing: store.nodeStatus.state),
        "isUsable": store.nodeStatus.isUsable,
        "title": store.nodeStatus.title,
        "version": jsonNull(store.nodeStatus.version),
        "path": jsonNull(store.nodeStatus.path),
        "message": store.nodeStatus.message
      ],
      "settings": [
        "serverHost": store.settings.serverHost,
        "targetHost": store.settings.targetHost,
        "multipathEnabled": store.settings.multipathEnabled,
        "clientCertPath": store.settings.clientCertPath,
        "clientKeyPath": store.settings.clientKeyPath,
        "caCertPath": store.settings.caCertPath,
        "hasRequiredRuntimeFields": store.settings.hasRequiredRuntimeFields,
        "missingRequiredFieldNames": store.settings.missingRequiredFieldNames
      ],
      "paths": [
        "repoURL": OKProxySettings.repoURL,
        "installPath": OKProxySettings.installURL.path,
        "logPath": store.logURL.path
      ],
      "latestLogLines": store.latestLogLines,
      "lastOperationOutput": store.lastOperationOutput
    ]
  }

  private func buildSwitchState() -> [String: Any] {
    let store = OKRunLocalSwitchStore.shared
    let (statusKind, statusTitle, statusDetail) = describeProxyStatus(store.status)
    return [
      "isEnabled": store.isEnabled,
      "isInstalled": store.isInstalled,
      "isBusy": store.isBusy,
      "isRunning": store.isSwitchRunning,
      "canConfigure": store.canConfigure,
      "canRun": store.canRun,
      "status": [
        "kind": statusKind,
        "title": statusTitle,
        "detail": jsonNull(statusDetail)
      ],
      "nodeStatus": [
        "state": String(describing: store.nodeStatus.state),
        "isUsable": store.nodeStatus.isUsable,
        "title": store.nodeStatus.title,
        "version": jsonNull(store.nodeStatus.version),
        "path": jsonNull(store.nodeStatus.path),
        "message": store.nodeStatus.message
      ],
      "settings": [
        "host": store.settings.host,
        "port": store.settings.port,
        "statusPort": store.settings.statusPort,
        "hasRequiredRuntimeFields": store.settings.hasRequiredRuntimeFields,
        "missingRequiredFieldNames": store.settings.missingRequiredFieldNames
      ],
      "paths": [
        "repoURL": OKRunLocalSwitchSettings.repoURL,
        "sourceURL": OKRunLocalSwitchSettings.sourceURL,
        "installPath": OKRunLocalSwitchSettings.installURL.path,
        "logPath": store.logURL.path
      ],
      "latestLogLines": store.latestLogLines,
      "lastOperationOutput": store.lastOperationOutput
    ]
  }

  private func buildBackupSystemState(systemID: BackupSystemID) -> [String: Any] {
    let store = BackupAgentStore.shared
    let definition = BackupSystemDefinition.definition(for: systemID)
    let schedule = store.schedule(for: systemID)
    let status = store.status(for: systemID)
    let activeRunID = store.activeRunID(for: systemID)

    let snapshotIDs = Set(store.availableRestoreDates(for: systemID))
    let runs = store.runs(for: systemID)
    let runBackupIDs = Set(
      runs
        .filter { $0.operation == .backup }
        .map { Self.runIDFormatter.string(from: $0.startedAt) }
    )

    struct ActivityEntry {
      let id: String
      let title: String
      let subtitle: String
      let date: String?
      let runID: UUID?
      let operation: BackupOperation
      let status: BackupRunStatus
      let canRestore: Bool
      let sortDate: Date
      let isActive: Bool
    }

    let runEntries: [ActivityEntry] = runs.map { run in
      let backupID = run.operation == .backup ? Self.runIDFormatter.string(from: run.startedAt) : nil
      let title: String
      switch run.operation {
      case .backup:
        title = backupID ?? run.detail
      case .restore:
        let prefix = "\(definition.title) restore: "
        if run.detail.hasPrefix(prefix) {
          title = "Restore \(run.detail.dropFirst(prefix.count))"
        } else {
          title = run.detail
        }
      }
      return ActivityEntry(
        id: "run-\(run.id.uuidString)",
        title: title,
        subtitle: "\(run.operation.title) · \(run.status.title) · \(Self.shortTimeFormatter.string(from: run.startedAt))",
        date: backupID,
        runID: run.id,
        operation: run.operation,
        status: run.status,
        canRestore: run.operation == .backup && backupID.map { snapshotIDs.contains($0) } == true && run.status != .running,
        sortDate: run.startedAt,
        isActive: run.id == activeRunID
      )
    }

    let snapshotEntries: [ActivityEntry] = snapshotIDs
      .filter { !runBackupIDs.contains($0) }
      .sorted(by: >)
      .map { backupID in
        ActivityEntry(
          id: "snapshot-\(backupID)",
          title: backupID,
          subtitle: "Snapshot",
          date: backupID,
          runID: nil,
          operation: .backup,
          status: .success,
          canRestore: true,
          sortDate: Self.runIDFormatter.date(from: String(backupID.prefix(15))) ?? .distantPast,
          isActive: false
        )
      }

    let sortedItems = (runEntries + snapshotEntries).sorted { lhs, rhs in
      if (lhs.status == .running) != (rhs.status == .running) {
        return lhs.status == .running
      }
      if lhs.sortDate != rhs.sortDate {
        return lhs.sortDate > rhs.sortDate
      }
      return lhs.title > rhs.title
    }

    let encodedItems: [[String: Any]] = sortedItems.map { item in
      [
        "id": item.id,
        "title": item.title,
        "subtitle": item.subtitle,
        "date": jsonNull(item.date),
        "runId": jsonNull(item.runID?.uuidString),
        "operation": item.operation.rawValue,
        "status": item.status.rawValue,
        "statusTitle": item.status.title,
        "canRestore": item.canRestore,
        "isActive": item.isActive
      ]
    }

    var statusDict: [String: Any] = [
      "loaded": status != nil,
      "requiredComponentsAreCurrent": status?.requiredComponentsAreCurrent ?? false,
      "backupDirectoryExists": status?.backupDirectoryExists ?? false,
      "latestCompletionDate": jsonNull(status?.latestCompletionDate.map { Self.isoFormatter.string(from: $0) }),
      "recentErrors": status?.recentErrors ?? []
    ]
    if let status {
      statusDict["components"] = status.components.map(encodeBackupComponent)
    } else {
      statusDict["components"] = []
    }

    return [
      "id": systemID.rawValue,
      "title": definition.title,
      "subtitle": definition.subtitle,
      "remoteHost": store.remoteHost(for: systemID),
      "defaultRemoteHost": definition.remoteHost,
      "backupDirectoryPath": definition.backupDirectoryURL.path,
      "backupScriptName": definition.backupScriptName,
      "restoreScriptName": definition.restoreScriptName,
      "originalSchedule": definition.scheduleLabel,
      "originalCron": "\(definition.scheduleMinute) \(definition.scheduleHour) * * *",
      "nextBackupCountdown": store.nextBackupCountdownLabel(for: systemID),
      "isRunning": activeRunID != nil,
      "activeRunId": jsonNull(activeRunID?.uuidString),
      "isLoading": store.loadingSystemIDs.contains(systemID),
      "status": statusDict,
      "schedule": [
        "isEnabled": schedule.isEnabled,
        "intervalMinutes": schedule.intervalMinutes,
        "intervalHoursComponent": schedule.intervalHoursComponent,
        "intervalMinuteComponent": schedule.intervalMinuteComponent,
        "intervalLabel": schedule.intervalLabel,
        "retentionCount": schedule.retentionCount
      ],
      "restoreOptions": definition.restoreOptions.map { option in
        [
          "id": option.id,
          "title": option.title
        ]
      },
      "items": encodedItems
    ]
  }

  private func encodeBackupComponent(_ c: BackupComponentStatus) -> [String: Any] {
    [
      "id": c.id,
      "title": c.title,
      "isRequired": c.isRequired,
      "latestDate": jsonNull(c.latestDate),
      "snapshotCount": c.snapshotCount,
      "size": c.size,
      "isCurrentToday": c.isCurrentToday,
      "path": c.path
    ]
  }

  private func buildDBMaintenanceState(selectedRunID: UUID?) -> [String: Any] {
    let store = DBMaintenanceStore.shared
    let activeRun = store.runs.first { $0.id == store.activeRunID }
    let detailRunID = selectedRunID ?? store.activeRunID ?? store.runs.first?.id

    return [
      "remoteHost": store.remoteHost,
      "nextRunCountdown": store.nextRunCountdownLabel,
      "isRunning": store.activeRunID != nil,
      "isStopping": store.isStopping,
      "activeRunId": jsonNull(store.activeRunID?.uuidString),
      "activeRunType": jsonNull(activeRun?.runType.rawValue),
      "persistenceError": jsonNull(store.persistenceError),
      "schedule": [
        "isEnabled": store.schedule.isEnabled,
        "intervalMinutes": store.schedule.intervalMinutes,
        "retentionDays": store.schedule.retentionDays
      ],
      "safety": [
        "database": store.safety.database,
        "uploadsDirectory": store.safety.uploadsDirectory,
        "writerServices": store.safety.writerServices,
        "deleteImages": store.safety.deleteImages
      ],
      "runs": store.runs.map { run in
        encodeDBRun(run, includeLog: run.id == detailRunID || run.isRunning)
      }
    ]
  }

  private func encodeDBRun(_ run: DBMaintenanceRun, includeLog: Bool) -> [String: Any] {
    var dict: [String: Any] = [
      "id": run.id.uuidString,
      "runType": run.runType.rawValue,
      "runTypeTitle": run.runType.title,
      "trigger": run.trigger.rawValue,
      "triggerTitle": run.trigger == .automatic ? "Automatic" : "Manual",
      "startedAt": Self.isoFormatter.string(from: run.startedAt),
      "startedAtDisplay": Self.shortDateTimeFormatter.string(from: run.startedAt),
      "finishedAt": jsonNull(run.finishedAt.map { Self.isoFormatter.string(from: $0) }),
      "durationSeconds": max(0, Int((run.finishedAt ?? Date()).timeIntervalSince(run.startedAt))),
      "status": run.status.rawValue,
      "statusTitle": run.status.title,
      "isRunning": run.isRunning,
      "exitCode": jsonNull(run.exitCode.map { Int($0) }),
      "detail": run.detail
    ]
    if let config = run.configuration {
      dict["configuration"] = [
        "remoteHost": config.remoteHost,
        "retentionDays": config.retentionDays
      ]
    } else {
      dict["configuration"] = NSNull()
    }
    if let report = run.report {
      var reportDict: [String: Any] = [
        "outcome": report.outcome,
        "history": report.history,
        "restorationFailed": report.restorationFailed,
        "partial": report.partial,
        "error": jsonNull(report.error),
        "databaseCheck": jsonNull(report.databaseCheck),
        "compaction": jsonNull(report.compaction)
      ]
      if let counts = report.historyCounts {
        reportDict["historyDeletedTotal"] = counts.values.reduce(0) { $0 + $1.deleted }
      }
      if let images = report.images {
        reportDict["images"] = [
          "examined": images.examined,
          "deleted": images.deleted,
          "deletedBytes": images.deletedBytes,
          "deletedBytesFormatted": ByteCountFormatter.string(fromByteCount: images.deletedBytes, countStyle: .file),
          "protectedCount": images.reasons.values.reduce(0, +),
          "errors": images.errors,
          "sweepComplete": images.sweepComplete,
          "needsAnotherPass": images.errors > 0 || !images.sweepComplete || images.unconfirmedBatch == true
        ]
      }
      dict["report"] = reportDict
    } else {
      dict["report"] = NSNull()
    }
    if includeLog {
      dict["log"] = run.log
    }
    return dict
  }

  private func buildLocalAIState() -> [String: Any] {
    let store = LocalAIStore.shared
    let activityName: String?
    switch store.activity {
    case .checking: activityName = "checking"
    case .setup: activityName = "setup"
    case .download: activityName = "download"
    case .starting: activityName = "starting"
    case .serving: activityName = "serving"
    case .stopping: activityName = "stopping"
    case nil: activityName = nil
    }

    let endpointInfo: [String: Any]
    let endpointError: String?
    if let active = store.activeEndpoint {
      endpointInfo = [
        "ip": active.ip,
        "port": active.port,
        "authority": active.authority,
        "baseURL": active.baseURL,
        "isLoopback": active.isLoopback
      ]
      endpointError = nil
    } else {
      switch store.settings.endpoint {
      case .success(let ep):
        endpointInfo = [
          "ip": ep.ip,
          "port": ep.port,
          "authority": ep.authority,
          "baseURL": ep.baseURL,
          "isLoopback": ep.isLoopback
        ]
        endpointError = nil
      case .failure(let err):
        endpointInfo = [:]
        endpointError = err.localizedDescription
      }
    }

    let needsConfiguration = !store.runtimeReady || store.settings.modelPath == nil
    let statusTitle: String
    let statusTone: String
    switch store.activity {
    case .serving: statusTitle = "Running"; statusTone = "green"
    case .starting: statusTitle = "Starting"; statusTone = "blue"
    case .stopping: statusTitle = "Stopping"; statusTone = "blue"
    case .checking: statusTitle = "Checking Runtime"; statusTone = "blue"
    case .setup: statusTitle = "Setting Up Runtime"; statusTone = "blue"
    case .download: statusTitle = "Downloading Model"; statusTone = "blue"
    case nil:
      if store.serverFailed { statusTitle = "Server Failed"; statusTone = "red" }
      else if needsConfiguration { statusTitle = "Setup Required"; statusTone = "amber" }
      else { statusTitle = "Stopped"; statusTone = "muted" }
    }

    return [
      "supportsMLX": LocalAI.supportsMLX,
      "modelRepo": LocalAI.modelRepo,
      "activity": jsonNull(activityName),
      "statusTitle": statusTitle,
      "statusTone": statusTone,
      "runtimeReady": store.runtimeReady,
      "needsConfiguration": needsConfiguration,
      "busy": store.busy,
      "canStop": store.canStop,
      "serverFailed": store.serverFailed,
      "setupCancelling": store.setupCancelling,
      "message": store.activity == .serving ? "Accepting API requests." : store.message,
      "endpoint": endpointInfo.isEmpty ? NSNull() : endpointInfo,
      "endpointError": jsonNull(endpointError),
      "isActive": store.activeEndpoint != nil,
      "networkWarning": Self.localAINetworkWarning,
      "settings": [
        "bindIP": store.settings.bindIP,
        "port": store.settings.port,
        "modelPath": jsonNull(store.settings.modelPath),
        "modelID": store.settings.modelID
      ],
      "setupFailure": jsonNull(store.setupFailure.map { ["step": $0.step, "reason": $0.reason] }),
      "setupConsole": store.setupConsole.text,
      "serverConsole": store.serverConsole.text,
      "logs": store.logs
    ]
  }

  // MARK: - Helpers

  private func applyOKProxySettings(_ json: [String: Any]) {
    var current = OKProxyClientStore.shared.settings
    if let v = json["serverHost"] as? String { current.serverHost = v }
    if let v = json["targetHost"] as? String { current.targetHost = v }
    if let v = json["multipathEnabled"] as? Bool { current.multipathEnabled = v }
    if let v = json["clientCertPath"] as? String { current.clientCertPath = v }
    if let v = json["clientKeyPath"] as? String { current.clientKeyPath = v }
    if let v = json["caCertPath"] as? String { current.caCertPath = v }
    OKProxyClientStore.shared.updateSettings(current)
  }

  private func applySwitchSettings(_ json: [String: Any]) {
    var current = OKRunLocalSwitchStore.shared.settings
    if let v = json["host"] as? String { current.host = v }
    if let v = json["port"] as? String { current.port = v }
    if let v = json["statusPort"] as? String { current.statusPort = v }
    OKRunLocalSwitchStore.shared.updateSettings(current)
  }

  private func describeProxyStatus(_ status: OKProxyClientStatus) -> (String, String, String?) {
    switch status {
    case .disabled: return ("disabled", status.title, nil)
    case .stopped: return ("stopped", status.title, nil)
    case .starting: return ("starting", status.title, nil)
    case .running: return ("running", status.title, nil)
    case .stopping: return ("stopping", status.title, nil)
    case .busy: return ("busy", status.title, nil)
    case .failed(let detail): return ("failed", status.title, detail)
    }
  }

  private func handlePickPath(kind: String, currentPath: String?) -> HTTPResponse {
    NSApp.activate(ignoringOtherApps: true)
    let panel = NSOpenPanel()
    panel.allowsMultipleSelection = false

    switch kind {
    case "okrun-app":
      panel.canChooseFiles = true
      panel.canChooseDirectories = false
      panel.allowedContentTypes = [.applicationBundle]
      panel.message = "Choose the OkrunVM application."
      panel.prompt = "Choose"
      let startURL = currentPath.flatMap { $0.isEmpty ? nil : URL(fileURLWithPath: $0) } ?? OKRunLauncher.configuredAppURL()
      panel.directoryURL = startURL.deletingLastPathComponent()
    case "file":
      panel.canChooseFiles = true
      panel.canChooseDirectories = false
      panel.prompt = "Choose"
      if let currentPath, !currentPath.isEmpty {
        let url = URL(fileURLWithPath: (currentPath as NSString).expandingTildeInPath)
        panel.directoryURL = url.deletingLastPathComponent()
      }
    case "directory":
      panel.canChooseFiles = false
      panel.canChooseDirectories = true
      panel.prompt = "Select Folder"
      if let currentPath, !currentPath.isEmpty {
        panel.directoryURL = URL(fileURLWithPath: (currentPath as NSString).expandingTildeInPath)
      }
    default:
      return .error("Unknown picker kind: \(kind).")
    }

    if panel.runModal() == .OK, let url = panel.url {
      return .json(["cancelled": false, "path": url.path])
    }
    return .json(["cancelled": true, "path": NSNull()])
  }

  private func jsonNull<T>(_ value: T?) -> Any {
    if let value { return value }
    return NSNull()
  }

  private func parseJSONObject(_ data: Data) -> [String: Any]? {
    guard !data.isEmpty else { return [:] }
    return (try? JSONSerialization.jsonObject(with: data)) as? [String: Any]
  }

  private static let isoFormatter: ISO8601DateFormatter = {
    let f = ISO8601DateFormatter()
    f.formatOptions = [.withInternetDateTime]
    return f
  }()

  private static let runIDFormatter: DateFormatter = {
    let f = DateFormatter()
    f.locale = Locale(identifier: "en_US_POSIX")
    f.dateFormat = "yyyy-MM-dd-HHmm"
    return f
  }()

  private static let shortTimeFormatter: DateFormatter = {
    let f = DateFormatter()
    f.dateStyle = .none
    f.timeStyle = .short
    return f
  }()

  private static let shortDateTimeFormatter: DateFormatter = {
    let f = DateFormatter()
    f.dateStyle = .medium
    f.timeStyle = .short
    return f
  }()
}
