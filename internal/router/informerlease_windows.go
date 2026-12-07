//go:build windows

package router

import (
	"errors"
	"os"
)

func openInformerStatus(path string) (*os.File, error) { return os.Open(path) }

func acquireInformerLease() (func(), error) {
	return nil, errors.New("informer lease is not supported on windows")
}

func acquireInformerSubscription(string, string) (func(), error) {
	return nil, errors.New("informer subscription lease is not supported on windows")
}
func acquireInformerLane(string) (func(), error) {
	return nil, errors.New("informer lane lease is not supported on windows")
}
func informerSubscriptionActive(string, string, string) (bool, error) {
	return false, errors.New("informer subscription lease is not supported on windows")
}
