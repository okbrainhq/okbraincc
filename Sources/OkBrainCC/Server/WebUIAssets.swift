import Foundation

enum WebUIAssets {
  private static let allowedFiles: [String: String] = [
    "/": "index.html",
    "/index.html": "index.html",
    "/style.css": "style.css",
    "/app.js": "app.js",
    "/assets/jetbrains-mono.woff2": "assets/jetbrains-mono.woff2",
    "/assets/jetbrains-mono-OFL.txt": "assets/jetbrains-mono-OFL.txt"
  ]

  static var webRootURL: URL? {
    if let bundled = Bundle.main.url(forResource: "WebUI", withExtension: nil),
       FileManager.default.fileExists(atPath: bundled.appendingPathComponent("index.html").path) {
      return bundled
    }
    // Fallback for raw SwiftPM binary during development / tests
    if Bundle.main.bundleURL.pathExtension != "app" {
      let sourceRoot = URL(fileURLWithPath: #filePath)
        .deletingLastPathComponent() // Server
        .deletingLastPathComponent() // OkBrainCC
        .deletingLastPathComponent() // Sources
        .deletingLastPathComponent() // repo root
        .appendingPathComponent("Resources/WebUI", isDirectory: true)
      if FileManager.default.fileExists(atPath: sourceRoot.appendingPathComponent("index.html").path) {
        return sourceRoot
      }
    }
    return nil
  }

  static func serve(path: String, csrfToken: String) -> HTTPResponse? {
    guard let relativePath = allowedFiles[path] else {
      return nil
    }
    guard let root = webRootURL else {
      return .error("WebUI assets not found. Rebuild the app bundle.", status: 500)
    }

    let fileURL = root.appendingPathComponent(relativePath)
    guard let data = try? Data(contentsOf: fileURL) else {
      return .error("Asset not found: \(relativePath)", status: 404)
    }

    if relativePath == "index.html" {
      let rawHTML = String(decoding: data, as: UTF8.self)
      let injected = rawHTML.replacingOccurrences(of: "__OKBRAINCC_TOKEN__", with: csrfToken)
      return .text(injected, status: 200, contentType: "text/html; charset=utf-8")
    }

    return .data(data, contentType: contentType(for: relativePath), status: 200)
  }

  private static func contentType(for relativePath: String) -> String {
    switch URL(fileURLWithPath: relativePath).pathExtension.lowercased() {
    case "html": return "text/html; charset=utf-8"
    case "css": return "text/css; charset=utf-8"
    case "js": return "application/javascript; charset=utf-8"
    case "woff2": return "font/woff2"
    case "svg": return "image/svg+xml"
    case "png": return "image/png"
    case "txt": return "text/plain; charset=utf-8"
    default: return "application/octet-stream"
    }
  }
}
