import Foundation

/// Requests use a Unix socket verified against the running Apollo router on
/// the same connection before any question is sent.
struct LocalApolloAsk {
    struct Model: Decodable, Hashable, Identifiable {
        let id: String
        let model: String
    }
    private struct Capability: Decodable {
        let version: Int
        let path: String
        let localOnly: Bool
        let nonPreemptive: Bool
        let models: [Model]
        enum CodingKeys: String, CodingKey {
            case version, path, models
            case localOnly = "local_only", nonPreemptive = "non_preemptive"
        }
    }
    enum Failure: Error, Equatable {
        case unavailable, unsupported, noModel, invalidResponse, incomplete, busy, resident, peer, failed, cancelled, unknownOutcome
        var message: String {
            switch self {
            case .unavailable: "Apollo on this Mac is unavailable."
            case .unsupported: "Apollo needs an update before Ask Sirsi can use a local model safely."
            case .noModel: "Choose an available local model."
            case .invalidResponse: "Apollo returned an invalid response."
            case .incomplete: "The local answer was incomplete."
            case .busy: "The local model is busy or admission was refused."
            case .resident: "Another model is loaded. Select it or wait for it to unload."
            case .peer: "That model is no longer available on this Mac."
            case .failed: "Apollo could not return an answer; the request may have completed."
            case .cancelled: "The request was canceled before it was sent."
            case .unknownOutcome: "The connection was lost or canceled after sending; the request may have completed."
            }
        }
    }
    typealias Transport = (URLRequest) async throws -> (Data, HTTPURLResponse)
    private let transport: Transport
    private static let base = "http://127.0.0.1:8520"
    private static let path = "/v1/local-chat/completions"

    init(transport: @escaping Transport = LocalApolloSocket.send) { self.transport = transport }

    final class NoRedirect: NSObject, URLSessionTaskDelegate {
        func urlSession(_ session: URLSession, task: URLSessionTask,
                        willPerformHTTPRedirection response: HTTPURLResponse, newRequest request: URLRequest,
                        completionHandler: @escaping (URLRequest?) -> Void) { completionHandler(nil) }
    }

    private static func send(_ request: URLRequest) async throws -> (Data, HTTPURLResponse) {
        let config = URLSessionConfiguration.ephemeral
        config.connectionProxyDictionary = [:]
        config.httpCookieStorage = nil
        config.urlCredentialStorage = nil
        config.requestCachePolicy = .reloadIgnoringLocalCacheData
        let session = URLSession(configuration: config, delegate: NoRedirect(), delegateQueue: nil)
        defer { session.finishTasksAndInvalidate() }
        let (bytes, response) = try await session.bytes(for: request)
        guard let http = response as? HTTPURLResponse else { throw Failure.invalidResponse }
        var data = Data()
        for try await byte in bytes {
            guard data.count < 1_048_576 else { throw Failure.invalidResponse }
            data.append(byte)
        }
        return (data, http)
    }

    func models() async throws -> [Model] {
        var request = URLRequest(url: URL(string: Self.base + "/v1/local-chat/capabilities")!)
        request.timeoutInterval = 5
        request.setValue("Pantheon Ask Sirsi", forHTTPHeaderField: "X-Apollo-Client")
        let data: Data, response: HTTPURLResponse
        do { (data, response) = try await transport(request) }
        catch is CancellationError { throw Failure.cancelled }
        catch { throw Failure.unavailable }
        guard response.statusCode == 200 else { throw Failure.unsupported }
        guard data.count <= 1_048_576,
              let cap = try? JSONDecoder().decode(Capability.self, from: data),
              cap.version == 2, cap.path == Self.path, cap.localOnly, cap.nonPreemptive,
              cap.models.count <= 128 else { throw Failure.unsupported }
        var seen = Set<String>()
        return cap.models.filter {
            !$0.id.isEmpty && $0.id == $0.model && $0.id.utf8.count <= 256 &&
            !$0.id.contains("@") && !$0.id.unicodeScalars.contains(where: { CharacterSet.controlCharacters.contains($0) }) &&
            seen.insert($0.id).inserted
        }
    }

    func answer(model: String, messages: [[String: String]]) async throws -> String {
        guard !model.isEmpty else { throw Failure.noModel }
        guard try await models().contains(where: { $0.id == model }) else { throw Failure.noModel }
        var request = URLRequest(url: URL(string: Self.base + Self.path)!)
        request.httpMethod = "POST"
        // A cold model start can take four minutes before an answer begins.
        request.timeoutInterval = 360
        request.setValue("application/json", forHTTPHeaderField: "Content-Type")
        request.setValue("Pantheon Ask Sirsi", forHTTPHeaderField: "X-Apollo-Client")
        request.httpBody = try JSONSerialization.data(withJSONObject: ["model": model, "messages": messages,
            "max_tokens": 1024, "temperature": 0.0, "stream": false])
        let data: Data, response: HTTPURLResponse
        do { (data, response) = try await transport(request) }
        catch is CancellationError { throw Failure.cancelled }
        catch let e as Failure where e == .unknownOutcome { throw e }
        catch let e as Failure where e == .unavailable { throw e }
        catch { throw Failure.unknownOutcome }
        if response.statusCode == 409 { throw Failure.peer }
        if response.statusCode == 423 { throw Failure.resident }
        if response.statusCode == 503 { throw Failure.busy }
        guard response.statusCode == 200 else { throw Failure.failed }
        guard data.count <= 1_048_576,
              let root = (try? JSONSerialization.jsonObject(with: data)) as? [String: Any],
              root["error"] == nil, root["model"] as? String == model,
              let choices = root["choices"] as? [[String: Any]], choices.count == 1,
              let first = choices.first, let reason = first["finish_reason"] as? String else { throw Failure.invalidResponse }
        guard reason == "stop" else { throw Failure.incomplete }
        guard let message = first["message"] as? [String: Any],
              (message["role"] == nil || message["role"] as? String == "assistant"),
              message["tool_calls"] == nil, message["function_call"] == nil,
              let content = message["content"] as? String,
              !content.trimmingCharacters(in: .whitespacesAndNewlines).isEmpty else { throw Failure.invalidResponse }
        return content.trimmingCharacters(in: .whitespacesAndNewlines)
    }
}
