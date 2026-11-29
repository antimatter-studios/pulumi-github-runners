//go:build !linux

package nriswap_test

import (
	"errors"
	"fmt"
)

// convertMemorySwapToCgroupV2Value is a copy of runc's conversion (opencontainers/cgroups v0.1.2,
// utils.go, Apache-2.0), which only builds on Linux, so the tests also run on a developer's Mac. CI
// runs on Linux, where runc_linux_test.go uses the real function.
func convertMemorySwapToCgroupV2Value(memorySwap, memory int64) (int64, error) {
	switch {
	case memory == -1 && memorySwap == 0:
		return -1, nil
	case memorySwap == -1, memorySwap == 0:
		return memorySwap, nil
	case memory == -1:
		return memorySwap, nil
	case memory == 0:
		return 0, errors.New("unable to set swap limit without memory limit")
	case memory < 0:
		return 0, fmt.Errorf("invalid memory value: %d", memory)
	case memorySwap < memory:
		return 0, errors.New("memory+swap limit should be >= memory limit")
	}
	return memorySwap - memory, nil
}
