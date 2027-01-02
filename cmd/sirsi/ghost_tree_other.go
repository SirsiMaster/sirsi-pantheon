//go:build !darwin && !linux

package main

import "fmt"

func ghostDescendants(string, ghostIdentity, int, func(string) bool) ([]ghostReviewMember, error) {
	return nil, fmt.Errorf("ghost directory review is unsupported on this platform")
}
