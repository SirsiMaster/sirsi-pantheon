import Foundation
import Darwin

/// One request per Unix connection. Identity is checked on that connection
/// before even headers are written. No reconnect or retry follows a write.
enum LocalApolloSocket {
    private static let limit = 1_048_576
    private final class State: @unchecked Sendable {
        private let lock = NSLock()
        private var fd: Int32 = -1
        private var cancelled = false
        func install(_ value: Int32) -> Bool {
            lock.lock(); defer { lock.unlock() }
            guard !cancelled else { return false }; fd = value; return true
        }
        func release(_ value: Int32) {
            lock.lock(); if fd == value { fd = -1 }; lock.unlock(); close(value)
        }
        func cancel() {
            lock.lock(); cancelled = true
            if fd >= 0 { _ = shutdown(fd, SHUT_RDWR) }
            lock.unlock()
        }
        func isCancelled() -> Bool { lock.lock(); defer { lock.unlock() }; return cancelled }
    }

    static func send(_ request: URLRequest) async throws -> (Data, HTTPURLResponse) {
        let directory = URL(fileURLWithPath: "/tmp/sirsi-apollo-\(geteuid())", isDirectory: true)
        return try await send(request, directory: directory, verify: LocalApolloPeerIdentity.verify)
    }

    /// Injection is only for isolated socket fixtures. The app always uses
    /// the signature verifier above, never a capability or path as identity.
    static func send(_ request: URLRequest, directory: URL, verify: @escaping (Int32) -> Bool) async throws -> (Data, HTTPURLResponse) {
        let state = State()
        let deadline = max(1, min(request.timeoutInterval, 360))
        DispatchQueue.global().asyncAfter(deadline: .now() + deadline) { [weak state] in state?.cancel() }
        return try await withTaskCancellationHandler(operation: {
            try await withCheckedThrowingContinuation { continuation in
                DispatchQueue.global(qos: .userInitiated).async {
                    do { continuation.resume(returning: try exchange(request, directory: directory, verify: verify, state: state)) }
                    catch { continuation.resume(throwing: error) }
                }
            }
        }, onCancel: { state.cancel() })
    }

    private static func exchange(_ request: URLRequest, directory: URL, verify: (Int32) -> Bool, state: State) throws -> (Data, HTTPURLResponse) {
        guard let path = request.url?.path,
              ["/v1/local-chat/capabilities", "/v1/local-chat/completions"].contains(path),
              let method = request.httpMethod, method == "GET" || method == "POST" else { throw LocalApolloAsk.Failure.unsupported }
        guard let dir = opendir(directory.path) else { throw LocalApolloAsk.Failure.unavailable }
        defer { closedir(dir) }
        while let entry = readdir(dir) {
            if state.isCancelled() { throw CancellationError() }
            var rawName = entry.pointee.d_name
            guard let name = withUnsafePointer(to: &rawName, { pointer in
                pointer.withMemoryRebound(to: CChar.self, capacity: Int(entry.pointee.d_namlen) + 1) { String(validatingUTF8: $0) }
            }), name.hasPrefix("ask-"), name.hasSuffix(".sock") else { continue }
            let fields = name.split(separator:"-", maxSplits:2)
            guard fields.count == 3, let hintedPID = pid_t(fields[1]), hintedPID > 1,
                  LocalApolloPeerIdentity.processSnapshot(hintedPID) != nil else { continue }
            let address = directory.appendingPathComponent(name).path
            let fd = socket(AF_UNIX, SOCK_STREAM, 0)
            guard fd >= 0 else { continue }
            guard state.install(fd) else { close(fd); throw CancellationError() }
            var noSignal: Int32 = 1
            guard setsockopt(fd, SOL_SOCKET, SO_NOSIGPIPE, &noSignal, socklen_t(MemoryLayout<Int32>.size)) == 0 else {
                state.release(fd); continue
            }
            var timeout = timeval(tv_sec: Int(request.timeoutInterval), tv_usec: 0)
            guard setsockopt(fd, SOL_SOCKET, SO_RCVTIMEO, &timeout, socklen_t(MemoryLayout<timeval>.size)) == 0,
                  setsockopt(fd, SOL_SOCKET, SO_SNDTIMEO, &timeout, socklen_t(MemoryLayout<timeval>.size)) == 0 else {
                state.release(fd); continue
            }
            var un = sockaddr_un(); un.sun_family = sa_family_t(AF_UNIX)
            let pathBytes = Array(address.utf8) + [0]
            let capacity = MemoryLayout.size(ofValue: un.sun_path)
            guard pathBytes.count <= capacity else { state.release(fd); continue }
            withUnsafeMutableBytes(of: &un.sun_path) { $0.copyBytes(from: pathBytes) }
            un.sun_len = UInt8(MemoryLayout<sockaddr_un>.size)
            let connected = withUnsafePointer(to: &un) { pointer in
                pointer.withMemoryRebound(to: sockaddr.self, capacity: 1) { connect(fd, $0, socklen_t(MemoryLayout<sockaddr_un>.size)) }
            }
            guard connected == 0, verify(fd), !state.isCancelled() else {
                state.release(fd)
                if state.isCancelled() { throw CancellationError() }
                continue
            }
            defer { state.release(fd) }
            let body = request.httpBody ?? Data()
            guard body.count <= limit else { throw LocalApolloAsk.Failure.failed }
            let head = "\(method) \(path) HTTP/1.1\r\nHost: local\r\nContent-Type: application/json\r\nX-Apollo-Client: Pantheon Ask Sirsi\r\nConnection: close\r\nContent-Length: \(body.count)\r\n\r\n"
            var wire = Data(head.utf8); wire.append(body)
            var sent = false
            do {
                try wire.withUnsafeBytes { raw in
                    var offset = 0
                    while offset < raw.count {
                        let n = Darwin.write(fd, raw.baseAddress!.advanced(by: offset), raw.count-offset)
                        guard n > 0 else { throw LocalApolloAsk.Failure.unavailable }
                        sent = true; offset += n
                    }
                }
                var response = Data(), chunk = [UInt8](repeating: 0, count: 8192)
                while true {
                    let n = Darwin.read(fd, &chunk, chunk.count)
                    if n == 0 { break }
                    guard n > 0, response.count + n <= limit + 16384 else { throw LocalApolloAsk.Failure.invalidResponse }
                    response.append(contentsOf: chunk.prefix(n))
                }
                if state.isCancelled() { throw CancellationError() }
                return try decode(response, url: request.url!)
            } catch {
                if method == "POST" && sent { throw LocalApolloAsk.Failure.unknownOutcome }
                if state.isCancelled() { throw CancellationError() }
                throw error
            }
        }
        if state.isCancelled() { throw CancellationError() }
        throw LocalApolloAsk.Failure.unavailable
    }

    private static func decode(_ wire: Data, url: URL) throws -> (Data, HTTPURLResponse) {
        guard let cut = wire.range(of: Data("\r\n\r\n".utf8)), cut.lowerBound <= 16384,
              let header = String(data: wire[..<cut.lowerBound], encoding: .utf8) else { throw LocalApolloAsk.Failure.invalidResponse }
        let lines = header.components(separatedBy: "\r\n")
        let status = lines[0].split(separator: " ", omittingEmptySubsequences: true)
        guard status.count >= 2, status[0] == "HTTP/1.1", let code = Int(status[1]), (100...599).contains(code) else { throw LocalApolloAsk.Failure.invalidResponse }
        var length: Int?, headers: [String:String] = [:]
        for line in lines.dropFirst() {
            guard let index = line.firstIndex(of: ":") else { throw LocalApolloAsk.Failure.invalidResponse }
            let key = line[..<index].lowercased(), value = line[line.index(after: index)...].trimmingCharacters(in: .whitespaces)
            if key == "transfer-encoding" { throw LocalApolloAsk.Failure.invalidResponse }
            if key == "content-length" { guard length == nil, let n = Int(value), n >= 0, n <= limit else { throw LocalApolloAsk.Failure.invalidResponse }; length = n }
            headers[String(key)] = value
        }
        let body = Data(wire[cut.upperBound...])
        guard length == body.count, let response = HTTPURLResponse(url: url, statusCode: code, httpVersion: "HTTP/1.1", headerFields: headers) else { throw LocalApolloAsk.Failure.invalidResponse }
        return (body, response)
    }
}
