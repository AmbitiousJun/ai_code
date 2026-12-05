package service

import (
	"errors"
	"strings"
	"unsafe"

	"golang.org/x/sys/windows"
)

var (
	resourceKernel         = windows.NewLazySystemDLL("kernel32.dll")
	resourcePSAPI          = windows.NewLazySystemDLL("psapi.dll")
	getResourceMemory      = resourcePSAPI.NewProc("GetProcessMemoryInfo")
	getResourceHandles     = resourceKernel.NewProc("GetProcessHandleCount")
	globalResourceMemory   = resourceKernel.NewProc("GlobalMemoryStatusEx")
	getResourcePerformance = resourcePSAPI.NewProc("GetPerformanceInfo")
)

type webkitMemoryCounters struct {
	Size, PageFaultCount                                                   uint32
	PeakWorkingSet, WorkingSet, QuotaPeakPaged, QuotaPaged                 uintptr
	QuotaPeakNonPaged, QuotaNonPaged, Pagefile, PeakPagefile, PrivateUsage uintptr
}
type webkitGlobalMemory struct {
	Length, Load                                                       uint32
	TotalPhysical, AvailablePhysical, TotalPagefile, AvailablePagefile uint64
	TotalVirtual, AvailableVirtual, AvailableExtended                  uint64
}
type webkitPerformance struct {
	Size                                                                   uint32
	CommitTotal, CommitLimit, CommitPeak, PhysicalTotal, PhysicalAvailable uintptr
	SystemCache, KernelTotal, KernelPaged, KernelNonPaged, PageSize        uintptr
	Handles, Processes, Threads                                            uint32
}
type webkitOwnedSample struct {
	handle  windows.Handle
	created uint64
}

func webkitCreation(handle windows.Handle) (uint64, error) {
	var created, exited, kernel, user windows.Filetime
	if err := windows.GetProcessTimes(handle, &created, &exited, &kernel, &user); err != nil {
		return 0, err
	}
	return uint64(created.HighDateTime)<<32 | uint64(created.LowDateTime), nil
}
func webkitProcessMetrics(handle windows.Handle) (webkitResources, error) {
	m := webkitMemoryCounters{}
	m.Size = uint32(unsafe.Sizeof(m))
	if ok, _, _ := getResourceMemory.Call(uintptr(handle), uintptr(unsafe.Pointer(&m)), uintptr(m.Size)); ok == 0 {
		return webkitResources{}, errors.New("读取进程内存失败")
	}
	var handles uint32
	if ok, _, _ := getResourceHandles.Call(uintptr(handle), uintptr(unsafe.Pointer(&handles))); ok == 0 {
		return webkitResources{}, errors.New("读取进程句柄计数失败")
	}
	return webkitResources{PrivateBytes: uint64(m.PrivateUsage), WorkingSetBytes: uint64(m.WorkingSet), Handles: uint64(handles)}, nil
}

// Toolhelp discovers only descendants of the retained root. Opening each child
// validates parent PID, executable name and creation order while its parent
// handle is still held, preventing a stale snapshot from following PID reuse.
// No process is launched, attached, or modified by this probe.
func probeWebKitResources(root *webkitProcess) (webkitResources, error) {
	rh := windows.Handle(root.handle)
	state, err := windows.WaitForSingleObject(rh, 0)
	if err != nil || state != uint32(windows.WAIT_TIMEOUT) {
		return webkitResources{}, errors.New("共享 WebKit 根进程已退出")
	}
	created, err := webkitCreation(rh)
	if err != nil {
		return webkitResources{}, err
	}
	result, err := webkitProcessMetrics(rh)
	if err != nil {
		return webkitResources{}, err
	}
	snapshot, err := windows.CreateToolhelp32Snapshot(windows.TH32CS_SNAPPROCESS, 0)
	if err != nil {
		return webkitResources{}, err
	}
	defer windows.CloseHandle(snapshot)
	entries := map[uint32][]windows.ProcessEntry32{}
	entry := windows.ProcessEntry32{}
	entry.Size = uint32(unsafe.Sizeof(entry))
	if err = windows.Process32First(snapshot, &entry); err != nil {
		return webkitResources{}, err
	}
	for {
		entries[entry.ParentProcessID] = append(entries[entry.ParentProcessID], entry)
		err = windows.Process32Next(snapshot, &entry)
		if err == windows.ERROR_NO_MORE_FILES {
			break
		}
		if err != nil {
			return webkitResources{}, err
		}
	}
	owned := map[uint32]webkitOwnedSample{uint32(root.pid): {rh, created}}
	defer func() {
		for pid, p := range owned {
			if pid != uint32(root.pid) {
				windows.CloseHandle(p.handle)
			}
		}
	}()
	queue := []uint32{uint32(root.pid)}
	for len(queue) > 0 {
		pid := queue[0]
		queue = queue[1:]
		parent := owned[pid]
		for _, e := range entries[pid] {
			name := strings.ToLower(windows.UTF16ToString(e.ExeFile[:]))
			if !strings.HasPrefix(name, "webkit") && name != "playwright.exe" {
				continue
			}
			if _, ok := owned[e.ProcessID]; ok {
				continue
			}
			handle, openErr := windows.OpenProcess(windows.PROCESS_QUERY_INFORMATION|windows.PROCESS_VM_READ|windows.SYNCHRONIZE, false, e.ProcessID)
			if openErr != nil {
				if openErr == windows.ERROR_INVALID_PARAMETER {
					continue
				}
				return webkitResources{}, openErr
			}
			// Close every newly opened handle on every rejection path.
			accept, childCreated := func() (bool, uint64) {
				var info windows.PROCESS_BASIC_INFORMATION
				if windows.NtQueryInformationProcess(handle, windows.ProcessBasicInformation, unsafe.Pointer(&info), uint32(unsafe.Sizeof(info)), nil) != nil {
					return false, 0
				}
				if uint32(info.InheritedFromUniqueProcessId) != pid {
					return false, 0
				}
				c, e := webkitCreation(handle)
				if e != nil || c < parent.created {
					return false, 0
				}
				var image [1024]uint16
				size := uint32(len(image))
				if windows.QueryFullProcessImageName(handle, 0, &image[0], &size) != nil {
					return false, 0
				}
				actual := strings.ToLower(windows.UTF16ToString(image[:size]))
				if !strings.HasSuffix(actual, "\\"+name) {
					return false, 0
				}
				return true, c
			}()
			if !accept {
				windows.CloseHandle(handle)
				return webkitResources{}, errors.New("无法验证共享 WebKit 子进程身份")
			}
			owned[e.ProcessID] = webkitOwnedSample{handle, childCreated}
			queue = append(queue, e.ProcessID)
			m, e := webkitProcessMetrics(handle)
			if e != nil {
				status, _ := windows.WaitForSingleObject(handle, 0)
				if status == windows.WAIT_OBJECT_0 {
					continue
				}
				return webkitResources{}, e
			}
			result.PrivateBytes += m.PrivateBytes
			result.WorkingSetBytes += m.WorkingSetBytes
			result.Handles += m.Handles
		}
	}
	state, err = windows.WaitForSingleObject(rh, 0)
	if err != nil || state != uint32(windows.WAIT_TIMEOUT) {
		return webkitResources{}, errors.New("采样期间共享 WebKit 根进程退出")
	}
	system, err := probeWebKitSystemMemory()
	if err != nil {
		return webkitResources{}, err
	}
	result.TotalPhysical, result.AvailablePhysical = system.TotalPhysical, system.AvailablePhysical
	result.CommittedBytes, result.CommitLimit = system.CommittedBytes, system.CommitLimit
	return result, nil
}

// Recovery must be able to sample without keeping a browser process alive.
func probeWebKitSystemMemory() (webkitResources, error) {
	result := webkitResources{}
	global := webkitGlobalMemory{}
	global.Length = uint32(unsafe.Sizeof(global))
	if ok, _, _ := globalResourceMemory.Call(uintptr(unsafe.Pointer(&global))); ok == 0 {
		return webkitResources{}, errors.New("读取系统可用物理内存失败")
	}
	perf := webkitPerformance{}
	perf.Size = uint32(unsafe.Sizeof(perf))
	if ok, _, _ := getResourcePerformance.Call(uintptr(unsafe.Pointer(&perf)), uintptr(perf.Size)); ok == 0 {
		return webkitResources{}, errors.New("读取系统提交内存失败")
	}
	if global.TotalPhysical == 0 || perf.CommitLimit == 0 || perf.PageSize == 0 {
		return webkitResources{}, errors.New("系统资源采样无效")
	}
	result.TotalPhysical = global.TotalPhysical
	result.AvailablePhysical = global.AvailablePhysical
	result.CommittedBytes = uint64(perf.CommitTotal) * uint64(perf.PageSize)
	result.CommitLimit = uint64(perf.CommitLimit) * uint64(perf.PageSize)
	return result, nil
}
