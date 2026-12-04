import Foundation

enum AppSection: String, CaseIterable, Hashable, Identifiable {
  case startOKRun
  case okProxyClient
  case okRunLocalSwitch
  case backupProdbox
  case backupSandbox
  case dbMaintenance
  case localAI

  var id: String {
    rawValue
  }

  var title: String {
    switch self {
    case .startOKRun:
      "Start OKRun"
    case .okProxyClient:
      "OKProxy Client"
    case .okRunLocalSwitch:
      "OKRun Local Switch"
    case .backupProdbox:
      "Backup: Prodbox"
    case .backupSandbox:
      "Backup: Sandbox"
    case .dbMaintenance:
      "DB Maintenance"
    case .localAI:
      "Local AI"
    }
  }

  var systemImage: String {
    switch self {
    case .startOKRun:
      "play.circle"
    case .okProxyClient:
      "network"
    case .okRunLocalSwitch:
      "switch.2"
    case .backupProdbox:
      "externaldrive"
    case .backupSandbox:
      "shippingbox"
    case .dbMaintenance:
      "externaldrive.badge.xmark"
    case .localAI:
      "brain.head.profile"
    }
  }
}
