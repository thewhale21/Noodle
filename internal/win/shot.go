//go:build windows

package win

import (
	"encoding/binary"
	"os"
	"unsafe"
)

var (
	pGetDC               = user32.NewProc("GetDC")
	pReleaseDC           = user32.NewProc("ReleaseDC")
	pCreateCompatibleDC  = gdi32.NewProc("CreateCompatibleDC")
	pCreateCompatibleBmp = gdi32.NewProc("CreateCompatibleBitmap")
	pSelectObject        = gdi32.NewProc("SelectObject")
	pBitBlt              = gdi32.NewProc("BitBlt")
	pGetDIBits           = gdi32.NewProc("GetDIBits")
	pDeleteDC            = gdi32.NewProc("DeleteDC")
)

// ShotWindow saves what is on screen where the window is (a 32-bit .bmp), for working out why a window
// doesn't look the way it should. It captures the composed desktop, so it shows exactly what a person sees.
func ShotWindow(hwnd uintptr, path string) error {
	var wr rect
	pGetWindowRect.Call(hwnd, uintptr(unsafe.Pointer(&wr)))
	const m = 20 // a margin, to show what's around the window too
	x, y, w, h := wr.left-m, wr.top-m, wr.w()+2*m, wr.h()+2*m
	screen, _, _ := pGetDC.Call(0)
	defer pReleaseDC.Call(0, screen)
	mem, _, _ := pCreateCompatibleDC.Call(screen)
	defer pDeleteDC.Call(mem)
	bmp, _, _ := pCreateCompatibleBmp.Call(screen, uintptr(w), uintptr(h))
	defer pDeleteObject.Call(bmp)
	old, _, _ := pSelectObject.Call(mem, bmp)
	pBitBlt.Call(mem, 0, 0, uintptr(w), uintptr(h), screen, uintptr(x), uintptr(y), 0x00CC0020) // SRCCOPY
	pSelectObject.Call(mem, old)

	type bih struct {
		size         uint32
		w, h         int32
		planes, bits uint16
		comp, img    uint32
		xpm, ypm     int32
		used, imp    uint32
	}
	hdr := bih{size: 40, w: w, h: -h, planes: 1, bits: 32}
	pix := make([]byte, int(w)*int(h)*4)
	pGetDIBits.Call(mem, bmp, 0, uintptr(h), uintptr(unsafe.Pointer(&pix[0])), uintptr(unsafe.Pointer(&hdr)), 0)

	out := make([]byte, 0, 54+len(pix))
	out = append(out, 'B', 'M')
	out = binary.LittleEndian.AppendUint32(out, uint32(54+len(pix)))
	out = binary.LittleEndian.AppendUint32(out, 0)
	out = binary.LittleEndian.AppendUint32(out, 54)
	out = binary.LittleEndian.AppendUint32(out, 40)
	out = binary.LittleEndian.AppendUint32(out, uint32(w))
	out = binary.LittleEndian.AppendUint32(out, uint32(-h)) // negative height: top-down rows
	out = binary.LittleEndian.AppendUint16(out, 1)
	out = binary.LittleEndian.AppendUint16(out, 32)
	out = append(out, make([]byte, 24)...)
	out = append(out, pix...)
	return os.WriteFile(path, out, 0o644)
}
