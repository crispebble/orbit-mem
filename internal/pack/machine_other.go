//go:build !darwin && !linux && !windows

package pack

import "errors"

// No pack is made for these platforms, so nothing asks.

func freeBytes(string) (int64, error) { return 0, errors.ErrUnsupported }

func memoryBytes() (int64, error) { return 0, errors.ErrUnsupported }
