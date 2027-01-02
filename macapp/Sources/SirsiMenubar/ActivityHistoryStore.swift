import Foundation
import Darwin

// Keep the original bytes when history is unreadable or malformed. A missing
// file is the only condition that starts an empty history.
struct ActivityHistoryStore {
    let url: URL

    func read() throws -> [ActivityEntry] {
        var info = stat()
        let result = url.path.withCString { lstat($0, &info) }
        if result != 0 {
            let code = errno
            if code == ENOENT { return [] }
            throw POSIXError(POSIXErrorCode(rawValue: code) ?? .EIO)
        }
        guard (info.st_mode & S_IFMT) == S_IFREG else { throw POSIXError(.EINVAL) }
        let data = try Data(contentsOf: url)
        return try JSONDecoder().decode([ActivityEntry].self, from: data)
    }

    func append(_ entry: ActivityEntry) throws -> [ActivityEntry] {
        var all = try read()
        all.append(entry)
        if all.count > 200 { all = Array(all.suffix(200)) }
        let encoded = try JSONEncoder().encode(all)
        let directory = url.deletingLastPathComponent()
        try FileManager.default.createDirectory(at: directory, withIntermediateDirectories: true,
                                                attributes: [.posixPermissions: 0o700])
        let temporary = directory.appendingPathComponent(".activity-\(UUID().uuidString).tmp")
        var fd = temporary.path.withCString { open($0, O_WRONLY | O_CREAT | O_EXCL | O_NOFOLLOW | O_CLOEXEC, 0o600) }
        guard fd >= 0 else { throw POSIXError(POSIXErrorCode(rawValue: errno) ?? .EIO) }
        defer {
            if fd >= 0 { _ = close(fd) }
            _ = temporary.path.withCString { unlink($0) }
        }
        try encoded.withUnsafeBytes { bytes in
            guard let base = bytes.baseAddress else { return }
            var written = 0
            while written < bytes.count {
                let count = Darwin.write(fd, base.advanced(by: written), bytes.count - written)
                if count < 0 && errno == EINTR { continue }
                guard count > 0 else { throw POSIXError(POSIXErrorCode(rawValue: errno) ?? .EIO) }
                written += count
            }
        }
        guard fsync(fd) == 0 else { throw POSIXError(POSIXErrorCode(rawValue: errno) ?? .EIO) }
        let closeResult = close(fd)
        fd = -1
        guard closeResult == 0 else { throw POSIXError(POSIXErrorCode(rawValue: errno) ?? .EIO) }
        let renamed = temporary.path.withCString { from in url.path.withCString { to in rename(from, to) } }
        guard renamed == 0 else { throw POSIXError(POSIXErrorCode(rawValue: errno) ?? .EIO) }
        return all
    }
}
