//go:build !darwin && !linux

package guard

// processStartToken has no implementation off darwin/linux, so nothing can be
// registered or signalled there: no identity, no consent.
func processStartToken(int) (string, bool) { return "", false }
