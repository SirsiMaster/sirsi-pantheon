package verdict

import "strings"

// Native is an owning tool's own clean command for its cache. Asking the
// tool to clean itself is the "question to the owning application": it knows
// what it still needs, and Busy names the processes that mean "not now".
type Native struct {
	Path    string // "~/..." root the command cleans
	Command string
	Busy    string // pgrep -f pattern; a match defers the clean
}

var natives = []Native{
	{"~/go/pkg/mod", "go clean -modcache", `go (build|test|run|vet|mod|generate)`},
	{"~/Library/Caches/go-build", "go clean -cache", `go (build|test|run|vet|generate)`},
	{"~/.npm", "npm cache clean --force", `npm (install|ci|run|exec|update)`},
	{"~/Library/pnpm", "pnpm store prune", `pnpm (install|add|run|update)`},
	{"~/Library/Caches/Homebrew", "brew cleanup -s", `brew (install|upgrade|update|reinstall)`},
}

// NativeFor returns the tool command that cleans norm, when norm is a
// tool-managed cache root or inside one.
func NativeFor(norm string) (Native, bool) {
	for _, n := range natives {
		if norm == n.Path || strings.HasPrefix(norm, n.Path+"/") {
			return n, true
		}
	}
	return Native{}, false
}

// Natives lists every known tool cleaner.
func Natives() []Native { return append([]Native(nil), natives...) }
