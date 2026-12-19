// Package router — buildrulessweep.go
//
// Seam for the daily `build-rules` supervisor duty: a read-only sweep of the
// merged commits on every repo under the dev folder (internal/maat/buildrules,
// warn only, evidence to the local file). Injected from cmd/sirsi (Rule A16)
// and inert by default, same shape as spotlight-markers, so the duty table
// never walks a real dev folder in tests or library use.
package router

import "sync"

var (
	buildRulesSweepMu sync.RWMutex
	buildRulesSweepFn = func(_, _ string) error { return nil }
)

func getBuildRulesSweepFn() func(string, string) error {
	buildRulesSweepMu.RLock()
	defer buildRulesSweepMu.RUnlock()
	return buildRulesSweepFn
}

// SetBuildRulesSweepFn installs the sweep the build-rules duty runs (wired from cmd/sirsi).
func SetBuildRulesSweepFn(fn func(routerRoot, repoRoot string) error) {
	buildRulesSweepMu.Lock()
	defer buildRulesSweepMu.Unlock()
	if fn != nil {
		buildRulesSweepFn = fn
	}
}
