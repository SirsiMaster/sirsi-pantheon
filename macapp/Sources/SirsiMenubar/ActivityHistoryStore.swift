import Foundation
import Darwin

// Keep the original bytes when history is unreadable or malformed. A missing
// file is the only condition that starts an empty history.
struct ActivityHistoryStore {
    enum Failure: Error { case tooLarge }
    static let maximumBytes = 20 * 1024 * 1024
    let url: URL
    var afterOpen: () -> Void = {}
    var afterStat: () -> Void = {}

    func read() throws -> [ActivityEntry] {
        let fd = url.path.withCString { open($0, O_RDONLY | O_NOFOLLOW | O_NONBLOCK | O_CLOEXEC) }
        if fd < 0 {
            let code = errno
            if code == ENOENT { return [] }
            throw POSIXError(POSIXErrorCode(rawValue: code) ?? .EIO)
        }
        let file = FileHandle(fileDescriptor: fd, closeOnDealloc: true)
        afterOpen()
        var info = stat()
        guard fstat(fd, &info) == 0 else { throw POSIXError(POSIXErrorCode(rawValue: errno) ?? .EIO) }
        guard (info.st_mode & S_IFMT) == S_IFREG else { throw POSIXError(.EINVAL) }
        guard info.st_size >= 0, info.st_size <= Self.maximumBytes else { throw Failure.tooLarge }
        afterStat()
        var data = Data()
        while data.count <= Self.maximumBytes {
            let remaining = Self.maximumBytes + 1 - data.count
            let chunk = try file.read(upToCount: min(65536, remaining)) ?? Data()
            if chunk.isEmpty { break }
            data.append(chunk)
        }
        guard data.count <= Self.maximumBytes else { throw Failure.tooLarge }
        return try JSONDecoder().decode([ActivityEntry].self, from: data)
    }

}
