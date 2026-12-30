//go:build !darwin && !linux && !windows

package pack

import "errors"

// memoryBytes: no pack is made for these platforms, so nothing asks.
func memoryBytes() (int64, error) { return 0, errors.ErrUnsupported }
