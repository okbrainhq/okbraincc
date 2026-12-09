import Darwin
import Foundation
import Security

struct HTTPRequest: Sendable {
  let method: String
  let path: String
  let query: [String: String]
  let headers: [String: String]
  let body: Data

  func header(_ name: String) -> String? {
    headers[name.lowercased()]
  }
}

struct HTTPResponse: Sendable {
  let status: Int
  let reason: String
  let contentType: String
  let body: Data
  var extraHeaders: [(String, String)] = []

  static func json(_ value: Any, status: Int = 200) -> HTTPResponse {
    let sanitized = Self.sanitizeJSON(value)
    guard JSONSerialization.isValidJSONObject(sanitized) else {
      FileHandle.standardError.write(Data("LocalHTTPServer: invalid JSON object: \(sanitized)\n".utf8))
      return HTTPResponse(
        status: 500,
        reason: "Internal Server Error",
        contentType: "application/json; charset=utf-8",
        body: Data("{\"error\":\"Internal JSON encoding error.\"}".utf8)
      )
    }
    let data = (try? JSONSerialization.data(withJSONObject: sanitized, options: [.sortedKeys])) ?? Data("{}".utf8)
    return HTTPResponse(
      status: status,
      reason: Self.reasonPhrase(for: status),
      contentType: "application/json; charset=utf-8",
      body: data
    )
  }

  private static func sanitizeJSON(_ value: Any) -> Any {
    if let dict = value as? [String: Any] {
      var out: [String: Any] = [:]
      out.reserveCapacity(dict.count)
      for (k, v) in dict {
        out[k] = sanitizeJSON(v)
      }
      return out
    }
    if let array = value as? [Any] {
      return array.map(sanitizeJSON)
    }
    let mirror = Mirror(reflecting: value)
    if mirror.displayStyle == .optional {
      if let child = mirror.children.first {
        return sanitizeJSON(child.value)
      }
      return NSNull()
    }
    return value
  }

  static func jsonEncodable<T: Encodable>(_ value: T, status: Int = 200) -> HTTPResponse {
    let encoder = JSONEncoder()
    encoder.dateEncodingStrategy = .iso8601
    encoder.outputFormatting = [.sortedKeys]
    let data = (try? encoder.encode(value)) ?? Data("{}".utf8)
    return HTTPResponse(
      status: status,
      reason: Self.reasonPhrase(for: status),
      contentType: "application/json; charset=utf-8",
      body: data
    )
  }

  static func error(_ message: String, status: Int = 400) -> HTTPResponse {
    json(["error": message], status: status)
  }

  static func text(_ text: String, status: Int = 200, contentType: String = "text/plain; charset=utf-8") -> HTTPResponse {
    HTTPResponse(
      status: status,
      reason: Self.reasonPhrase(for: status),
      contentType: contentType,
      body: Data(text.utf8)
    )
  }

  static func data(_ data: Data, contentType: String, status: Int = 200) -> HTTPResponse {
    HTTPResponse(
      status: status,
      reason: Self.reasonPhrase(for: status),
      contentType: contentType,
      body: data
    )
  }

  static func reasonPhrase(for status: Int) -> String {
    switch status {
    case 200: return "OK"
    case 204: return "No Content"
    case 400: return "Bad Request"
    case 403: return "Forbidden"
    case 404: return "Not Found"
    case 405: return "Method Not Allowed"
    case 409: return "Conflict"
    case 411: return "Length Required"
    case 413: return "Payload Too Large"
    case 431: return "Request Header Fields Too Large"
    case 500: return "Internal Server Error"
    case 501: return "Not Implemented"
    case 503: return "Service Unavailable"
    default: return "Status"
    }
  }
}

final class LocalHTTPServer: @unchecked Sendable {
  typealias Handler = @Sendable (HTTPRequest) async -> HTTPResponse

  enum ServerError: LocalizedError {
    case invalidPort(String)
    case socketFailed(Int32)
    case bindFailed(UInt16, Int32)
    case listenFailed(Int32)

    var errorDescription: String? {
      switch self {
      case .invalidPort(let raw):
        return "Invalid port: \(raw)"
      case .socketFailed(let code):
        return "Could not create socket: \(String(cString: strerror(code)))"
      case .bindFailed(let port, let code):
        return "Could not bind 127.0.0.1:\(port): \(String(cString: strerror(code)))"
      case .listenFailed(let code):
        return "Could not listen on loopback socket: \(String(cString: strerror(code)))"
      }
    }
  }

  let csrfToken: String
  private let handler: Handler
  private let acceptQueue = DispatchQueue(label: "com.okbraincc.http.accept", qos: .userInitiated)
  private let lock = NSLock()
  private var listenFD: Int32 = -1
  private var _boundPort: UInt16 = 0
  private var _isRunning = false

  var boundPort: UInt16 {
    lock.lock()
    defer { lock.unlock() }
    return _boundPort
  }

  var isRunning: Bool {
    lock.lock()
    defer { lock.unlock() }
    return _isRunning
  }

  var baseURL: URL? {
    let port = boundPort
    guard port > 0 else { return nil }
    return URL(string: "http://127.0.0.1:\(port)/")
  }

  var displayAddress: String {
    let port = boundPort
    return port > 0 ? "127.0.0.1:\(port)" : "not listening"
  }

  static func defaultPort(for environment: AppEnvironment = .current) -> UInt16 {
    environment.isDevelopment ? 4772 : 4771
  }

  static func configuredPort(
    arguments: [String] = ProcessInfo.processInfo.arguments,
    environment: [String: String] = ProcessInfo.processInfo.environment,
    appEnvironment: AppEnvironment = .current
  ) throws -> UInt16 {
    if let index = arguments.firstIndex(of: "--port"), index + 1 < arguments.count {
      let raw = arguments[index + 1]
      guard let parsed = UInt16(raw) else { throw ServerError.invalidPort(raw) }
      return parsed
    }
    for arg in arguments where arg.hasPrefix("--port=") {
      let raw = String(arg.dropFirst("--port=".count))
      guard let parsed = UInt16(raw) else { throw ServerError.invalidPort(raw) }
      return parsed
    }
    if let raw = environment["OKBRAINCC_PORT"], !raw.isEmpty {
      guard let parsed = UInt16(raw) else { throw ServerError.invalidPort(raw) }
      return parsed
    }
    return defaultPort(for: appEnvironment)
  }

  init(handler: @escaping Handler) {
    self.csrfToken = Self.generateToken()
    self.handler = handler
  }

  deinit {
    stop()
  }

  func start(port: UInt16) throws {
    signal(SIGPIPE, SIG_IGN)

    lock.lock()
    if _isRunning {
      lock.unlock()
      return
    }
    lock.unlock()

    let fd = Darwin.socket(AF_INET, SOCK_STREAM, 0)
    guard fd >= 0 else { throw ServerError.socketFailed(errno) }

    _ = fcntl(fd, F_SETFD, FD_CLOEXEC)

    var reuse: Int32 = 1
    setsockopt(fd, SOL_SOCKET, SO_REUSEADDR, &reuse, socklen_t(MemoryLayout<Int32>.size))

    var addr = sockaddr_in()
    addr.sin_len = UInt8(MemoryLayout<sockaddr_in>.size)
    addr.sin_family = sa_family_t(AF_INET)
    addr.sin_port = port.bigEndian
    addr.sin_addr = in_addr(s_addr: UInt32(INADDR_LOOPBACK).bigEndian)

    let bindResult = withUnsafePointer(to: &addr) { ptr in
      ptr.withMemoryRebound(to: sockaddr.self, capacity: 1) { sockPtr in
        Darwin.bind(fd, sockPtr, socklen_t(MemoryLayout<sockaddr_in>.size))
      }
    }
    if bindResult != 0 {
      let err = errno
      Darwin.close(fd)
      throw ServerError.bindFailed(port, err)
    }

    if Darwin.listen(fd, 64) != 0 {
      let err = errno
      Darwin.close(fd)
      throw ServerError.listenFailed(err)
    }

    var actualAddr = sockaddr_in()
    var actualLen = socklen_t(MemoryLayout<sockaddr_in>.size)
    let resolvedPort: UInt16
    let nameResult = withUnsafeMutablePointer(to: &actualAddr) { ptr in
      ptr.withMemoryRebound(to: sockaddr.self, capacity: 1) { sockPtr in
        Darwin.getsockname(fd, sockPtr, &actualLen)
      }
    }
    if nameResult == 0 {
      resolvedPort = UInt16(bigEndian: actualAddr.sin_port)
    } else {
      resolvedPort = port
    }

    lock.lock()
    listenFD = fd
    _boundPort = resolvedPort
    _isRunning = true
    lock.unlock()

    acceptQueue.async { [weak self] in
      self?.acceptLoop(listenFD: fd)
    }
  }

  func stop() {
    lock.lock()
    let fd = listenFD
    listenFD = -1
    _isRunning = false
    _boundPort = 0
    lock.unlock()

    if fd >= 0 {
      Darwin.shutdown(fd, SHUT_RDWR)
      Darwin.close(fd)
    }
  }

  private func acceptLoop(listenFD: Int32) {
    while true {
      var clientAddr = sockaddr_in()
      var clientLen = socklen_t(MemoryLayout<sockaddr_in>.size)
      let clientFD = withUnsafeMutablePointer(to: &clientAddr) { ptr in
        ptr.withMemoryRebound(to: sockaddr.self, capacity: 1) { sockPtr in
          Darwin.accept(listenFD, sockPtr, &clientLen)
        }
      }
      if clientFD < 0 {
        if errno == EINTR { continue }
        break
      }

      _ = fcntl(clientFD, F_SETFD, FD_CLOEXEC)
      var noSigPipe: Int32 = 1
      setsockopt(clientFD, SOL_SOCKET, SO_NOSIGPIPE, &noSigPipe, socklen_t(MemoryLayout<Int32>.size))
      var timeout = timeval(tv_sec: 10, tv_usec: 0)
      setsockopt(clientFD, SOL_SOCKET, SO_RCVTIMEO, &timeout, socklen_t(MemoryLayout<timeval>.size))
      setsockopt(clientFD, SOL_SOCKET, SO_SNDTIMEO, &timeout, socklen_t(MemoryLayout<timeval>.size))

      Task.detached(priority: .userInitiated) { [weak self] in
        guard let self else {
          Darwin.close(clientFD)
          return
        }
        await self.handleConnection(clientFD: clientFD)
      }
    }
  }

  private func handleConnection(clientFD: Int32) async {
    defer { Darwin.close(clientFD) }

    let parsed = Self.readRequest(fd: clientFD)
    let response: HTTPResponse
    let isHead: Bool

    switch parsed {
    case .failure(let errorResponse):
      response = errorResponse
      isHead = false
    case .success(let request):
      isHead = request.method == "HEAD"
      if let rejection = validateSecurity(request) {
        response = rejection
      } else {
        response = await handler(request)
      }
    }

    Self.writeResponse(fd: clientFD, response: response, headOnly: isHead)
  }

  private func validateSecurity(_ request: HTTPRequest) -> HTTPResponse? {
    let port = boundPort
    let allowedHosts: Set<String> = [
      "127.0.0.1:\(port)",
      "localhost:\(port)"
    ]
    let allowedOrigins: Set<String> = [
      "http://127.0.0.1:\(port)",
      "http://localhost:\(port)"
    ]

    guard let host = request.header("host")?.trimmingCharacters(in: .whitespacesAndNewlines).lowercased(),
          allowedHosts.contains(host) else {
      return .error("Forbidden Host header.", status: 403)
    }

    let isSafeMethod = request.method == "GET" || request.method == "HEAD"

    if let origin = request.header("origin")?.trimmingCharacters(in: .whitespacesAndNewlines).lowercased(),
       !origin.isEmpty,
       !allowedOrigins.contains(origin) {
      return .error("Cross-origin requests are forbidden.", status: 403)
    }

    if let secFetchSite = request.header("sec-fetch-site")?.trimmingCharacters(in: .whitespacesAndNewlines).lowercased(),
       !secFetchSite.isEmpty {
      let allowedFetchSites: Set<String> = isSafeMethod && !request.path.hasPrefix("/api/")
        ? ["same-origin", "none", "cross-site", "same-site"]
        : ["same-origin", "none"]
      if !allowedFetchSites.contains(secFetchSite) {
        return .error("Cross-site requests are forbidden.", status: 403)
      }
    }

    if !isSafeMethod {
      guard let token = request.header("x-okbraincc-token"),
            Self.constantTimeEquals(token, csrfToken) else {
        return .error("Missing or invalid X-OkBrainCC-Token header.", status: 403)
      }
    }

    return nil
  }

  private enum ParseResult {
    case success(HTTPRequest)
    case failure(HTTPResponse)
  }

  private static func readRequest(fd: Int32) -> ParseResult {
    let maxHeaderBytes = 64 * 1024
    let maxBodyBytes = 1024 * 1024
    var buffer = Data()
    var temp = [UInt8](repeating: 0, count: 4096)
    let delimiter = Data([13, 10, 13, 10])
    var headerEndRange: Range<Data.Index>?

    while headerEndRange == nil {
      let count = Darwin.recv(fd, &temp, temp.count, 0)
      if count <= 0 {
        return .failure(.error("Empty or closed request.", status: 400))
      }
      buffer.append(temp, count: count)
      headerEndRange = buffer.range(of: delimiter)
      if headerEndRange == nil && buffer.count > maxHeaderBytes {
        return .failure(.error("Request headers too large.", status: 431))
      }
    }

    guard let headerRange = headerEndRange else {
      return .failure(.error("Malformed HTTP request.", status: 400))
    }

    let headerData = buffer[..<headerRange.lowerBound]
    guard let headerText = String(data: headerData, encoding: .utf8) else {
      return .failure(.error("Invalid header encoding.", status: 400))
    }

    let lines = headerText.components(separatedBy: "\r\n")
    guard let requestLine = lines.first else {
      return .failure(.error("Missing request line.", status: 400))
    }

    let parts = requestLine.split(separator: " ", maxSplits: 2, omittingEmptySubsequences: true)
    guard parts.count == 3 else {
      return .failure(.error("Malformed request line.", status: 400))
    }

    let method = String(parts[0]).uppercased()
    let rawTarget = String(parts[1])
    let version = String(parts[2])
    guard version.hasPrefix("HTTP/1.") else {
      return .failure(.error("Unsupported HTTP version.", status: 400))
    }

    var headers: [String: String] = [:]
    for line in lines.dropFirst() {
      guard !line.isEmpty else { continue }
      guard let colon = line.firstIndex(of: ":") else {
        return .failure(.error("Malformed header line.", status: 400))
      }
      let key = line[..<colon].trimmingCharacters(in: .whitespaces).lowercased()
      let value = line[line.index(after: colon)...].trimmingCharacters(in: .whitespaces)
      headers[key] = value
    }

    if headers["transfer-encoding"] != nil {
      return .failure(.error("Chunked requests are not supported.", status: 501))
    }

    let contentLength: Int
    if let rawLength = headers["content-length"] {
      guard let parsedLength = Int(rawLength), parsedLength >= 0 else {
        return .failure(.error("Invalid Content-Length.", status: 400))
      }
      if parsedLength > maxBodyBytes {
        return .failure(.error("Request body exceeds 1 MiB limit.", status: 413))
      }
      contentLength = parsedLength
    } else {
      contentLength = 0
    }

    var body = Data(buffer[headerRange.upperBound...])
    while body.count < contentLength {
      let remaining = contentLength - body.count
      let toRead = min(temp.count, remaining)
      let count = Darwin.recv(fd, &temp, toRead, 0)
      if count <= 0 {
        return .failure(.error("Truncated request body.", status: 400))
      }
      body.append(temp, count: count)
    }
    if body.count > contentLength {
      body = body.prefix(contentLength)
    }

    let (path, query) = splitTarget(rawTarget)
    return .success(HTTPRequest(method: method, path: path, query: query, headers: headers, body: body))
  }

  private static func splitTarget(_ rawTarget: String) -> (String, [String: String]) {
    let components = rawTarget.split(separator: "?", maxSplits: 1, omittingEmptySubsequences: false)
    let rawPath = String(components[0])
    let path = rawPath.removingPercentEncoding ?? rawPath
    var query: [String: String] = [:]
    if components.count == 2 {
      for pair in components[1].split(separator: "&") {
        let kv = pair.split(separator: "=", maxSplits: 1, omittingEmptySubsequences: false)
        let rawKey = String(kv[0]).replacingOccurrences(of: "+", with: " ")
        let rawVal = kv.count == 2 ? String(kv[1]).replacingOccurrences(of: "+", with: " ") : ""
        let key = rawKey.removingPercentEncoding ?? rawKey
        let val = rawVal.removingPercentEncoding ?? rawVal
        query[key] = val
      }
    }
    return (path, query)
  }

  private static func writeResponse(fd: Int32, response: HTTPResponse, headOnly: Bool) {
    var header = "HTTP/1.1 \(response.status) \(response.reason)\r\n"
    header += "Content-Type: \(response.contentType)\r\n"
    header += "Content-Length: \(response.body.count)\r\n"
    header += "Cache-Control: no-store\r\n"
    header += "X-Content-Type-Options: nosniff\r\n"
    header += "X-Frame-Options: DENY\r\n"
    header += "Referrer-Policy: no-referrer\r\n"
    header += "Content-Security-Policy: default-src 'self'; style-src 'self'; script-src 'self'; img-src 'self' data:; font-src 'self'; connect-src 'self'; frame-ancestors 'none'; base-uri 'self'\r\n"
    for (k, v) in response.extraHeaders {
      header += "\(k): \(v)\r\n"
    }
    header += "Connection: close\r\n\r\n"

    var payload = Data(header.utf8)
    if !headOnly && !response.body.isEmpty {
      payload.append(response.body)
    }

    payload.withUnsafeBytes { rawBuffer in
      guard let base = rawBuffer.baseAddress else { return }
      var sent = 0
      while sent < rawBuffer.count {
        let written = Darwin.send(fd, base.advanced(by: sent), rawBuffer.count - sent, 0)
        if written <= 0 {
          if errno == EINTR { continue }
          break
        }
        sent += written
      }
    }
  }

  private static func generateToken() -> String {
    var bytes = [UInt8](repeating: 0, count: 32)
    let status = SecRandomCopyBytes(kSecRandomDefault, bytes.count, &bytes)
    if status != errSecSuccess {
      for i in bytes.indices { bytes[i] = UInt8.random(in: 0...255) }
    }
    return bytes.map { String(format: "%02x", $0) }.joined()
  }

  private static func constantTimeEquals(_ a: String, _ b: String) -> Bool {
    let aBytes = Array(a.utf8)
    let bBytes = Array(b.utf8)
    guard aBytes.count == bBytes.count else { return false }
    var diff: UInt8 = 0
    for i in aBytes.indices {
      diff |= aBytes[i] ^ bBytes[i]
    }
    return diff == 0
  }
}
