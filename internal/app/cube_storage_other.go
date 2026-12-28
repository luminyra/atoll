//go:build !darwin && !linux

package app

import "errors"

func cubeMountSpace(string) (int64, int64, error) {
	return 0, 0, errors.New("Cube worker volume monitoring requires a Linux or macOS controller")
}
