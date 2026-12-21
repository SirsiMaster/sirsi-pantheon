import AppKit
import Darwin
import Foundation

@_silgen_name("flock") func fileLock(_ fd: Int32, _ op: Int32) -> Int32

// A disposable executable, never the Pantheon application. The open descriptor
// is intentionally retained until kernel process teardown on successful quit.
final class Delegate: NSObject, NSApplicationDelegate {
    let mode: String
    let path: String
    var fd: Int32 = -1
    init(_ mode: String, _ path: String) { self.mode = mode; self.path = path }
    func emit(_ message: String) { FileHandle.standardOutput.write(Data((message + "\n").utf8)) }
    func applicationDidFinishLaunching(_ notification: Notification) {
        fd = open(path, O_RDWR | O_CREAT, 0o600)
        guard fd >= 0, fileLock(fd, LOCK_EX | LOCK_NB) == 0 else { emit("lock-error"); exit(2) }
        emit("locked")
        DispatchQueue.global().async {
            while let line = readLine() {
                DispatchQueue.main.async {
                    switch line {
                    case "terminate": NSApp.terminate(nil)
                    case "quit": exit(0)
                    default: self.emit("unknown")
                    }
                }
            }
        }
    }
    func applicationShouldTerminate(_ sender: NSApplication) -> NSApplication.TerminateReply {
        emit("should-terminate")
        switch mode {
        case "cancel":
            // Termination was refused: release the operation fence and stay alive.
            _ = fileLock(fd, LOCK_UN); _ = close(fd); fd = -1
            emit("canceled")
            return .terminateCancel
        case "delay":
            emit("delayed")
            let timer = Timer(timeInterval: 2, repeats: false) { _ in
                self.emit("reply-allow")
                NSApp.reply(toApplicationShouldTerminate: true)
            }
            RunLoop.main.add(timer, forMode: .common)
            RunLoop.main.add(timer, forMode: .modalPanel)
            return .terminateLater
        default: return .terminateNow
        }
    }
    func applicationWillTerminate(_ notification: Notification) {
        emit("will-terminate")
        // Let the other process attempt its lock while termination is in progress.
        sleep(1)
    }
}

guard CommandLine.arguments.count == 3 else { exit(2) }
let app = NSApplication.shared
let delegate = Delegate(CommandLine.arguments[1], CommandLine.arguments[2])
app.delegate = delegate
app.setActivationPolicy(.prohibited)
app.run()
