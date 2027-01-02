import Darwin
import Foundation
import CryptoKit

// New writers never modify the legacy file. All cooperating writers lock the
// same private directory before reading or replacing its bounded snapshot.
struct ActivityPrivateStore {
    enum Failure: Error { case unsafePath, corrupt, entryTooLarge, snapshotTooLarge, busy, conflict, expired, replaced, io(Int32), path(String, Int32), uncertain }
    struct Receipt: Codable { let id: UUID; let digest: String }
    struct Snapshot: Codable {
        var version = 1
        var epoch = UUID()
        var entries: [ActivityEntry] = []
        var receipts: [Receipt] = []
    }
    struct Operations {
        var sync: (Int32) -> Int32 = { fsync($0) }
        var afterRename: () -> Void = {}
    }
    let legacyURL: URL
    var operations = Operations()
    var maxEntries = 200
    var maxReceipts = 4096
    private let maxBytes: Int
    private let name = "history.json"

    init(legacyURL: URL, operations: Operations = Operations(), maxEntries: Int = 200, maxReceipts: Int = 4096,
         maxBytes: Int = 20 * 1024 * 1024) {
        self.legacyURL = legacyURL
        self.operations = operations
        self.maxEntries = maxEntries
        self.maxReceipts = maxReceipts
        self.maxBytes = maxBytes
    }

    // Open each ancestor without following symlinks. Missing directories are
    // created relative to the pinned parent, not through a second pathname.
    private func directory() throws -> ([Int32], [String]) {
        let path = (legacyURL.path as NSString).deletingLastPathComponent + "/activity-v2"
        let parts = path.split(separator: "/").map(String.init)
        let root = open("/", O_RDONLY | O_DIRECTORY | O_NOFOLLOW | O_CLOEXEC)
        guard root >= 0 else { throw Failure.io(errno) }
        var descriptors = [root]
        do {
            for part in parts {
                let fd = descriptors[descriptors.count - 1]
                guard part != ".", part != ".." else { throw Failure.unsafePath }
                var next = openat(fd, part, O_RDONLY | O_DIRECTORY | O_NOFOLLOW | O_CLOEXEC)
                if next < 0 && errno == ENOENT {
                    let made = mkdirat(fd, part, 0o700)
                    if made != 0 && errno != EEXIST { throw Failure.io(errno) }
                    if made == 0 && fsync(fd) != 0 { throw Failure.io(errno) }
                    next = openat(fd, part, O_RDONLY | O_DIRECTORY | O_NOFOLLOW | O_CLOEXEC)
                }
                guard next >= 0 else { throw Failure.path(path + ":" + part, errno) }
                var actual = stat(), named = stat()
                guard fstat(next, &actual) == 0,
                      fstatat(fd, part, &named, AT_SYMLINK_NOFOLLOW) == 0,
                      actual.st_dev == named.st_dev, actual.st_ino == named.st_ino,
                      (actual.st_uid == 0 || actual.st_uid == geteuid()),
                      (actual.st_mode & 0o022 == 0 || (actual.st_uid == 0 && actual.st_mode & 0o1000 != 0)) else {
                    close(next); throw Failure.unsafePath
                }
                descriptors.append(next)
            }
            var st = stat()
            let fd = descriptors[descriptors.count - 1]
            guard fstat(fd, &st) == 0, st.st_uid == geteuid(), st.st_mode & 0o077 == 0, noACL(fd) else { throw Failure.unsafePath }
            return (descriptors, parts)
        } catch { for descriptor in descriptors { close(descriptor) }; throw error }
    }

    private func noACL(_ fd: Int32) -> Bool {
        errno = 0
        guard let acl = acl_get_fd_np(fd, ACL_TYPE_EXTENDED) else { return errno == ENOENT }
        acl_free(UnsafeMutableRawPointer(acl))
        return false
    }

    private func locked<T>(_ body: (Int32) throws -> T) throws -> T {
        let (descriptors, parts) = try directory()
        defer { for descriptor in descriptors { close(descriptor) } }
        let dir = descriptors[descriptors.count - 1]
        guard flock(dir, LOCK_EX | LOCK_NB) == 0 else { throw Failure.busy }
        defer { flock(dir, LOCK_UN) }
        try initialize(dir)
        let result = try body(dir)
        for (index, part) in parts.enumerated() {
            var actual = stat(), named = stat()
            guard fstat(descriptors[index + 1], &actual) == 0,
                  fstatat(descriptors[index], part, &named, AT_SYMLINK_NOFOLLOW) == 0,
                  actual.st_dev == named.st_dev, actual.st_ino == named.st_ino else { throw Failure.replaced }
        }
        return result
    }

    // The marker is written before the initial snapshot. A crash between them
    // fails closed rather than treating a lost store as a new empty history.
    private func initialize(_ dir: Int32) throws {
        let marker = ".initialized-v1"
        let existing = openat(dir, marker, O_RDONLY | O_NONBLOCK | O_NOFOLLOW | O_CLOEXEC)
        if existing >= 0 {
            defer { close(existing) }
            var st = stat()
            guard fstat(existing, &st) == 0, st.st_mode & S_IFMT == S_IFREG,
                  st.st_uid == geteuid(), st.st_mode & 0o077 == 0, st.st_nlink == 1,
                  noACL(existing) else { throw Failure.unsafePath }
            return
        }
        guard errno == ENOENT else { throw Failure.io(errno) }
        var named = stat()
        guard fstatat(dir, name, &named, AT_SYMLINK_NOFOLLOW) != 0, errno == ENOENT else { throw Failure.corrupt }
        let markerFD = openat(dir, marker, O_WRONLY | O_CREAT | O_EXCL | O_NOFOLLOW | O_CLOEXEC, 0o600)
        guard markerFD >= 0 else { throw Failure.io(errno) }
        defer { close(markerFD) }
        guard noACL(markerFD), fsync(markerFD) == 0, fsync(dir) == 0 else { throw Failure.uncertain }
        let initial = try JSONEncoder().encode(Snapshot())
        let fd = openat(dir, name, O_WRONLY | O_CREAT | O_EXCL | O_NOFOLLOW | O_CLOEXEC, 0o600)
        guard fd >= 0 else { throw Failure.io(errno) }
        defer { close(fd) }
        guard noACL(fd) else { throw Failure.unsafePath }
        let count = initial.withUnsafeBytes { Darwin.write(fd, $0.baseAddress, $0.count) }
        guard count == initial.count, fsync(fd) == 0, fsync(dir) == 0 else { throw Failure.uncertain }
    }

    private func read(_ dir: Int32) throws -> Snapshot {
        let fd = openat(dir, name, O_RDONLY | O_NOFOLLOW | O_NONBLOCK | O_CLOEXEC)
        if fd < 0 { if errno == ENOENT { throw Failure.corrupt }; throw Failure.io(errno) }
        let handle = FileHandle(fileDescriptor: fd, closeOnDealloc: true)
        var st = stat()
        guard fstat(fd, &st) == 0, st.st_mode & S_IFMT == S_IFREG, st.st_uid == geteuid(),
              st.st_mode & 0o077 == 0, st.st_nlink == 1, st.st_size >= 0, st.st_size <= maxBytes,
              noACL(fd) else { throw Failure.unsafePath }
        var data = Data()
        while data.count <= maxBytes {
            let part = try handle.read(upToCount: min(65536, maxBytes + 1 - data.count)) ?? Data()
            if part.isEmpty { break }
            data.append(part)
        }
        guard data.count <= maxBytes, let state = try? JSONDecoder().decode(Snapshot.self, from: data), state.version == 1,
              state.entries.count <= maxEntries, state.receipts.count <= maxReceipts,
              Set(state.receipts.map(\.id)).count == state.receipts.count,
              Set(state.entries.map(\.id)).count == state.entries.count else { throw Failure.corrupt }
        return state
    }

    func load() throws -> [ActivityEntry] { try locked { try read($0).entries } }
    func ticket() throws -> UUID { try locked { try read($0).epoch } }

    private func removeAbandonedStage(_ dir: Int32, name: String) throws {
        let fd = openat(dir, name, O_RDONLY | O_NONBLOCK | O_NOFOLLOW | O_CLOEXEC)
        if fd < 0 { if errno == ENOENT { return }; throw Failure.io(errno) }
        defer { close(fd) }
        var actual = stat(), named = stat()
        guard fstat(fd, &actual) == 0, actual.st_mode & S_IFMT == S_IFREG,
              actual.st_uid == geteuid(), actual.st_mode & 0o077 == 0, actual.st_nlink == 1, noACL(fd),
              fstatat(dir, name, &named, AT_SYMLINK_NOFOLLOW) == 0,
              actual.st_dev == named.st_dev, actual.st_ino == named.st_ino else { throw Failure.unsafePath }
        guard unlinkat(dir, name, 0) == 0, fsync(dir) == 0 else { throw Failure.io(errno) }
    }

    // Epoch rotation bounds receipts. Retrying a ticket from an older epoch is
    // refused unless its exact row remains visible: absence is not proof.
    func save(_ entry: ActivityEntry, ticket: UUID) throws -> [ActivityEntry] {
        guard entry.title.utf8.count <= 4096, entry.command.utf8.count <= 8192,
              entry.result.utf8.count <= 65536 else { throw Failure.entryTooLarge }
        return try locked { dir in
            var state = try read(dir)
            let encoder = JSONEncoder(); encoder.outputFormatting = [.sortedKeys]
            let bytes = try encoder.encode(entry)
            let digest = SHA256.hash(data: bytes).map { String(format: "%02x", $0) }.joined()
            if let existing = state.entries.first(where: { $0.id == entry.id }) {
                guard try encoder.encode(existing) == bytes else { throw Failure.conflict }
                guard operations.sync(dir) == 0 else { throw Failure.uncertain }
                return state.entries
            }
            if let prior = state.receipts.first(where: { $0.id == entry.id }) {
                guard prior.digest == digest else { throw Failure.conflict }
                // Re-sync the directory before considering an uncertain rename resolved.
                guard operations.sync(dir) == 0 else { throw Failure.uncertain }
                return state.entries
            }
            guard state.epoch == ticket else { throw Failure.expired }
            if state.receipts.count >= maxReceipts {
                state.epoch = UUID()
                state.receipts.removeAll()
            }
            state.entries.append(entry)
            if state.entries.count > maxEntries { state.entries.removeFirst(state.entries.count - maxEntries) }
            state.receipts.append(Receipt(id: entry.id, digest: digest))
            let data = try encoder.encode(state)
            guard data.count <= maxBytes else { throw Failure.snapshotTooLarge }
            let temp = ".history.tmp"
            try removeAbandonedStage(dir, name: temp)
            let fd = openat(dir, temp, O_WRONLY | O_CREAT | O_EXCL | O_NOFOLLOW | O_CLOEXEC, 0o600)
            guard fd >= 0 else { throw Failure.io(errno) }
            var openFD = true
            defer { if openFD { close(fd) }; unlinkat(dir, temp, 0) }
            guard noACL(fd) else { throw Failure.unsafePath }
            try data.withUnsafeBytes { buffer in
                guard let base = buffer.baseAddress else { return }
                var offset = 0
                while offset < buffer.count {
                    let n = Darwin.write(fd, base.advanced(by: offset), buffer.count - offset)
                    if n < 0 && errno == EINTR { continue }
                    guard n > 0 else { throw Failure.io(errno) }
                    offset += n
                }
            }
            guard operations.sync(fd) == 0 else { throw Failure.io(errno) }
            let closed = close(fd); openFD = false
            guard closed == 0 else { throw Failure.io(errno) }
            guard renameat(dir, temp, dir, name) == 0 else { throw Failure.io(errno) }
            operations.afterRename()
            guard operations.sync(dir) == 0 else { throw Failure.uncertain }
            return state.entries
        }
    }
}
