//go:build !windows

package service

import "errors"

func probeWebKitSystemMemory() (webkitResources, error) {
	return webkitResources{}, errors.New("Windows system memory probe unavailable")
}

func probeWebKitResources(*webkitProcess) (webkitResources, error) {
	return webkitResources{}, errors.New("Windows WebKit resource probe unavailable")
}
