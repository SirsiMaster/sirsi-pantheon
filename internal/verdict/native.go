package verdict

import "strings"

// Native identifies a tool-managed path and processes that mean "not now".
// Command is reference metadata only; its scope is not established by Weigh.
type Native struct {
	Path    string // known path, not a verified command scope
	Command string
	Busy    string // pgrep -f pattern; a match defers the clean
}

var natives = []Native{
	{"~/Library/Caches/go-build", "go clean -cache", `go (build|test|run|vet|generate)`},
	{"~/.npm", "npm cache clean --force", `npm (install|ci|run|exec|update)`},
	{"~/Library/pnpm", "pnpm store prune", `pnpm (install|add|run|update)`},
	{"~/Library/Caches/Homebrew", "brew cleanup -s", `brew (install|upgrade|update|reinstall)`},
}

// NativeFor identifies a known tool-managed path, not authorization to run its command.
func NativeFor(norm string) (Native, bool) {
	for _, n := range natives {
		if strings.EqualFold(norm, n.Path) || (len(norm) > len(n.Path) && strings.EqualFold(norm[:len(n.Path)], n.Path) && norm[len(n.Path)] == '/') {
			return n, true
		}
	}
	return Native{}, false
}

// Natives lists every known tool cleaner.
func Natives() []Native { return append([]Native(nil), natives...) }
