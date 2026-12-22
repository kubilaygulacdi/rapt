package cli

import (
	"bufio"
	"context"
	"errors"
	"fmt"
	"io"
	"os"
	"strings"
	"syscall"
	"testing"
	"time"
	"unsafe"
)

func ioctl(f *os.File, req uintptr, arg unsafe.Pointer) syscall.Errno {
	_, _, e := syscall.Syscall(syscall.SYS_IOCTL, f.Fd(), req, uintptr(arg))
	return e
}

// newTTY is a new terminal, tty, and its other end, ptmx.
func newTTY(t *testing.T) (ptmx, tty *os.File) {
	t.Helper()
	ptmx, err := os.OpenFile("/dev/ptmx", os.O_RDWR|syscall.O_NOCTTY, 0)
	if err != nil {
		t.Skip("no pseudo-terminals here:", err)
	}
	t.Cleanup(func() { ptmx.Close() })
	var unlock, n uint32
	if e := ioctl(ptmx, syscall.TIOCSPTLCK, unsafe.Pointer(&unlock)); e != 0 {
		t.Fatal(e)
	}
	if e := ioctl(ptmx, syscall.TIOCGPTN, unsafe.Pointer(&n)); e != 0 {
		t.Fatal(e)
	}
	tty, err = os.OpenFile(fmt.Sprintf("/dev/pts/%d", n), os.O_RDWR|syscall.O_NOCTTY, 0)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { tty.Close() })
	return ptmx, tty
}

// TestConfirmStopped: Ctrl+C ends the typed yes at once, with no Enter, and
// leaves what is typed next for the next screen.
func TestConfirmStopped(t *testing.T) {
	ptmx, tty := newTTY(t)
	ask := func(ctx context.Context) chan error {
		done := make(chan error, 1)
		go func() {
			done <- confirmBase(ctx, Env{TTY: func() (io.ReadWriteCloser, error) { return keepOpen{tty}, nil }}, "https://mirror.example.com", "v0.1.2")
		}()
		return done
	}
	end := func(done chan error) error {
		select {
		case err := <-done:
			return err
		case <-time.After(10 * time.Second):
			t.Fatal("the prompt still waits")
			return nil
		}
	}
	ctx, cancel := context.WithCancel(context.Background())
	done := ask(ctx)
	time.Sleep(50 * time.Millisecond)
	cancel()
	if err := end(done); !errors.Is(err, context.Canceled) || !strings.HasSuffix(err.Error(), ": nothing was changed") {
		t.Errorf("stopped: %v", err)
	}
	if _, err := ptmx.WriteString("next\n"); err != nil {
		t.Fatal(err)
	}
	if line, err := bufio.NewReader(tty).ReadString('\n'); line != "next\n" {
		t.Errorf("the next screen reads %q, %v", line, err)
	}
	done = ask(context.Background())
	for i := 0; ; i++ { // typed before the prompt it is dropped
		if _, err := ptmx.WriteString("yes\n"); err != nil {
			t.Fatal(err)
		}
		select {
		case err := <-done:
			if err != nil {
				t.Errorf("yes: %v", err)
			}
			return
		case <-time.After(200 * time.Millisecond):
			if i == 50 {
				t.Fatal("yes is not read")
			}
		}
	}
}

// keepOpen is a terminal its user does not close.
type keepOpen struct{ *os.File }

func (keepOpen) Close() error { return nil }

func (k keepOpen) Files() (in, out *os.File) { return k.File, k.File }

// TestDrainTTY (review of PR #12): drain discards a line typed on a real
// terminal before the prompt, so only what is typed after it is read.
func TestDrainTTY(t *testing.T) {
	ptmx, tty := newTTY(t)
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
