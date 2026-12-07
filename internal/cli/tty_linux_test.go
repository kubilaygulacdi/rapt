package cli

import (
	"bufio"
	"fmt"
	"os"
	"syscall"
	"testing"
	"time"
	"unsafe"
)

// TestDrainTTY (review of PR #12): drain discards a line typed on a real
// terminal before the prompt, so only what is typed after it is read.
func TestDrainTTY(t *testing.T) {
	ioctl := func(f *os.File, req uintptr, arg unsafe.Pointer) syscall.Errno {
		_, _, e := syscall.Syscall(syscall.SYS_IOCTL, f.Fd(), req, uintptr(arg))
		return e
	}
	ptmx, err := os.OpenFile("/dev/ptmx", os.O_RDWR|syscall.O_NOCTTY, 0)
	if err != nil {
		t.Skip("no pseudo-terminals here:", err)
	}
	defer ptmx.Close()
	var unlock, n uint32
	if e := ioctl(ptmx, syscall.TIOCSPTLCK, unsafe.Pointer(&unlock)); e != 0 {
		t.Fatal(e)
	}
	if e := ioctl(ptmx, syscall.TIOCGPTN, unsafe.Pointer(&n)); e != 0 {
		t.Fatal(e)
	}
	tty, err := os.OpenFile(fmt.Sprintf("/dev/pts/%d", n), os.O_RDWR|syscall.O_NOCTTY, 0)
	if err != nil {
		t.Fatal(err)
	}
	defer tty.Close()
	if _, err := ptmx.WriteString("T-early\n"); err != nil {
		t.Fatal(err)
	}
	var pending int32
	for i := 0; pending == 0 && i < 400; i++ {
		time.Sleep(5 * time.Millisecond)
		if e := ioctl(tty, syscall.TIOCINQ, unsafe.Pointer(&pending)); e != 0 {
			t.Fatal(e)
		}
	}
	in := bufio.NewReader(tty)
	if err := drain(tty, in); err != nil {
		t.Fatal(err)
	}
	if _, err := ptmx.WriteString("T-late\n"); err != nil {
		t.Fatal(err)
	}
	if line, err := in.ReadString('\n'); line != "T-late\n" {
		t.Errorf("after drain, the terminal read %q (%v), want the line typed after it", line, err)
	}
}
