import Foundation
import Darwin

// Darwin imports the C `struct flock` under the same name as the libc locking
// function. Bind the latter explicitly so this stays an FD-held lock rather
// than falling back to a stale path/PID marker.
@_silgen_name("flock")
private func lockFileDescriptor(_ descriptor: Int32, _ operation: Int32) -> Int32

// MenubarInstanceLease keeps exactly one modern Pantheon menubar process alive
// for this macOS user. It is intentionally local to the user environment: a
// Horus client on another Mac never contends for this lease. The advisory lock
// is held by an open descriptor, so the OS releases it on a crash or normal
// exit without relying on a stale PID file.
final class MenubarInstanceLease {
    private let descriptor: Int32

    private init(descriptor: Int32) {
        self.descriptor = descriptor
    }

    deinit {
        _ = lockFileDescriptor(descriptor, LOCK_UN)
        _ = Darwin.close(descriptor)
    }

    enum Failure: Equatable {
        case applicationSupport
        case createDirectory
        case open(Int32)
        case lock(Int32)

        var detail: String {
            switch self {
            case .applicationSupport: return "The user Application Support folder is unavailable."
            case .createDirectory: return "Pantheon could not create its Application Support folder."
            case .open(let code): return "Pantheon could not open its instance lock (error \(code))."
            case .lock(let code): return "Pantheon could not lock its instance file (error \(code))."
            }
        }

        var recoveryMessage: String {
            detail + " Check permissions and available storage for ~/Library/Application Support/Sirsi/Pantheon, then reopen Pantheon."
        }
    }

    enum Acquisition {
        case acquired(MenubarInstanceLease)
        case busy
        case failed(Failure)
    }

    static func acquire() -> Acquisition {
        let manager = FileManager.default
        guard let support = try? manager.url(for: .applicationSupportDirectory,
                                             in: .userDomainMask,
                                             appropriateFor: nil,
                                             create: true) else {
            return .failed(.applicationSupport)
        }
        let directory = support
            .appendingPathComponent("Sirsi", isDirectory: true)
            .appendingPathComponent("Pantheon", isDirectory: true)
        do {
            try manager.createDirectory(at: directory, withIntermediateDirectories: true)
        } catch {
            return .failed(.createDirectory)
        }
        return acquire(at: directory.appendingPathComponent("menubar.instance.lock", isDirectory: false).path)
    }

    // The injectable operations exercise errors without touching a live lease.
    static func acquire(at path: String,
                        openFile: (String) -> Int32 = { Darwin.open($0, O_RDWR | O_CREAT | O_CLOEXEC, S_IRUSR | S_IWUSR) },
                        lock: (Int32) -> Int32 = { lockFileDescriptor($0, LOCK_EX | LOCK_NB) },
                        closeFile: (Int32) -> Int32 = { Darwin.close($0) }) -> Acquisition {
        let fd = openFile(path)
        guard fd >= 0 else { return .failed(.open(errno)) }
        guard lock(fd) == 0 else {
            let code = errno // close can change errno; retain the lock outcome first.
            _ = closeFile(fd)
            return code == EWOULDBLOCK || code == EAGAIN ? .busy : .failed(.lock(code))
        }
        return .acquired(MenubarInstanceLease(descriptor: fd))
    }
}
