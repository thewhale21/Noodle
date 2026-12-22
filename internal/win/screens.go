//go:build windows

package win

import (
	"sync"
	"syscall"
	"unsafe"

	"noodle/internal/settingsapi"
)

type monitorInfoEx struct {
	monitorInfo
	device [32]uint16
}

type monitor struct {
	id      string // \\.\DISPLAY1
	area    rect
	work    rect
	primary bool
}

var (
	pEnumDisplayMonitors = user32.NewProc("EnumDisplayMonitors")

	monMu   sync.Mutex
	monList []monitor
	monCB   = syscall.NewCallback(func(h, _, _, _ uintptr) uintptr {
		var mi monitorInfoEx
		mi.cbSize = uint32(unsafe.Sizeof(mi))
		if r, _, _ := pGetMonitorInfoW.Call(h, uintptr(unsafe.Pointer(&mi))); r != 0 {
			monList = append(monList, monitor{syscall.UTF16ToString(mi.device[:]), mi.rcMonitor, mi.rcWork, mi.dwFlags&1 != 0})
		}
		return 1
	})
)

func monitors() []monitor {
	monMu.Lock()
	defer monMu.Unlock()
	monList = nil
	pEnumDisplayMonitors.Call(0, 0, monCB, 0)
	return monList
}

// screenArea is the usable area of the screen cards should appear on: "main", "follow" (the one the mouse is
// on) or a particular monitor's id. A monitor that isn't plugged in falls back to the main screen.
func screenArea(id string) rect {
	if id == "follow" {
		return workArea()
	}
	var main *monitor
	ms := monitors()
	for i := range ms {
		if ms[i].id == id {
			return ms[i].work
		}
		if ms[i].primary {
			main = &ms[i]
		}
	}
	if main != nil {
		return main.work
	}
	return workArea()
}

// Screens lists the monitors for the settings window.
func Screens() []settingsapi.Screen {
	ms := monitors()
	var main monitor
	for _, m := range ms {
		if m.primary {
			main = m
		}
	}
	var out []settingsapi.Screen
	for _, m := range ms {
		out = append(out, settingsapi.Screen{ID: m.id, Main: m.primary,
			DX: int(m.area.left+m.area.right-main.area.left-main.area.right) / 2,
			DY: int(m.area.top+m.area.bottom-main.area.top-main.area.bottom) / 2,
			W:  int(m.area.w()), H: int(m.area.h())})
	}
	return out
}
