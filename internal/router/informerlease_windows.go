//go:build windows

package router

import "errors"

func acquireInformerLease() (func(), error) {
	return nil, errors.New("informer lease is not supported on windows")
}

func acquireInformerSubscription(string) (func(), error) {
	return nil, errors.New("informer subscription lease is not supported on windows")
}
func informerSubscriptionActive(string, string) (bool, error) {
	return false, errors.New("informer subscription lease is not supported on windows")
}
