package system

import "time"

// Sample is the sandbox's load at one moment: CPU pressure (PSI avg10, percent) and memory (bytes) from its cgroup,
// processes from the instance. 0 in MemMax, Processes or ProcessLimit: unknown or no limit.
//
// Table: system_samples
type Sample struct {
	At           time.Time
	CPUSomeAvg10 float64
	CPUFullAvg10 float64
	MemCurrent   int64
	MemMax       int64
	Processes    int
	ProcessLimit int
}

// WaitTotal is the waits of one reason added up.
//
// Table: metering_waits
type WaitTotal struct {
	Reason  string
	TotalMs int64
	Count   int
}
