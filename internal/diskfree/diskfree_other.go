//go:build !darwin && !linux && !windows

package diskfree

import "errors"

func of(string) (int64, error) { return 0, errors.ErrUnsupported }
