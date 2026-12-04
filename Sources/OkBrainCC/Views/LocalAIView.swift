import AppKit
import SwiftUI

struct LocalAIView: View {
  @ObservedObject private var store = LocalAIStore.shared
  private static let modelPage = URL(string: "https://huggingface.co/\(LocalAI.modelRepo)")!
  private static let mlxPage = URL(string: "https://github.com/ml-explore/mlx-lm")!

  var body: some View {
    ScrollView {
      VStack(alignment: .leading, spacing: 16) {
        GroupBox("1. Runtime") {
          VStack(alignment: .leading, spacing: 8) {
            Text("Run text models using Apple's open-source MLX framework. This is not Apple Intelligence.")
            HStack {
              Button(store.runtimeReady ? "Reinstall MLX" : "Set Up MLX") { store.setup() }
                .disabled(store.busy || !LocalAI.supportsMLX)
              if store.activity == .setup {
                ProgressView(store.setupCancelling ? "Cancelling setup…" : "Setting up MLX…").controlSize(.small)
                Button("Cancel Setup", action: store.cancelSetup).disabled(store.setupCancelling)
              }
              Link("MLX LM project", destination: Self.mlxPage)
            }
            Text(LocalAI.supportsMLX
                 ? "Setup downloads private Python and MLX packages. OkBrainCC does not request Touch ID, Keychain access, administrator privileges, or macOS permission for this step. If a prompt appears, cancel it and check which app is asking."
                 : "MLX requires OkBrainCC to run natively on an Apple silicon Mac.")
              .foregroundStyle(.secondary)
            if let failure = store.setupFailure { SetupFailureCallout(failure: failure) }
            SetupConsoleView(console: store.setupConsole)
          }
          .frame(maxWidth: .infinity, alignment: .leading)
        }

        GroupBox("2. Chat model") {
          VStack(alignment: .leading, spacing: 8) {
            HStack {
              Button("Download Qwen3 0.6B (4-bit)") { store.download() }
                .disabled(store.busy || !store.runtimeReady)
              Button("Choose MLX Folder…", action: chooseFolder).disabled(store.busy)
            }
            Link("Community model card (~350 MB)", destination: Self.modelPage)
            if let path = store.settings.modelPath {
              Text(path).font(.caption.monospaced()).textSelection(.enabled)
              TextField("API model ID", text: $store.settings.modelID).disabled(store.busy)
            } else {
              Text("No model selected. Use a trusted MLX LM chat model, not a GGUF file or embedding model.")
                .foregroundStyle(.secondary)
            }
          }
          .frame(maxWidth: .infinity, alignment: .leading)
        }

        GroupBox("3. Server") {
          VStack(alignment: .leading, spacing: 10) {
            HStack {
              Text("Port")
              TextField("Port", text: $store.settings.port).labelsHidden().frame(width: 100)
                .disabled(store.busy)
            }
            Text("Listens on this Mac’s loopback address only.").foregroundStyle(.secondary)

            if let url = store.settings.baseURL {
              HStack {
                Text("Base URL")
                Text(url).font(.body.monospaced()).textSelection(.enabled)
                Button("Copy URL") { copy(url) }
              }
            }

            HStack {
              Button("Start", action: store.start)
                .buttonStyle(.borderedProminent)
                .disabled(store.busy || !store.runtimeReady || store.settings.modelPath == nil || store.settings.baseURL == nil)
              Button("Stop", action: store.stop).disabled(!store.canStop)
              if store.busy && store.activity != .serving && store.activity != .setup {
                ProgressView().controlSize(.small)
              }
              Text(store.message).foregroundStyle(.secondary)
            }
          }
          .frame(maxWidth: .infinity, alignment: .leading)
        }

        if !store.logs.isEmpty {
          DisclosureGroup("Local AI Log") {
            Text(store.logs).font(.caption.monospaced()).textSelection(.enabled)
              .frame(maxWidth: .infinity, alignment: .leading)
          }
        }
      }
      .padding(.trailing, 8)
    }
    .onAppear { store.check() }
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

  private func copy(_ value: String?) {
    guard let value else { return }
    NSPasteboard.general.clearContents()
    NSPasteboard.general.setString(value, forType: .string)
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
  @ObservedObject var console: LocalAISetupConsole

  var body: some View {
    if !console.text.isEmpty {
      HStack {
        Text("Setup Console").font(.headline)
        Spacer()
        Button("Copy Output") {
          NSPasteboard.general.clearContents()
          NSPasteboard.general.setString(console.text, forType: .string)
        }
      }
      TailTextScrollView(text: console.text, emptyText: "Waiting for setup output…")
        .frame(height: 220)
        .background(.quaternary, in: RoundedRectangle(cornerRadius: 6))
    }
  }
}
