//go:build !unix

package routerstore

// relayImageStat reports "cannot identify" off unix, so the self-refresh never acts.
func relayImageStat(string) (relayImage, bool, bool) { return relayImage{}, false, false }
