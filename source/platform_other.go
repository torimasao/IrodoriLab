//go:build !windows

package main

import (
	"errors"
	"fmt"
	"os"
	"os/exec"
)

func platformProcess(c *exec.Cmd) {}
func openURL(url string) error    { return exec.Command("xdg-open", url).Start() }
func showError(message string)    { fmt.Fprintln(os.Stderr, message) }
func chooseFile(kind string) (string, error) {
	return "", errors.New("Native file picker is Windows-only; paste the path instead")
}

func platformAfterStart(cmd *exec.Cmd) (func(), error) { return func() {}, nil }
