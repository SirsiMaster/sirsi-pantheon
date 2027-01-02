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
    static let settle: TimeInterval = 600
    let launched: ExecutableIdentity?
    let launchedAt: TimeInterval
    private var previous: ExecutableIdentity?

    init(launched: ExecutableIdentity?, uptime: TimeInterval = ProcessInfo.processInfo.systemUptime) {
        self.launched = launched
        launchedAt = uptime
    }

    // Another file, seen unchanged on two checks in a row, while idle, and not
    // in the first ten minutes. A missing or half-written file never counts.
    mutating func shouldRestart(now: ExecutableIdentity?, idle: Bool,
                                uptime: TimeInterval = ProcessInfo.processInfo.systemUptime) -> Bool {
        let stable = now != nil && now == previous
        previous = now
        guard stable, idle, uptime - launchedAt >= Self.settle, let launched else { return false }
        return now != launched
    }
}

// Exits with a failing status so launchd relaunches the job: both menu bar
// plists restart after that, one of them not after a clean exit.
enum SelfRestart {
    static let labels: Set<String> = ["ai.sirsi.pantheon", "ai.sirsi.pantheon-menubar"]
    static let status: Int32 = 75 // EX_TEMPFAIL
    static var quietFlag: URL {
        FileManager.default.urls(for: .applicationSupportDirectory, in: .userDomainMask)[0]
            .appendingPathComponent("Sirsi/Pantheon/menubar.quiet-start")
    }

    // A copy opened any other way has nothing to relaunch it, so it stays. No
    // flag means no restart: the relaunch would take the owner's focus.
    @MainActor static func perform(label: String?, flag: URL, idle: () -> Bool, exit: (Int32) -> Void) {
        guard let label, labels.contains(label), (try? Data().write(to: flag)) != nil else { return }
        guard idle() else {
            try? FileManager.default.removeItem(at: flag)
            return
        }
        exit(status)
    }

    // Consumes the flag. Only a fresh one keeps the window closed.
    static func startsQuietly(flag: URL, now: Date = Date()) -> Bool {
        guard let written = (try? FileManager.default.attributesOfItem(atPath: flag.path))?[.modificationDate] as? Date,
              (try? FileManager.default.removeItem(at: flag)) != nil else { return false }
        return now.timeIntervalSince(written) < UpdateWatch.settle
    }
}

// The owner's `sirsi menubar quarantine`. Exit 0, so a job that restarts only
// after a failure stays off.
func quarantineExitStatus(home: String) -> Int32? {
    FileManager.default.fileExists(atPath: home + "/.sirsi/menubar-quarantine") ? 0 : nil
}

// Any command this app started and has not reaped, whoever started it.
func hasChildProcess(list: (pid_t, UnsafeMutableRawPointer?, Int32) -> Int32 = proc_listchildpids) -> Bool {
    var pids = [pid_t](repeating: 0, count: 64)
    // libproc can return zero for either no children or an error. Clear errno
    // immediately before the call and keep unknown outcomes busy.
    let (count, code) = pids.withUnsafeMutableBytes { buffer in
        let pid = getpid()
        errno = 0
        let count = list(pid, buffer.baseAddress, Int32(buffer.count))
        return (count, errno)
    }
    return count != 0 || code != 0 || pids.contains { $0 != 0 }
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
