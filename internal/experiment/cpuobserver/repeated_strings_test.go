package cpuobserver

const (
	appLabel       = "app"
	firstCellID    = "cell-1"
	cfsLabel       = "cfs"
	cpuLimitsLabel = "cpu-limits"
	otherLabel     = "other"
	workerNameA    = "worker-a"
	valueRun1      = "run-1"
	valueWorkload  = "workload"
)

const (
	snapshotCPUWeight     = "200\n"
	snapshotMemoryPeak    = "2048\n"
	snapshotCPUMax        = "50000 100000\n"
	snapshotControllers   = "cpu memory\n"
	snapshotCgroupType    = "domain\n"
	snapshotCPUStat       = "usage_usec 1500000\nnr_periods 12\nnr_throttled 3\nthrottled_usec 250000\n"
	snapshotMemoryCurrent = "1024\n"
)
