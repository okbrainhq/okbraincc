import AppKit
import SwiftUI

@MainActor
struct LocalAIView: View {
  @ObservedObject var store: LocalAIStore
  @State private var showNetworkConfirmation = false
  @State private var pendingEndpoint: LocalAIEndpoint?
  @State private var showNetwork: Bool?
  @State private var showRuntime: Bool?
  @State private var showModel: Bool?
  private let checkOnAppear: Bool
  private static let networkWarning = "Anyone who can reach this address can use the API. There is no authentication or HTTPS; prompts and responses are sent in cleartext. Use only on a trusted network. Do not expose it to the internet."
  private static let modelPage = URL(string: "https://huggingface.co/\(LocalAI.modelRepo)")!
  private static let mlxPage = URL(string: "https://github.com/ml-explore/mlx-lm")!

  init() { self.init(store: .shared) }

  init(store: LocalAIStore, checkOnAppear: Bool = true) {
    self.store = store
    self.checkOnAppear = checkOnAppear
  }

  var body: some View {
    ScrollView {
      VStack(alignment: .leading, spacing: 16) {
        serverCard
        if needsConfiguration { configuration }
        ServerConsoleView(output: store.serverConsole, isActive: store.activeEndpoint != nil)
        if !needsConfiguration { configuration }
        if !store.logs.isEmpty {
          DisclosureGroup("Runtime & Download Diagnostics") {
            TailTextScrollView(text: store.logs, emptyText: "")
              .frame(height: 140)
              .background(.quaternary, in: RoundedRectangle(cornerRadius: 6))
              .padding(.top, 6)
          }
        }
      }
      .frame(maxWidth: 720, alignment: .leading)
      .frame(maxWidth: .infinity, alignment: .leading)
      .padding(.trailing, 10)
      .padding(.bottom, 2)
    }
    .onAppear { if checkOnAppear && !store.runtimeReady { store.check() } }
    .onChange(of: store.activity) { _, activity in
      if activity == .setup { showRuntime = true }
    }
    .alert("Start Local AI on a network address?", isPresented: $showNetworkConfirmation, presenting: pendingEndpoint) { endpoint in
      Button("Cancel", role: .cancel) { pendingEndpoint = nil }
      Button("Start on Trusted Network") {
        pendingEndpoint = nil
        store.start(approvedEndpoint: endpoint)
      }
    } message: { endpoint in
      Text("\(endpoint.baseURL)\n\n\(Self.networkWarning)")
    }
  }

  private var needsConfiguration: Bool { !store.runtimeReady || store.settings.modelPath == nil }
  private var endpoint: LocalAIEndpoint? { store.activeEndpoint ?? (try? store.settings.endpoint.get()) }

  private var serverCard: some View {
    GroupBox {
      VStack(alignment: .leading, spacing: 12) {
        ViewThatFits(in: .horizontal) {
          HStack(alignment: .top, spacing: 16) {
            serverStatus
            Spacer(minLength: 12)
            serverAction
          }
          VStack(alignment: .leading, spacing: 8) {
            serverStatus
            serverAction
          }
        }
        Divider()
        if let endpoint {
          VStack(alignment: .leading, spacing: 6) {
            Text("API Base URL").font(.subheadline.weight(.medium))
            ViewThatFits(in: .horizontal) {
              HStack(spacing: 12) {
                endpointText(endpoint)
                Spacer(minLength: 4)
                copyURL(endpoint)
              }
              VStack(alignment: .leading, spacing: 6) {
                endpointText(endpoint)
                copyURL(endpoint)
              }
            }
            if endpoint.isLoopback {
              Text("Only clients on this Mac can connect.")
                .font(.caption).foregroundStyle(.secondary)
            } else {
              Label(Self.networkWarning, systemImage: "exclamationmark.triangle.fill")
                .font(.callout).foregroundStyle(.orange)
                .fixedSize(horizontal: false, vertical: true)
            }
          }
        } else if case .failure(let error) = store.settings.endpoint {
          Label(error.localizedDescription, systemImage: "exclamationmark.circle")
            .foregroundStyle(.secondary)
        }
      }
      .frame(maxWidth: .infinity, alignment: .leading)
      .padding(4)
    }
  }

  private var serverStatus: some View {
    VStack(alignment: .leading, spacing: 4) {
      Text("Local Server").font(.headline).accessibilityAddTraits(.isHeader)
      HStack(spacing: 6) {
        if [.checking, .setup, .download, .starting, .stopping].contains(store.activity) {
          ProgressView().controlSize(.small).accessibilityHidden(true)
          Text(status.title)
        } else {
          Label(status.title, systemImage: status.icon).foregroundStyle(status.color)
        }
      }
      .font(.subheadline.weight(.medium))
      Text(store.activity == .serving ? "Accepting API requests." : store.message)
        .font(.callout).foregroundStyle(.secondary)
        .fixedSize(horizontal: false, vertical: true)
    }
  }

  private var status: (title: String, icon: String, color: Color) {
    switch store.activity {
    case .serving: ("Running", "checkmark.circle.fill", .green)
    case .starting: ("Starting", "", .primary)
    case .stopping: ("Stopping", "", .primary)
    case .checking: ("Checking Runtime", "", .primary)
    case .setup: ("Setting Up Runtime", "", .primary)
    case .download: ("Downloading Model", "", .primary)
    case nil:
      if store.serverFailed { ("Server Failed", "exclamationmark.circle.fill", .red) }
      else if needsConfiguration { ("Setup Required", "circle.dotted", .secondary) }
      else { ("Stopped", "stop.circle", .secondary) }
    }
  }

  @ViewBuilder private var serverAction: some View {
    if store.canStop || store.activity == .stopping {
      Button("Stop Server", action: store.stop)
        .buttonStyle(.bordered)
        .disabled(!store.canStop)
    } else {
      Button("Start Server", action: requestStart)
        .buttonStyle(.borderedProminent)
        .disabled(store.busy || needsConfiguration || endpoint == nil)
    }
  }

  private func endpointText(_ endpoint: LocalAIEndpoint) -> some View {
    Text(endpoint.baseURL).font(.callout.monospaced()).textSelection(.enabled)
  }

  private func copyURL(_ endpoint: LocalAIEndpoint) -> some View {
    Button("Copy URL") { copyLocalAIText(endpoint.baseURL) }
      .help("Copy the API base URL")
  }

  private var configuration: some View {
    GroupBox {
      VStack(alignment: .leading, spacing: 10) {
        Text("Configuration").font(.headline).accessibilityAddTraits(.isHeader)
        DisclosureGroup("Runtime · \(store.runtimeReady ? "Ready" : "MLX")",
                        isExpanded: Binding(get: { showRuntime ?? !store.runtimeReady }, set: { showRuntime = $0 })) {
          runtimeControls.padding(.top, 8)
        }
        Divider()
        DisclosureGroup(store.settings.modelPath == nil ? "Chat Model · Not Selected" : "Chat Model",
                        isExpanded: Binding(get: { showModel ?? (store.runtimeReady && store.settings.modelPath == nil) }, set: { showModel = $0 })) {
          modelControls.padding(.top, 8)
        }
        Divider()
        DisclosureGroup("Network · Bind IP & Port",
                        isExpanded: Binding(get: { showNetwork ?? (endpoint == nil) }, set: { showNetwork = $0 })) {
          HStack(alignment: .top, spacing: 12) {
            VStack(alignment: .leading, spacing: 4) {
              Text("Bind IP").accessibilityHidden(true)
              TextField("Bind IP", text: $store.settings.bindIP)
            }
            VStack(alignment: .leading, spacing: 4) {
              Text("Port").accessibilityHidden(true)
              TextField("Port", text: $store.settings.port)
            }
            .frame(width: 76)
          }
          .frame(maxWidth: 356, alignment: .leading)
          .disabled(store.busy)
          .padding(.top, 8)
        }
      }
      .frame(maxWidth: .infinity, alignment: .leading)
      .padding(4)
    }
  }

  private var runtimeControls: some View {
    VStack(alignment: .leading, spacing: 8) {
      Text("Run text models using Apple’s open-source MLX framework, not Apple Intelligence.")
        .foregroundStyle(.secondary)
      if store.activity == .setup {
        Button("Cancel Setup", action: store.cancelSetup).disabled(store.setupCancelling)
      } else {
        Button(store.runtimeReady ? "Reinstall MLX" : "Set Up MLX", action: store.setup)
          .disabled(store.busy || !LocalAI.supportsMLX)
      }
      Text(LocalAI.supportsMLX
           ? "Setup downloads private Python and MLX packages. It does not request Touch ID, Keychain access, administrator privileges, or macOS permissions. If prompted, cancel and check which app is asking."
           : "MLX requires OkBrainCC to run natively on an Apple silicon Mac.")
        .font(.callout).foregroundStyle(.secondary)
      Link("MLX LM project", destination: Self.mlxPage).font(.callout)
      if let failure = store.setupFailure { SetupFailureCallout(failure: failure) }
      SetupConsoleView(console: store.setupConsole)
    }
  }

  private var modelControls: some View {
    VStack(alignment: .leading, spacing: 8) {
      ViewThatFits(in: .horizontal) {
        HStack { downloadButton; chooseButton }
        VStack(alignment: .leading) { downloadButton; chooseButton }
      }
      Link("Community model card (about 350 MB)", destination: Self.modelPage).font(.callout)
      if let path = store.settings.modelPath {
        Text(path).font(.caption.monospaced()).textSelection(.enabled)
          .foregroundStyle(.secondary)
        Text("API Model ID").font(.callout).accessibilityHidden(true)
        TextField("API Model ID", text: $store.settings.modelID).disabled(store.busy)
      } else {
        Text("Use a trusted MLX LM text-chat model, not a GGUF file or embedding model.")
          .font(.callout).foregroundStyle(.secondary)
      }
    }
  }

  private var downloadButton: some View {
    Button("Download Qwen3 0.6B (4-bit)", action: store.download)
      .disabled(store.busy || !store.runtimeReady)
  }

  private var chooseButton: some View {
    Button("Choose MLX Folder…", action: chooseFolder).disabled(store.busy)
  }

  private func requestStart() {
    guard let endpoint = try? store.settings.endpoint.get() else { return }
    if endpoint.isLoopback { store.start() }
    else {
      pendingEndpoint = endpoint
      showNetworkConfirmation = true
    }
  }

  private func chooseFolder() {
    let panel = NSOpenPanel()
    panel.canChooseFiles = false
    panel.canChooseDirectories = true
    panel.allowsMultipleSelection = false
    panel.prompt = "Select Model Folder"
    panel.begin { response in
      if response == .OK, let url = panel.url { store.setModel(url) }
    }
  }
}

@MainActor
private func copyLocalAIText(_ value: String) {
  NSPasteboard.general.clearContents()
  NSPasteboard.general.setString(value, forType: .string)
}

private struct ServerConsoleView: View {
  @ObservedObject var output: LocalAIConsoleOutput
  let isActive: Bool
  @State private var follow = true

  var body: some View {
    GroupBox {
      VStack(alignment: .leading, spacing: 8) {
        ViewThatFits(in: .horizontal) {
          HStack { heading; Spacer(minLength: 12); controls }
          VStack(alignment: .leading, spacing: 6) { heading; controls }
        }
        TailTextScrollView(text: output.text, emptyText: "Start the server to see activity here.",
                           followTail: follow, accessibilityName: "Read-only server output")
          .frame(height: 168)
          .background(.quaternary, in: RoundedRectangle(cornerRadius: 6))
        Text(isActive ? "Live · Request status only. No prompts or replies."
             : "Recent output stays here until you quit the app.")
          .font(.caption).foregroundStyle(.secondary)
      }
      .frame(maxWidth: .infinity, alignment: .leading)
      .padding(4)
    }
  }

  private var heading: some View {
    Label("Server Console", systemImage: "terminal")
      .font(.headline).accessibilityAddTraits(.isHeader)
  }

  private var controls: some View {
    HStack(spacing: 10) {
      Toggle("Follow", isOn: $follow)
        .help("Follow new output at the bottom. Scroll up or turn this off to read earlier lines.")
      Button("Copy Output") { copyLocalAIText(output.text) }
        .disabled(output.text.isEmpty)
    }
    .controlSize(.small)
  }
}

private struct SetupFailureCallout: View {
  let failure: LocalAISetupFailure

  var body: some View {
    VStack(alignment: .leading, spacing: 4) {
      Label("MLX setup failed", systemImage: "exclamationmark.triangle.fill")
        .font(.headline)
        .foregroundStyle(.red)
      Text("Step: \(failure.step)").font(.subheadline.bold())
      Text(failure.reason).textSelection(.enabled)
    }
    .frame(maxWidth: .infinity, alignment: .leading)
    .padding(10)
    .background(Color.red.opacity(0.10), in: RoundedRectangle(cornerRadius: 6))
  }
}

private struct SetupConsoleView: View {
  @ObservedObject var console: LocalAIConsoleOutput

  var body: some View {
    if !console.text.isEmpty {
      HStack {
        Text("Setup Console").font(.headline)
        Spacer()
        Button("Copy Output") {
          copyLocalAIText(console.text)
        }
      }
      TailTextScrollView(text: console.text, emptyText: "Waiting for setup output…")
        .frame(height: 220)
        .background(.quaternary, in: RoundedRectangle(cornerRadius: 6))
    }
  }
}
