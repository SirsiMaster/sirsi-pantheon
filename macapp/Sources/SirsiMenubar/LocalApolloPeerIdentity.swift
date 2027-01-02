import Foundation
import Darwin
import Security

/// Identifies the peer of an already-connected Unix socket. The caller must
/// send only on this same descriptor, and must recheck each new connection.
/// A socket pathname is only a discovery hint; the peer must also be the
/// registered service or a direct child of the signed Apollo app.
enum LocalApolloPeerIdentity {
    static let requirement = "anchor apple generic and certificate leaf[subject.OU] = \"9D382WV988\" and identifier \"ai.sirsi.apollo.router\""

    static func auditToken(_ fd: Int32) -> Data? {
        var token = audit_token_t()
        var length = socklen_t(MemoryLayout<audit_token_t>.size)
        let result = withUnsafeMutablePointer(to: &token) {
            getsockopt(fd, SOL_LOCAL, LOCAL_PEERTOKEN, $0, &length)
        }
        guard result == 0, length == MemoryLayout<audit_token_t>.size else { return nil }
        return withUnsafeBytes(of: token) { Data($0) }
    }

    static func verify(_ fd: Int32) -> Bool {
        verify(fd, signature: signedApollo, servicePID: registeredServicePID,
               appChild: { appChild($0, snapshot: processSnapshot, signedParent: signedApolloApp) })
    }

    static func verify(_ fd: Int32, signature: (Data) -> Bool, servicePID: () -> pid_t?, appChild: (pid_t) -> Bool = { _ in false }) -> Bool {
        guard let token = auditToken(fd), signature(token) else { return false }
        var pid: pid_t = 0
        var length = socklen_t(MemoryLayout<pid_t>.size)
        guard getsockopt(fd, SOL_LOCAL, LOCAL_PEERPID, &pid, &length) == 0,
              length == MemoryLayout<pid_t>.size, pid > 1,
              (servicePID() == pid || appChild(pid)),
              auditToken(fd) == token, signature(token) else { return false }
        return true
    }

    struct Snapshot: Equatable {
        let pid: pid_t
        let parent: pid_t
        let uid: uid_t
        let startedSeconds: UInt64
        let startedMicroseconds: UInt64
    }

    static func appChild(_ child: pid_t, snapshot: (pid_t) -> Snapshot?, signedParent: (pid_t) -> Bool) -> Bool {
        guard let firstChild = snapshot(child), firstChild.pid == child,
              firstChild.uid == geteuid(), firstChild.parent > 1,
              let firstParent = snapshot(firstChild.parent), firstParent.pid == firstChild.parent,
              firstParent.uid == geteuid(), signedParent(firstParent.pid),
              snapshot(firstParent.pid) == firstParent, snapshot(child) == firstChild,
              signedParent(firstParent.pid), snapshot(firstParent.pid) == firstParent,
              snapshot(child) == firstChild else { return false }
        return true
    }

    static func processSnapshot(_ pid: pid_t) -> Snapshot? {
        var info = proc_bsdinfo()
        let size = MemoryLayout<proc_bsdinfo>.size
        guard pid > 1, proc_pidinfo(pid, PROC_PIDTBSDINFO, 0, &info, Int32(size)) == size,
              info.pbi_pid == UInt32(pid), info.pbi_start_tvsec > 0 else { return nil }
        return Snapshot(pid: pid, parent: pid_t(info.pbi_ppid), uid: info.pbi_uid,
                        startedSeconds: info.pbi_start_tvsec, startedMicroseconds: info.pbi_start_tvusec)
    }

    private static func signedApolloApp(_ pid: pid_t) -> Bool {
        let attributes = [kSecGuestAttributePid as String: pid] as CFDictionary
        let requirement = "anchor apple generic and certificate leaf[subject.OU] = \"9D382WV988\" and identifier \"ai.sirsi.apollo\""
        var parent: SecCode?, expected: SecRequirement?
        let flags = SecCSFlags(rawValue: 0)
        guard SecCodeCopyGuestWithAttributes(nil, attributes, flags, &parent) == errSecSuccess,
              let parent,
              SecRequirementCreateWithString(requirement as CFString, flags, &expected) == errSecSuccess,
              let expected else { return false }
        return SecCodeCheckValidity(parent, flags, expected) == errSecSuccess
    }

    private static func signedApollo(_ token: Data) -> Bool {
        let attributes = [kSecGuestAttributeAudit as String: token] as CFDictionary
        var peer: SecCode?
        var expected: SecRequirement?
        let flags = SecCSFlags(rawValue: 0)
        guard SecCodeCopyGuestWithAttributes(nil, attributes, flags, &peer) == errSecSuccess,
              let peer,
              SecRequirementCreateWithString(requirement as CFString, flags, &expected) == errSecSuccess,
              let expected else { return false }
        return SecCodeCheckValidity(peer, flags, expected) == errSecSuccess
    }

    // This is the same read-only launchctl lookup used by Apollo's service
    // installer. Unknown, stopped, ambiguous or delayed status fails closed.
    static func parseServicePID(_ output: String) -> pid_t? {
        let values = output.split(separator: "\n").compactMap { line -> pid_t? in
            let text = line.trimmingCharacters(in: .whitespaces)
            guard text.hasPrefix("pid = "), let value = pid_t(text.dropFirst(6)), value > 1 else { return nil }
            return value
        }
        return values.count == 1 ? values[0] : nil
    }

    private static func registeredServicePID() -> pid_t? {
        let command = Process(), pipe = Pipe(), done = DispatchSemaphore(value: 0)
        command.executableURL = URL(fileURLWithPath: "/bin/launchctl")
        command.arguments = ["print", "gui/\(geteuid())/ai.sirsi.apollo.service"]
        command.standardOutput = pipe
        command.standardError = FileHandle.nullDevice
        command.terminationHandler = { _ in done.signal() }
        do { try command.run() } catch { return nil }
        guard done.wait(timeout: .now() + 2) == .success else {
            if command.isRunning { command.terminate() }
            return nil
        }
        guard command.terminationStatus == 0 else { return nil }
        let data = pipe.fileHandleForReading.readDataToEndOfFile()
        guard data.count <= 65536, let output = String(data: data, encoding: .utf8) else { return nil }
        return parseServicePID(output)
    }
}
