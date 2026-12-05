//go:build windows

package worker

import (
	"fmt"
	"unsafe"
)

var (
	procCreateJobObjectW        = modKernel32W.NewProc("CreateJobObjectW")
	procSetInformationJobObject = modKernel32W.NewProc("SetInformationJobObject")
	procAssignProcessToJob      = modKernel32W.NewProc("AssignProcessToJobObject")
	procOpenProcess             = modKernel32W.NewProc("OpenProcess")
)

const (
	jobObjectExtendedLimitInformation = 9
	jobObjectLimitKillOnJobClose      = 0x00002000
	processSetQuota                   = 0x0100
	processTerminate                  = 0x0001
)

type jobObjectBasicLimitInformation struct {
	PerProcessUserTimeLimit int64
	PerJobUserTimeLimit     int64
	LimitFlags              uint32
	MinimumWorkingSetSize   uintptr
	MaximumWorkingSetSize   uintptr
	ActiveProcessLimit      uint32
	Affinity                uintptr
	PriorityClass           uint32
	SchedulingClass         uint32
}

type ioCounters struct {
	ReadOperationCount  uint64
	WriteOperationCount uint64
	OtherOperationCount uint64
	ReadTransferCount   uint64
	WriteTransferCount  uint64
	OtherTransferCount  uint64
}

type jobObjectExtendedLimitInfo struct {
	BasicLimitInformation jobObjectBasicLimitInformation
	IoInfo                ioCounters
	ProcessMemoryLimit    uintptr
	JobMemoryLimit        uintptr
	PeakProcessMemoryUsed uintptr
	PeakJobMemoryUsed     uintptr
}

// ProcessJob owns a Windows Job Object with KILL_ON_JOB_CLOSE so no orphaned Flash worker
// processes survive if the main shell terminates unexpectedly.
type ProcessJob struct {
	handle uintptr
}

func NewProcessJob() (*ProcessJob, error) {
	h, _, err := procCreateJobObjectW.Call(0, 0)
	if h == 0 {
		return nil, fmt.Errorf("CreateJobObjectW failed: %v", err)
	}
	var info jobObjectExtendedLimitInfo
	info.BasicLimitInformation.LimitFlags = jobObjectLimitKillOnJobClose
	r, _, setErr := procSetInformationJobObject.Call(
		h,
		jobObjectExtendedLimitInformation,
		uintptr(unsafe.Pointer(&info)),
		unsafe.Sizeof(info),
	)
	if r == 0 {
		procCloseHandle.Call(h)
		return nil, fmt.Errorf("SetInformationJobObject failed: %v", setErr)
	}
	return &ProcessJob{handle: h}, nil
}

func (j *ProcessJob) AssignPID(pid int) error {
	if j == nil || j.handle == 0 || pid <= 0 {
		return nil
	}
	hProc, _, err := procOpenProcess.Call(processSetQuota|processTerminate, 0, uintptr(pid))
	if hProc == 0 {
		return fmt.Errorf("OpenProcess(%d): %v", pid, err)
	}
	defer procCloseHandle.Call(hProc)
	r, _, assignErr := procAssignProcessToJob.Call(j.handle, hProc)
	if r == 0 {
		return fmt.Errorf("AssignProcessToJobObject(%d): %v", pid, assignErr)
	}
	return nil
}

func (j *ProcessJob) Close() {
	if j != nil && j.handle != 0 {
		procCloseHandle.Call(j.handle)
		j.handle = 0
	}
}
