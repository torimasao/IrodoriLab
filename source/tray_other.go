//go:build !windows

package main

func startTray(tooltip string, onOpen func(), onStopEngine func(), onExit func()) (func(), bool) {
	return func() {}, false
}
