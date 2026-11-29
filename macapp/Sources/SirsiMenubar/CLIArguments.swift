import Foundation

enum SnapshotAppearance: Equatable {
    case light
    case dark
}

enum MenubarCommand: Equatable {
    case launch
    case open(PantheonWorkspace)
    case help
    case versionJSON
    case snapshot(directory: String, width: Double, appearance: SnapshotAppearance)
}

enum MenubarCommandError: Error, Equatable {
    case unknownFlag(String)
    case duplicateFlag(String)
    case versionRequiresJSON
    case snapshotRequiresDirectory
    case widthRequiresPositiveFiniteNumber
    case appearanceRequiresValue
    case snapshotRequired(String)
    case openRequiresWorkspace

    var message: String {
        switch self {
        case .openRequiresWorkspace:
            return "--open requires one workspace: " + PantheonWorkspace.allCases.map(\.rawValue).joined(separator: ", ")
        case let .unknownFlag(flag): return "unknown flag \(flag)"
        case let .duplicateFlag(flag): return "duplicate flag \(flag)"
        case .versionRequiresJSON: return "version requires --json"
        case .snapshotRequiresDirectory: return "--snapshot requires a directory"
        case .widthRequiresPositiveFiniteNumber: return "--width requires a positive finite number"
        case .appearanceRequiresValue: return "--appearance requires light or dark"
        case let .snapshotRequired(flag): return "\(flag) requires --snapshot"
        }
    }
}

enum MenubarCommandParser {
    static let usage = """
    Usage: SirsiMenubar [--snapshot <dir> [--width <pt>] [--appearance light|dark]]
           SirsiMenubar version --json
           SirsiMenubar --open <workspace>    (also: open sirsi-pantheon://open/<workspace>)

    With no arguments, opens the Pantheon desktop workspace and its menu-bar companion.

      --snapshot <dir>          render the popover's key screens to PNGs and exit
      --width <pt>              snapshot width in points (default 380)
      --appearance light|dark   snapshot appearance (default dark)
      version --json            print this app's stamped identity without launching
      -h, --help                print this message and exit
    """

    static func parse(_ argv: [String]) throws -> MenubarCommand {
        let arguments = Array(argv.dropFirst())
        if arguments.first == "version" {
            guard arguments == ["version", "--json"] else {
                throw MenubarCommandError.versionRequiresJSON
            }
            return .versionJSON
        }
        if arguments.first == "--open" {
            guard arguments.count == 2, let workspace = PantheonWorkspace(deepLink: arguments[1]) else {
                throw MenubarCommandError.openRequiresWorkspace
            }
            return .open(workspace)
        }
        let knownFlags: Set<String> = ["--snapshot", "--width", "--appearance"]
        let flags = arguments.filter { $0.hasPrefix("-") }

        if flags.contains("--help") || flags.contains("-h") {
            return .help
        }
        if let unknown = flags.first(where: { !knownFlags.contains($0) }) {
            throw MenubarCommandError.unknownFlag(unknown)
        }
        for flag in knownFlags where flags.filter({ $0 == flag }).count > 1 {
            throw MenubarCommandError.duplicateFlag(flag)
        }

        guard let snapshotIndex = arguments.firstIndex(of: "--snapshot") else {
            if let orphan = flags.first {
                throw MenubarCommandError.snapshotRequired(orphan)
            }
            return .launch
        }
        guard snapshotIndex + 1 < arguments.count, !arguments[snapshotIndex + 1].hasPrefix("-") else {
            throw MenubarCommandError.snapshotRequiresDirectory
        }

        var width = 380.0
        if let widthIndex = arguments.firstIndex(of: "--width") {
            guard widthIndex + 1 < arguments.count,
                  let value = Double(arguments[widthIndex + 1]),
                  value.isFinite,
                  value > 0 else {
                throw MenubarCommandError.widthRequiresPositiveFiniteNumber
            }
            width = value
        }

        var appearance: SnapshotAppearance = .dark
        if let appearanceIndex = arguments.firstIndex(of: "--appearance") {
            guard appearanceIndex + 1 < arguments.count else {
                throw MenubarCommandError.appearanceRequiresValue
            }
            switch arguments[appearanceIndex + 1] {
            case "light": appearance = .light
            case "dark": appearance = .dark
            default: throw MenubarCommandError.appearanceRequiresValue
            }
        }

        return .snapshot(directory: arguments[snapshotIndex + 1], width: width, appearance: appearance)
    }
}
