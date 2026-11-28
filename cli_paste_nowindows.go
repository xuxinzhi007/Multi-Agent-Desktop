//go:build !windows

package main

import "fmt"

func readWindowsClipboardImage() ([]byte, string, error) {
	return nil, "", fmt.Errorf("windows clipboard image is not available on this platform")
}

func readWindowsClipboardImageFile() (string, error) {
	return "", fmt.Errorf("windows clipboard file is not available on this platform")
}
