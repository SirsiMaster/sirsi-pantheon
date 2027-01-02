import Foundation
import Darwin

// Keep the original bytes when history is unreadable or malformed. A missing
// file is the only condition that starts an empty history.
struct ActivityHistoryStore {
    let url: URL
    var afterOpen: () -> Void = {}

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
        let data = try file.readToEnd() ?? Data()
        return try JSONDecoder().decode([ActivityEntry].self, from: data)
    }

}
