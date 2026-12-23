import AppKit
import Darwin

// The same idea as router.WatchOwnExecutable: notice that the installer put
// another file at this app's own path.
struct ExecutableIdentity: Equatable {
    let device: Int64
    let inode: UInt64
    let size: Int64
    let modified: Int64
    let modifiedNanos: Int

    init?(path: String) {
        var s = stat()
        guard stat(path, &s) == 0, s.st_mode & S_IFMT == S_IFREG, s.st_mode & 0o111 != 0 else { return nil }
        device = Int64(s.st_dev)
        inode = UInt64(s.st_ino)
        size = Int64(s.st_size)
        modified = Int64(s.st_mtimespec.tv_sec)
        modifiedNanos = s.st_mtimespec.tv_nsec
    }
}

struct UpdateWatch {
    let launched: ExecutableIdentity?
    private var previous: ExecutableIdentity?
    private var fired = false

    init(launched: ExecutableIdentity?) { self.launched = launched }

    // True once: another file, seen unchanged on two checks in a row, while
    // idle. A missing or half-written file never counts.
    mutating func shouldRestart(now: ExecutableIdentity?, idle: Bool) -> Bool {
        let stable = now != nil && now == previous
        previous = now
        guard !fired, stable, idle, let launched, now != launched else { return false }
        fired = true
        return true
    }
}

// Any command this app started and has not reaped, whoever started it.
func hasChildProcess() -> Bool {
    var pids = [pid_t](repeating: 0, count: 64)
    _ = proc_listchildpids(getpid(), &pids, Int32(pids.count * MemoryLayout<pid_t>.size))
    return pids.contains { $0 != 0 }
}

// SwiftUI text inputs are NSTextField/NSTextView underneath, and keep their
// words while the window is closed.
// ponytail: sees only mounted views; SwiftUI already drops the text of
// unmounted ones. Any non-empty field, search boxes included, holds the restart.
@MainActor func holdsTypedText(_ view: NSView) -> Bool {
    if let field = view as? NSTextField, field.isEditable, !field.stringValue.isEmpty { return true }
    if let text = view as? NSTextView, text.isEditable, !text.string.isEmpty { return true }
    return view.subviews.contains(where: holdsTypedText)
}
