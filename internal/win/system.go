//go:build windows

package win

import (
	"fmt"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"syscall"
	"unsafe"
)

// ---- Calls: is some app using the mic or camera? ----
//
// Windows records every app's microphone and webcam use under
// HKCU\Software\Microsoft\Windows\CapabilityAccessManager\ConsentStore\<device>\<app>
// (desktop apps live one level down, under NonPackaged). LastUsedTimeStart is set when an app starts
// using the device and LastUsedTimeStop stays 0 until it lets go, so "start set, stop zero" means in use.
// Like the macOS check, it never reads from the device and needs no permission.

const consentRoot = `Software\Microsoft\Windows\CurrentVersion\CapabilityAccessManager\ConsentStore\`

// CallInProgress is true while any app is using the microphone or camera.
func CallInProgress() bool { return deviceInUse("microphone") || deviceInUse("webcam") }

func deviceInUse(device string) bool {
	return anyInUse(consentRoot+device, 0)
}

func openKey(path string, access uint32) (syscall.Handle, bool) {
	var h syscall.Handle
	if err := syscall.RegOpenKeyEx(syscall.HKEY_CURRENT_USER, u16(path), 0, access, &h); err != nil {
		return 0, false
	}
	return h, true
}

func subKeys(h syscall.Handle) []string {
	var names []string
	for i := uint32(0); ; i++ {
		buf := make([]uint16, 512)
		n := uint32(len(buf))
		if err := syscall.RegEnumKeyEx(h, i, &buf[0], &n, nil, nil, nil, nil); err != nil {
			break
		}
		names = append(names, syscall.UTF16ToString(buf[:n]))
	}
	return names
}

func qword(h syscall.Handle, name string) (uint64, bool) {
	var typ uint32
	var buf [8]byte
	n := uint32(len(buf))
	if err := syscall.RegQueryValueEx(h, u16(name), nil, &typ, &buf[0], &n); err != nil || n != 8 {
		return 0, false
	}
	return *(*uint64)(unsafe.Pointer(&buf[0])), true
}

func anyInUse(path string, depth int) bool {
	h, ok := openKey(path, syscall.KEY_READ)
	if !ok {
		return false
	}
	defer syscall.RegCloseKey(h)
	if start, ok := qword(h, "LastUsedTimeStart"); ok {
		if stop, _ := qword(h, "LastUsedTimeStop"); start != 0 && stop == 0 {
			return true
		}
	}
	if depth >= 2 {
		return false
	}
	for _, name := range subKeys(h) {
		if anyInUse(path+`\`+name, depth+1) {
			return true
		}
	}
	return false
}

// userState is what Windows says about whether now is a good time for a notification.
func userState() uint32 {
	var state uint32
	if hr, _, _ := shell32.NewProc("SHQueryUserNotificationState").Call(uintptr(unsafe.Pointer(&state))); hr != 0 {
		return 0
	}
	return state
}

// FullScreen reports whether something is full screen (a game, a video, a slide show) or Windows is in
// presentation mode, which is when Windows holds its own notifications too.
func FullScreen() bool { s := userState(); return s >= 2 && s <= 4 } // busy, full-screen 3D, presentation mode

// Locked reports whether the PC is locked, showing its screen saver, or switched to another user.
func Locked() bool { return userState() == 1 || sessionLocked() } // QUNS_NOT_PRESENT

var (
	wtsapi32                    = syscall.NewLazyDLL("wtsapi32.dll")
	pWTSQuerySessionInformation = wtsapi32.NewProc("WTSQuerySessionInformationW")
	pWTSFreeMemory              = wtsapi32.NewProc("WTSFreeMemory")
)

// sessionLocked asks Windows' session manager whether this sign-in is locked.
func sessionLocked() bool {
	var info *struct { // WTSINFOEXW, as far as we need it
		level     uint32
		_         uint32
		sessionID uint32
		state     uint32
		flags     int32 // 0 locked, 1 unlocked, -1 unknown
	}
	var n uint32
	ok, _, _ := pWTSQuerySessionInformation.Call(0, 0xFFFFFFFF, 25, uintptr(unsafe.Pointer(&info)), uintptr(unsafe.Pointer(&n))) // this session, WTSSessionInfoEx
	if ok == 0 || info == nil {
		return false
	}
	defer pWTSFreeMemory.Call(uintptr(unsafe.Pointer(info)))
	return n >= 20 && info.level == 1 && info.flags == 0
}

// ---- Registry writes ----

const (
	keySetValue = 0x0002
	keyWrite    = 0x20006
	regSZ       = 1
	regDWORD    = 4
)

func createKey(path string) (syscall.Handle, error) {
	var h syscall.Handle
	r, _, _ := pRegCreateKeyExW.Call(uintptr(syscall.HKEY_CURRENT_USER), uintptr(unsafe.Pointer(u16(path))), 0, 0, 0, keyWrite, 0, uintptr(unsafe.Pointer(&h)), 0)
	if r != 0 {
		return 0, fmt.Errorf("registry key %s: error %d", path, r)
	}
	return h, nil
}

func setString(h syscall.Handle, name, value string) error {
	d := syscall.StringToUTF16(value)
	r, _, _ := pRegSetValueExW.Call(uintptr(h), uintptr(unsafe.Pointer(u16(name))), 0, regSZ, uintptr(unsafe.Pointer(&d[0])), uintptr(len(d)*2))
	if r != 0 {
		return fmt.Errorf("registry value %s: error %d", name, r)
	}
	return nil
}

func setDword(h syscall.Handle, name string, v uint32) error {
	r, _, _ := pRegSetValueExW.Call(uintptr(h), uintptr(unsafe.Pointer(u16(name))), 0, regDWORD, uintptr(unsafe.Pointer(&v)), 4)
	if r != 0 {
		return fmt.Errorf("registry value %s: error %d", name, r)
	}
	return nil
}

const (
	runKey       = `Software\Microsoft\Windows\CurrentVersion\Run`
	runName      = "Noodle"
	uninstallKey = `Software\Microsoft\Windows\CurrentVersion\Uninstall\Noodle`
)

// RunAtLogin reports whether Noodle starts with Windows.
func RunAtLogin() bool {
	h, ok := openKey(runKey, syscall.KEY_READ)
	if !ok {
		return false
	}
	defer syscall.RegCloseKey(h)
	var typ, n uint32
	return syscall.RegQueryValueEx(h, u16(runName), nil, &typ, nil, &n) == nil
}

// SetRunAtLogin adds or removes the HKCU Run entry (no admin rights needed).
func SetRunAtLogin(on bool, exe string) error {
	h, err := createKey(runKey)
	if err != nil {
		return err
	}
	defer syscall.RegCloseKey(h)
	if on {
		return setString(h, runName, `"`+exe+`"`)
	}
	pRegDeleteValueW.Call(uintptr(h), uintptr(unsafe.Pointer(u16(runName))))
	return nil
}

type UninstallInfo struct {
	Name, Version, Publisher, InstallDir, Exe, UninstallCmd string
	SizeKB                                                  uint32
}

// RegisterUninstall adds Noodle to Settings > Apps > Installed apps.
func RegisterUninstall(i UninstallInfo) error {
	h, err := createKey(uninstallKey)
	if err != nil {
		return err
	}
	defer syscall.RegCloseKey(h)
	for k, v := range map[string]string{
		"DisplayName": i.Name, "DisplayVersion": i.Version, "Publisher": i.Publisher,
		"InstallLocation": i.InstallDir, "DisplayIcon": i.Exe, "UninstallString": i.UninstallCmd,
		"QuietUninstallString": i.UninstallCmd + " /S",
	} {
		if err := setString(h, k, v); err != nil {
			return err
		}
	}
	setDword(h, "NoModify", 1)
	setDword(h, "NoRepair", 1)
	setDword(h, "EstimatedSize", i.SizeKB)
	return nil
}

// InstalledDir is the folder Noodle was installed into, or "" if it isn't installed.
func InstalledDir() string {
	h, ok := openKey(uninstallKey, syscall.KEY_READ)
	if !ok {
		return ""
	}
	defer syscall.RegCloseKey(h)
	var typ uint32
	buf := make([]uint16, 1024)
	n := uint32(len(buf) * 2)
	if syscall.RegQueryValueEx(h, u16("InstallLocation"), nil, &typ, (*byte)(unsafe.Pointer(&buf[0])), &n) != nil || typ != regSZ {
		return ""
	}
	return syscall.UTF16ToString(buf)
}

func UnregisterUninstall() {
	pRegDeleteTreeW.Call(uintptr(syscall.HKEY_CURRENT_USER), uintptr(unsafe.Pointer(u16(uninstallKey))))
}

// ---- Processes ----

// StartDetached launches exe so it outlives the caller. It tries to break away from the caller's job
// object first (a hook runner may kill its children when it exits) and falls back to a plain start.
func StartDetached(exe string, args ...string) error {
	cmdline := quoteArg(exe)
	for _, a := range args {
		cmdline += " " + quoteArg(a)
	}
	const (
		detachedProcess  = 0x00000008
		newProcessGroup  = 0x00000200
		breakawayFromJob = 0x01000000
	)
	var lastErr error
	for _, flags := range []uint32{detachedProcess | newProcessGroup | breakawayFromJob, detachedProcess | newProcessGroup} {
		si := new(syscall.StartupInfo)
		si.Cb = uint32(unsafe.Sizeof(*si))
		pi := new(syscall.ProcessInformation)
		cl, _ := syscall.UTF16FromString(cmdline)
		err := syscall.CreateProcess(nil, &cl[0], nil, nil, false, flags, nil, u16Dir(filepath.Dir(exe)), si, pi)
		if err == nil {
			syscall.CloseHandle(pi.Thread)
			syscall.CloseHandle(pi.Process)
			return nil
		}
		lastErr = err
	}
	return lastErr
}

func u16Dir(d string) *uint16 { return u16(d) }

func quoteArg(a string) string {
	if a != "" && !strings.ContainsAny(a, " \t\"") {
		return a
	}
	return `"` + strings.ReplaceAll(a, `"`, `\"`) + `"`
}

// StartHidden runs a command line with no window (used to delete files after the uninstaller exits).
func StartHidden(cmdline string) error {
	si := new(syscall.StartupInfo)
	si.Cb = uint32(unsafe.Sizeof(*si))
	si.Flags = syscall.STARTF_USESHOWWINDOW
	si.ShowWindow = swHide
	pi := new(syscall.ProcessInformation)
	cl, _ := syscall.UTF16FromString(cmdline)
	if err := syscall.CreateProcess(nil, &cl[0], nil, nil, false, 0x08000000, nil, nil, si, pi); err != nil {
		return err
	}
	syscall.CloseHandle(pi.Thread)
	syscall.CloseHandle(pi.Process)
	return nil
}

// OpenFile opens a file with its default program, or in Notepad when none is set.
func OpenFile(path string) {
	r, _, _ := shell32.NewProc("ShellExecuteW").Call(0, uintptr(unsafe.Pointer(u16("open"))), uintptr(unsafe.Pointer(u16(path))), 0, 0, 1)
	if r <= 32 {
		StartDetached(filepath.Join(os.Getenv("SystemRoot"), "notepad.exe"), path)
	}
}

// ---- Shortcuts (Start menu) ----

var (
	clsidShellLink = guid{0x00021401, 0, 0, [8]byte{0xC0, 0, 0, 0, 0, 0, 0, 0x46}}
	iidShellLinkW  = guid{0x000214F9, 0, 0, [8]byte{0xC0, 0, 0, 0, 0, 0, 0, 0x46}}
	iidPersistFile = guid{0x0000010B, 0, 0, [8]byte{0xC0, 0, 0, 0, 0, 0, 0, 0x46}}
)

// toPtr turns a COM pointer held as a uintptr back into an unsafe.Pointer (the memory is owned by COM,
// not the Go heap).
func toPtr(u uintptr) unsafe.Pointer { return *(*unsafe.Pointer)(unsafe.Pointer(&u)) }

// comCall invokes slot `slot` of a COM object's vtable.
func comCall(obj uintptr, slot int, args ...uintptr) uintptr {
	vtbl := *(*uintptr)(toPtr(obj)) // an interface pointer points at a pointer to its vtable
	fn := *(*uintptr)(unsafe.Add(toPtr(vtbl), slot*int(unsafe.Sizeof(uintptr(0)))))
	r, _, _ := syscall.SyscallN(fn, append([]uintptr{obj}, args...)...)
	return r
}

// CreateShortcut writes a .lnk file. The calling goroutine must be locked to its OS thread.
func CreateShortcut(lnk, target, workDir, description string) error {
	pCoInitializeEx.Call(0, 2) // apartment threaded; fine if already initialised
	defer pCoUninitialize.Call()

	// Everything handed to COM as a raw address is heap-allocated and kept alive until we're done,
	// because comCall takes uintptrs and Go can't see through them.
	psl, ppf := new(uintptr), new(uintptr)
	targetP, dirP, descP, lnkP := u16(target), u16(workDir), u16(description), u16(lnk)
	defer runtime.KeepAlive([]any{psl, ppf, targetP, dirP, descP, lnkP})

	r, _, _ := pCoCreateInstance.Call(uintptr(unsafe.Pointer(&clsidShellLink)), 0, 1, uintptr(unsafe.Pointer(&iidShellLinkW)), uintptr(unsafe.Pointer(psl)))
	if r != 0 || *psl == 0 {
		return fmt.Errorf("CoCreateInstance(ShellLink): 0x%x", r)
	}
	link := *psl
	defer comCall(link, 2) // Release
	// IShellLinkW slots: 7 SetDescription, 9 SetWorkingDirectory, 17 SetIconLocation, 20 SetPath
	comCall(link, 20, uintptr(unsafe.Pointer(targetP)))
	comCall(link, 9, uintptr(unsafe.Pointer(dirP)))
	comCall(link, 7, uintptr(unsafe.Pointer(descP)))
	comCall(link, 17, uintptr(unsafe.Pointer(targetP)), 0)
	if r := comCall(link, 0, uintptr(unsafe.Pointer(&iidPersistFile)), uintptr(unsafe.Pointer(ppf))); r != 0 || *ppf == 0 {
		return fmt.Errorf("QueryInterface(IPersistFile): 0x%x", r)
	}
	file := *ppf
	defer comCall(file, 2)
	_ = os.MkdirAll(filepath.Dir(lnk), 0o755)
	// IPersistFile slot 6 = Save(file, remember)
	if r := comCall(file, 6, uintptr(unsafe.Pointer(lnkP)), 1); r != 0 {
		return fmt.Errorf("saving %s: 0x%x", lnk, r)
	}
	return nil
}
