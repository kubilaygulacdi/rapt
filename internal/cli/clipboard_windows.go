package cli

import (
	"fmt"
	"runtime"
	"strings"
	"time"
	"unsafe"

	"golang.org/x/sys/windows"
)

var (
	user32           = windows.NewLazySystemDLL("user32.dll")
	kernel32         = windows.NewLazySystemDLL("kernel32.dll")
	openClipboard    = user32.NewProc("OpenClipboard")
	closeClipboard   = user32.NewProc("CloseClipboard")
	emptyClipboard   = user32.NewProc("EmptyClipboard")
	setClipboardData = user32.NewProc("SetClipboardData")
	globalAlloc      = kernel32.NewProc("GlobalAlloc")
	globalLock       = kernel32.NewProc("GlobalLock")
	globalUnlock     = kernel32.NewProc("GlobalUnlock")
	globalFree       = kernel32.NewProc("GlobalFree")
	moveMemory       = kernel32.NewProc("RtlMoveMemory")
)

const (
	cfUnicodeText = 13 // CF_UNICODETEXT
	gmemMoveable  = 2  // GMEM_MOVEABLE, which SetClipboardData needs
)

// setClipboard puts text on the Windows clipboard as CF_UNICODETEXT, each
// line ended with CRLF as that format wants. Another program may hold the
// clipboard open for a moment, as Windows Terminal does for rapt's OSC 52:
// it tries for half a second.
func setClipboard(text string) error {
	u, err := windows.UTF16FromString(strings.ReplaceAll(strings.ReplaceAll(text, "\r\n", "\n"), "\n", "\r\n"))
	if err != nil {
		return err
	}
	runtime.LockOSThread() // the clipboard is open for this thread only
	defer runtime.UnlockOSThread()
	if err := openClip(); err != nil {
		return err
	}
	defer closeClipboard.Call()
	if r, _, err := emptyClipboard.Call(); r == 0 {
		return fmt.Errorf("empty the clipboard: %w", err)
	}
	h, _, err := globalAlloc.Call(gmemMoveable, uintptr(len(u)*2))
	if h == 0 {
		return fmt.Errorf("allocate the clipboard's text: %w", err)
	}
	p, _, err := globalLock.Call(h)
	if p == 0 {
		globalFree.Call(h)
		return fmt.Errorf("lock the clipboard's text: %w", err)
	}
	moveMemory.Call(p, uintptr(unsafe.Pointer(&u[0])), uintptr(len(u)*2))
	globalUnlock.Call(h)
	if r, _, err := setClipboardData.Call(cfUnicodeText, h); r == 0 {
		globalFree.Call(h)
		return fmt.Errorf("set the clipboard: %w", err)
	}
	return nil // the clipboard owns h now
}

// openClip opens the clipboard for this thread, which must be locked to
// its OS thread, waiting up to half a second for another program to close
// it. CloseClipboard closes it.
func openClip() error {
	for try := 0; ; try++ {
		r, _, err := openClipboard.Call(0)
		if r != 0 {
			return nil
		}
		if try == 25 {
			return fmt.Errorf("open the clipboard: %w", err)
		}
		time.Sleep(20 * time.Millisecond)
	}
}
