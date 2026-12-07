//go:build windows

package router

import "errors"

func acquireInformerLease() (func(), error) {
	return nil, errors.New("informer lease is not supported on windows")
}
