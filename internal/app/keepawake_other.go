//go:build !windows && !linux && !darwin

package app

func startKeepAwake() (func(), error) { return func() {}, nil }
