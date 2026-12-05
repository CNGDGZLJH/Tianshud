//go:build !linux || (!amd64 && !arm64)

package main

import "errors"

func serve(string) error {
	return errors.New("tsagent: vsock 服务需要 Linux amd64 或 arm64")
}

func initSystem() error { return nil }
