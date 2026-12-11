package insights

// Sample contains gauges, not monotonic counters. CPU and memory here are
// scheduling capacity / reservations, not measured process consumption.
type Sample struct {
	At               int64 `json:"at"`
	Ready            int64 `json:"ready"`
	Running          int64 `json:"running"`
	Agents           int64 `json:"agents"`
	HeapBytes        int64 `json:"heapBytes"`
	Goroutines       int64 `json:"goroutines"`
	PendingEvents    int64 `json:"pendingEvents"`
	PendingBytes     int64 `json:"pendingBytes"`
	CPUMilli         int64 `json:"cpuMilli"`
	ReservedCPUMilli int64 `json:"reservedCpuMilli"`
	MemoryBytes      int64 `json:"memoryBytes"`
	ReservedMemory   int64 `json:"reservedMemoryBytes"`
}

type Alert struct {
	Kind    string `json:"kind"`
	Message string `json:"message"`
}

type System struct {
	Live   *Sample  `json:"live,omitempty"`
	Series []Sample `json:"series"`
	Alerts []Alert  `json:"alerts"`
}
