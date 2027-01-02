import XCTest
import Darwin
@testable import SirsiMenubar

private final class SocketFixture {
    let directory: URL
    let path: String
    let listener: Int32
    let finished = DispatchSemaphore(value: 0)
    let received = DispatchSemaphore(value: 0)
    private let lock = NSLock()
    private var captured = Data()
    var bytes: Data { lock.lock(); defer { lock.unlock() }; return captured }
    init(directory: URL) throws {
        self.directory = directory; path = directory.appendingPathComponent("ask-\(getpid())-fixture.sock").path
        listener = socket(AF_UNIX, SOCK_STREAM, 0)
        guard listener >= 0 else { throw NSError(domain:"socket",code:Int(errno)) }
        var address = sockaddr_un(); address.sun_family = sa_family_t(AF_UNIX)
        let bytes = Array(path.utf8) + [0]
        guard bytes.count <= MemoryLayout.size(ofValue: address.sun_path) else { throw NSError(domain:"path",code:1) }
        withUnsafeMutableBytes(of: &address.sun_path) { $0.copyBytes(from: bytes) }
        address.sun_len = UInt8(MemoryLayout<sockaddr_un>.size)
        let result = withUnsafePointer(to: &address) { p in p.withMemoryRebound(to: sockaddr.self, capacity: 1) { bind(listener, $0, socklen_t(MemoryLayout<sockaddr_un>.size)) } }
        guard result == 0, listen(listener, 2) == 0 else { throw NSError(domain:"bind",code:Int(errno)) }
    }
    func serve(waitForClose: Bool = false, dropResponse: Bool = false, count: Int = 1) {
        DispatchQueue.global().async {
          for _ in 0..<count {
            let client = accept(self.listener, nil, nil)
            guard client >= 0 else { self.finished.signal(); return }
            var buf = [UInt8](repeating:0,count:8192)
            let count = Darwin.read(client, &buf, buf.count)
            if count > 0 {
                self.lock.lock(); self.captured.append(contentsOf:buf.prefix(count)); self.lock.unlock()
                self.received.signal()
                if dropResponse { close(client); self.finished.signal(); return }
                if waitForClose {
                    while Darwin.read(client, &buf, buf.count) > 0 { }
                    close(client); self.finished.signal(); return
                }
                let body = String(decoding:buf.prefix(count),as:UTF8.self).hasPrefix("GET ")
                    ? #"{"version":2,"path":"/v1/local-chat/completions","local_only":true,"non_preemptive":true,"models":[{"id":"org/model","model":"org/model"}]}"#
                    : #"{"model":"org/model","choices":[{"finish_reason":"stop","message":{"role":"assistant","content":"4"}}]}"#
                let wire = "HTTP/1.1 200 OK\r\nContent-Length: \(body.utf8.count)\r\nConnection: close\r\n\r\n" + body
                _ = wire.withCString { Darwin.write(client, $0, wire.utf8.count) }
            }
            close(client)
          }
          self.finished.signal()
        }
    }
    func closeListener() { _ = shutdown(listener, SHUT_RDWR); close(listener); unlink(path) }
}

final class LocalApolloSocketTests: XCTestCase {
    private func directory() throws -> URL {
        let url = URL(fileURLWithPath:"/tmp/as-" + String(UUID().uuidString.prefix(8)),isDirectory:true)
        try FileManager.default.createDirectory(at:url,withIntermediateDirectories:false)
        return url
    }
    private func request(_ method: String) -> URLRequest {
        var r = URLRequest(url:URL(string:"http://localhost" + (method == "GET" ? "/v1/local-chat/capabilities" : "/v1/local-chat/completions"))!)
        r.httpMethod = method; r.timeoutInterval = 5
        if method == "POST" { r.httpBody = Data("synthetic-private-marker".utf8) }
        return r
    }
    func testReplacementIsCheckedOnEachConnectionBeforePrompt() async throws {
        let dir = try directory(); defer { try? FileManager.default.removeItem(at:dir) }
        let first = try SocketFixture(directory:dir); first.serve()
        let (_, response) = try await LocalApolloSocket.send(request("GET"), directory:dir, verify:{ fd in
            LocalApolloPeerIdentity.verify(fd,signature:{ _ in true },servicePID:{ getpid() })
        })
        XCTAssertEqual(response.statusCode,200)
        XCTAssertEqual(first.finished.wait(timeout:.now()+3),.success); first.closeListener()
        let replacement = try SocketFixture(directory:dir); replacement.serve()
        do {
            _ = try await LocalApolloSocket.send(request("POST"),directory:dir,verify:{ fd in
                LocalApolloPeerIdentity.verify(fd,signature:{ _ in true },servicePID:{ getpid() + 1 })
            })
            XCTFail("accepted replacement")
        } catch { }
        XCTAssertEqual(replacement.finished.wait(timeout:.now()+3),.success)
        XCTAssertTrue(replacement.bytes.isEmpty, "a rejected peer received prompt bytes")
        replacement.closeListener()
    }
    func testActualNonApolloPeerReceivesNoBytes() async throws {
        let dir = try directory(); defer { try? FileManager.default.removeItem(at:dir) }
        let server = try SocketFixture(directory:dir); server.serve()
        do { _ = try await LocalApolloSocket.send(request("POST"),directory:dir,verify:LocalApolloPeerIdentity.verify); XCTFail("accepted unsigned fixture") } catch { }
        XCTAssertEqual(server.finished.wait(timeout:.now()+3),.success)
        XCTAssertTrue(server.bytes.isEmpty)
        server.closeListener()
    }
    func testManyStaleNamesDoNotHideLiveSocketOrDeleteReplacement() async throws {
        let dir = try directory(); defer { try? FileManager.default.removeItem(at:dir) }
        for i in 0..<5000 {
            try Data().write(to:dir.appendingPathComponent("ask-999999-\(i).sock"))
        }
        let replacement = dir.appendingPathComponent("ask-1-replacement.sock")
        try Data("preserve".utf8).write(to:replacement)
        let server = try SocketFixture(directory:dir); server.serve()
        let started = ProcessInfo.processInfo.systemUptime
        let (_,response) = try await LocalApolloSocket.send(request("GET"),directory:dir,verify:{ _ in true })
        print("synthetic stale entries=5000 discovery_seconds=\(ProcessInfo.processInfo.systemUptime - started)")
        XCTAssertEqual(response.statusCode,200)
        XCTAssertEqual(server.finished.wait(timeout:.now()+3),.success)
        XCTAssertEqual(try Data(contentsOf:replacement),Data("preserve".utf8))
        server.closeListener()
    }
    func testCancellationClosesTheSameConnection() async throws {
        let dir = try directory(); defer { try? FileManager.default.removeItem(at:dir) }
        let server = try SocketFixture(directory:dir); server.serve(waitForClose:true)
        let task = Task { try await LocalApolloSocket.send(request("POST"),directory:dir,verify:{ _ in true }) }
        XCTAssertEqual(server.received.wait(timeout:.now()+3),.success)
        task.cancel()
        do { _ = try await task.value; XCTFail("canceled request succeeded") }
        catch { XCTAssertEqual(error as? LocalApolloAsk.Failure,.unknownOutcome) }
        XCTAssertEqual(server.finished.wait(timeout:.now()+3),.success)
        server.closeListener()
    }
    func testLostPostResponseHasUnknownOutcome() async throws {
        let dir = try directory(); defer { try? FileManager.default.removeItem(at:dir) }
        let server = try SocketFixture(directory:dir); server.serve(dropResponse:true)
        do {
            _ = try await LocalApolloSocket.send(request("POST"),directory:dir,verify:{ _ in true })
            XCTFail("lost response succeeded")
        } catch { XCTAssertEqual(error as? LocalApolloAsk.Failure,.unknownOutcome) }
        XCTAssertEqual(server.finished.wait(timeout:.now()+3),.success)
        server.closeListener()
    }
    func testSyntheticColdAnswerUsesCapabilityAndCompletionFormats() async throws {
        let dir = try directory(); defer { try? FileManager.default.removeItem(at:dir) }
        let server = try SocketFixture(directory:dir); server.serve(count:2)
        let client = LocalApolloAsk { request in try await LocalApolloSocket.send(request,directory:dir,verify:{ _ in true }) }
        let answer = try await client.answer(model:"org/model",messages:[["role":"user","content":"2+2"]])
        XCTAssertEqual(answer,"4")
        XCTAssertEqual(server.finished.wait(timeout:.now()+3),.success)
        server.closeListener()
    }
    func testPairedApolloColdStartFixture() async throws {
        guard let binary = ProcessInfo.processInfo.environment["APOLLO_ASK_FIXTURE_BINARY"] else {
            throw XCTSkip("paired Go fixture binary was not supplied")
        }
        let root = try directory(); defer { try? FileManager.default.removeItem(at:root) }
        let process = Process(), input = Pipe()
        process.executableURL = URL(fileURLWithPath:binary)
        process.arguments = ["-test.run=^TestLocalAskCrossProcessFixture$"]
        var environment = ProcessInfo.processInfo.environment
        environment["APOLLO_ASK_FIXTURE_DIR"] = root.path
        process.environment = environment; process.standardInput = input
        try process.run()
        defer { try? input.fileHandleForWriting.close(); process.waitUntilExit() }
        let socketDirectory = root.appendingPathComponent("sirsi-apollo-\(geteuid())",isDirectory:true)
        var ready = false
        for _ in 0..<200 {
            if let names = try? FileManager.default.contentsOfDirectory(atPath:socketDirectory.path), names.contains(where: { $0.hasSuffix(".sock") }) { ready = true; break }
            try await Task.sleep(nanoseconds:20_000_000)
        }
        guard ready else { XCTFail("synthetic Apollo socket did not appear"); return }
        let client = LocalApolloAsk { request in
            try await LocalApolloSocket.send(request,directory:socketDirectory,verify:{ fd in
                LocalApolloPeerIdentity.verify(fd,signature:{ _ in true },servicePID:{ nil },appChild:{ pid in
                    LocalApolloPeerIdentity.appChild(pid,snapshot:LocalApolloPeerIdentity.processSnapshot,signedParent:{ $0 == getpid() })
                })
            })
        }
        let answer = try await client.answer(model:"mlx-community/Qwen3-8B-4bit",messages:[["role":"user","content":"2+2"]])
        XCTAssertEqual(answer,"4")
    }
}
