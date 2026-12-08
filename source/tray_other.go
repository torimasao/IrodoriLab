//go:build !windows

package main

func activateExistingTrayInstance(instanceKey string) bool {
	return false
}

func startTray(instanceKey, tooltip string, onOpen func(), onStopEngine func(), onExit func()) (func(), bool) {
	return func() {}, false
}
