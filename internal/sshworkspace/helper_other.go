//go:build !linux

package sshworkspace

import (
	"errors"
	"io"
)

func OpenHelper(string, bool, bool) (Handler, io.Closer, error) {
	return nil, nil, errors.New("the remote SSH workspace helper requires Linux openat2 confinement")
}
