//go:build !linux && !darwin

package mcp

import (
	"errors"
	"os"
)

func privateDirectory(string, bool) error {
	return errors.New("OAuth credential storage requires Linux or macOS")
}

func privateFile(string, bool) (*os.File, error) {
	return nil, errors.New("OAuth credential storage unavailable")
}

func credentialLock(*os.File) (bool, error) {
	return false, errors.New("OAuth credential locking unavailable")
}
func credentialUnlock(*os.File) {}
