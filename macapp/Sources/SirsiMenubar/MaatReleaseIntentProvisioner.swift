import Darwin
import Foundation

// Establishes the local intent-store paths once. The caller must retain and
// protect the base directory (including ACLs); deleting all setup authority is
// indistinguishable from a first installation.
struct MaatReleaseIntentProvisioner {
    struct Paths { let directory: URL; let anchor: URL; let createdNow: Bool }
    struct Operations { var sync: (Int32) -> Int32 = { Darwin.fsync($0) } }
    enum Failure: Error { case unsafeBase, incompleteSetup, invalidObject, io(String, Int32) }
    private struct Binding: Codable {
        let schema: Int
        let generation: String
        let anchorDevice: Int64
        let anchorInode: UInt64
        let directoryDevice: Int64
        let directoryInode: UInt64
    }
    private let base: URL
    private let operations: Operations
    private let anchorName = "maat-release-ui-anchor-v1"
    private let directoryName = "maat-release-ui-intents-v1"
    private let markerName = ".maat-release-ui-setup-v1"
    private let generationName = ".maat-release-ui-setup-id-v1"
    private let maxBytes = 4096

    init(base: URL, operations: Operations = Operations()) { self.base = base.standardizedFileURL; self.operations = operations }

    // Use the effective account's directory, not a mutable HOME environment
    // override, so restart addresses the same retained intent namespace.
    static func forCurrentAccount() throws -> Paths {
        guard let account = getpwuid(geteuid()), let home = account.pointee.pw_dir else { throw Failure.unsafeBase }
        return try provisionInHome(URL(fileURLWithPath: String(cString: home), isDirectory: true))
    }

    static func existingForCurrentAccount() throws -> Paths? {
        guard let account = getpwuid(geteuid()), let home = account.pointee.pw_dir else { throw Failure.unsafeBase }
        let base = URL(fileURLWithPath: String(cString: home), isDirectory: true).standardizedFileURL.resolvingSymlinksInPath().appendingPathComponent(".sirsi", isDirectory: true)
        return try MaatReleaseIntentProvisioner(base: base).existing()
    }

    static func provisionInHome(_ home: URL) throws -> Paths {
        let canonical = home.standardizedFileURL.resolvingSymlinksInPath()
        let fd = Darwin.open(canonical.path, O_RDONLY | O_DIRECTORY | O_NOFOLLOW | O_CLOEXEC)
        guard fd >= 0 else { throw Failure.io("open account home", errno) }
        defer { Darwin.close(fd) }
        var homeStat = stat()
        guard fstat(fd, &homeStat) == 0, homeStat.st_uid == geteuid(), homeStat.st_mode & 0o022 == 0 else { throw Failure.unsafeBase }
        if mkdirat(fd, ".sirsi", mode_t(0o700)) != 0 && errno != EEXIST { throw Failure.io("create state directory", errno) }
        let state = openat(fd, ".sirsi", O_RDONLY | O_DIRECTORY | O_NOFOLLOW | O_CLOEXEC)
        guard state >= 0 else { throw Failure.unsafeBase }
        defer { Darwin.close(state) }
        var opened = stat(), named = stat()
        guard fstat(state, &opened) == 0, fstatat(fd, ".sirsi", &named, AT_SYMLINK_NOFOLLOW) == 0,
              opened.st_uid == geteuid(), opened.st_mode & 0o022 == 0,
              opened.st_dev == named.st_dev, opened.st_ino == named.st_ino,
              Darwin.fsync(state) == 0, Darwin.fsync(fd) == 0 else { throw Failure.unsafeBase }
        let paths = try MaatReleaseIntentProvisioner(base: canonical.appendingPathComponent(".sirsi", isDirectory: true)).provision()
        guard fstatat(fd, ".sirsi", &named, AT_SYMLINK_NOFOLLOW) == 0,
              opened.st_dev == named.st_dev, opened.st_ino == named.st_ino else { throw Failure.unsafeBase }
        return paths
    }

    func provision() throws -> Paths {
        guard let paths = try inspect(create: true) else { throw Failure.incompleteSetup }
        return paths
    }

    // Discovery never creates or syncs setup. An absent clean setup is distinct
    // from a partial or damaged one, which remains an error.
    func existing() throws -> Paths? { try inspect(create: false) }

    private func inspect(create: Bool) throws -> Paths? {
        let fd = Darwin.open(base.path, O_RDONLY | O_DIRECTORY | O_NOFOLLOW | O_CLOEXEC)
        guard fd >= 0 else { if !create && errno == ENOENT { return nil }; throw Failure.io("open base", errno) }
        defer { Darwin.close(fd) }
        guard flock(fd, LOCK_EX | LOCK_NB) == 0 else { throw Failure.io("lock base", errno) }
        defer { _ = flock(fd, LOCK_UN) }
        try verifyBase(fd)
        let anchor = try object(fd, name: anchorName)
        let directory = try object(fd, name: directoryName)
        let marker = try object(fd, name: markerName)
        let createdNow = marker == nil && create
        if marker == nil {
            guard anchor == nil, directory == nil else { throw Failure.incompleteSetup }
            if !create { return nil }
            let a = openat(fd, anchorName, O_RDWR | O_CREAT | O_EXCL | O_NOFOLLOW | O_CLOEXEC, mode_t(0o600))
            guard a >= 0 else { throw Failure.io("create anchor", errno) }
            defer { Darwin.close(a) }
            guard mkdirat(fd, directoryName, mode_t(0o700)) == 0 else { throw Failure.incompleteSetup }
            let d = openat(fd, directoryName, O_RDONLY | O_DIRECTORY | O_NOFOLLOW | O_CLOEXEC)
            guard d >= 0 else { throw Failure.incompleteSetup }
            defer { Darwin.close(d) }
            var ast = stat(), dst = stat()
            guard fstat(a, &ast) == 0, fstat(d, &dst) == 0, privateRegular(ast), privateDirectory(dst) else { throw Failure.incompleteSetup }
            let binding = Binding(schema: 1, generation: UUID().uuidString.lowercased(), anchorDevice: Int64(ast.st_dev), anchorInode: ast.st_ino, directoryDevice: Int64(dst.st_dev), directoryInode: dst.st_ino)
            let bytes = try JSONEncoder().encode(binding)
            let g = openat(d, generationName, O_WRONLY | O_CREAT | O_EXCL | O_NOFOLLOW | O_CLOEXEC, mode_t(0o600))
            guard g >= 0 else { throw Failure.incompleteSetup }
            let gCount = bytes.withUnsafeBytes { Darwin.write(g, $0.baseAddress, $0.count) }
            let gSync = operations.sync(g), gClose = Darwin.close(g)
            guard gCount == bytes.count, gSync == 0, gClose == 0, operations.sync(a) == 0, operations.sync(d) == 0, operations.sync(fd) == 0 else { throw Failure.incompleteSetup }
            let m = openat(fd, markerName, O_WRONLY | O_CREAT | O_EXCL | O_NOFOLLOW | O_CLOEXEC, mode_t(0o600))
            guard m >= 0 else { throw Failure.incompleteSetup }
            let written = bytes.withUnsafeBytes { Darwin.write(m, $0.baseAddress, $0.count) }
            let syncMarker = operations.sync(m), closeMarker = Darwin.close(m)
            guard written == bytes.count, syncMarker == 0, closeMarker == 0, operations.sync(fd) == 0 else { throw Failure.incompleteSetup }
        }
        try verifyBase(fd)
        let a = openat(fd, anchorName, O_RDONLY | O_NONBLOCK | O_NOFOLLOW | O_CLOEXEC)
        guard a >= 0 else { throw Failure.invalidObject }
        defer { Darwin.close(a) }
        let d = openat(fd, directoryName, O_RDONLY | O_DIRECTORY | O_NOFOLLOW | O_CLOEXEC)
        guard d >= 0 else { throw Failure.invalidObject }
        defer { Darwin.close(d) }
        let m = openat(fd, markerName, O_RDONLY | O_NONBLOCK | O_NOFOLLOW | O_CLOEXEC)
        guard m >= 0 else { throw Failure.invalidObject }
        defer { Darwin.close(m) }
        let ast = try verifyNamed(fd, name: anchorName, opened: a, directory: false)
        let dst = try verifyNamed(fd, name: directoryName, opened: d, directory: true)
        _ = try verifyNamed(fd, name: markerName, opened: m, directory: false)
        let markerBytes = try readBounded(m)
        guard let binding = try? JSONDecoder().decode(Binding.self, from: markerBytes), binding.schema == 1,
              let uuid = UUID(uuidString: binding.generation), uuid.uuidString.lowercased() == binding.generation,
              binding.anchorDevice == Int64(ast.st_dev), binding.anchorInode == ast.st_ino,
              binding.directoryDevice == Int64(dst.st_dev), binding.directoryInode == dst.st_ino else { throw Failure.invalidObject }
        let g = openat(d, generationName, O_RDONLY | O_NONBLOCK | O_NOFOLLOW | O_CLOEXEC)
        guard g >= 0 else { throw Failure.invalidObject }
        defer { Darwin.close(g) }
        _ = try verifyNamed(d, name: generationName, opened: g, directory: false)
        guard try readBounded(g) == markerBytes else { throw Failure.invalidObject }
        if create {
            guard operations.sync(m) == 0, operations.sync(g) == 0, operations.sync(a) == 0, operations.sync(d) == 0, operations.sync(fd) == 0 else { throw Failure.io("sync setup", errno) }
        }
        _ = try verifyNamed(fd, name: anchorName, opened: a, directory: false)
        _ = try verifyNamed(fd, name: directoryName, opened: d, directory: true)
        _ = try verifyNamed(fd, name: markerName, opened: m, directory: false)
        _ = try verifyNamed(d, name: generationName, opened: g, directory: false)
        guard try readBounded(m) == markerBytes, try readBounded(g) == markerBytes else { throw Failure.invalidObject }
        try verifyBase(fd)
        return Paths(directory: base.appendingPathComponent(directoryName, isDirectory: true), anchor: base.appendingPathComponent(anchorName), createdNow: createdNow)
    }

    private func readBounded(_ fd: Int32) throws -> Data {
        var value = stat()
        guard fstat(fd, &value) == 0, privateRegular(value), value.st_size > 0, value.st_size <= maxBytes else { throw Failure.invalidObject }
        var bytes = [UInt8](repeating: 0, count: Int(value.st_size))
        let n = bytes.withUnsafeMutableBytes { Darwin.pread(fd, $0.baseAddress, $0.count, 0) }
        guard n == bytes.count else { throw Failure.invalidObject }
        return Data(bytes)
    }
    private func object(_ fd: Int32, name: String) throws -> stat? {
        var value = stat()
        if fstatat(fd, name, &value, AT_SYMLINK_NOFOLLOW) == 0 { return value }
        if errno == ENOENT { return nil }
        throw Failure.io("inspect setup", errno)
    }
    private func privateRegular(_ value: stat) -> Bool {
        value.st_mode & mode_t(S_IFMT) == mode_t(S_IFREG) && value.st_uid == geteuid() && value.st_mode & 0o077 == 0 && value.st_nlink == 1
    }
    private func privateDirectory(_ value: stat) -> Bool {
        value.st_mode & mode_t(S_IFMT) == mode_t(S_IFDIR) && value.st_uid == geteuid() && value.st_mode & 0o077 == 0
    }
    private func verifyNamed(_ parent: Int32, name: String, opened: Int32, directory: Bool) throws -> stat {
        var actual = stat(), named = stat()
        guard fstat(opened, &actual) == 0, fstatat(parent, name, &named, AT_SYMLINK_NOFOLLOW) == 0,
              actual.st_dev == named.st_dev, actual.st_ino == named.st_ino,
              directory ? privateDirectory(actual) : privateRegular(actual) else { throw Failure.invalidObject }
        return actual
    }
    private func verifyBase(_ fd: Int32) throws {
        var opened = stat(), named = stat()
        guard fstat(fd, &opened) == 0, lstat(base.path, &named) == 0,
              opened.st_mode & mode_t(S_IFMT) == mode_t(S_IFDIR), opened.st_uid == geteuid(), opened.st_mode & 0o022 == 0,
              named.st_mode & mode_t(S_IFMT) == mode_t(S_IFDIR), opened.st_dev == named.st_dev, opened.st_ino == named.st_ino else { throw Failure.unsafeBase }
    }
}
