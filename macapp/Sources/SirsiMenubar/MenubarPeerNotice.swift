import Foundation

// Observation is best effort; a missing notice does not prove no peers exist.
enum MenubarPeerNotice {
    static func report(observe: () -> Int, write: (String) -> Void) {
        guard observe() > 0 else { return }
        write("Another possible Pantheon surface was observed and left running. Peer detection may be incomplete.")
    }
}
