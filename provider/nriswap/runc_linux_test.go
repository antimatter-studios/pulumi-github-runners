package nriswap_test

import "github.com/opencontainers/cgroups"

// convertMemorySwapToCgroupV2Value is runc's own conversion of the OCI memory.swap field (memory plus
// swap) to cgroup v2's memory.swap.max (swap alone).
var convertMemorySwapToCgroupV2Value = cgroups.ConvertMemorySwapToCgroupV2Value
