package process

import (
	"errors"
	"os"
	"time"

	"github.com/creack/pty"
	"golang.org/x/sys/unix"
)

func (m *Manager) Resize(id string, rows, cols int) error {
	if rows < 1 || rows > 1000 || cols < 1 || cols > 1000 {
		return errors.New("terminal dimensions must be between 1 and 1000")
	}
	p, err := m.get(id)
	if err != nil {
		return err
	}
	p.mu.RLock()
	defer p.mu.RUnlock()
	if p.status != "running" || p.terminal == nil {
		return errors.New("process has no running PTY")
	}
	return pty.Setsize(p.terminal, &pty.Winsize{Rows: uint16(rows), Cols: uint16(cols)})
}

// Poll with a bounded interval so descendants holding a slave open cannot
// prevent the supervisor from finishing after the parent exits.
func drainTerminal(terminal *os.File, output *limitedBuffer, stop <-chan struct{}, done chan<- struct{}) {
	defer close(done)
	fd := int(terminal.Fd())
	buf := make([]byte, 32768)
	for {
		select {
		case <-stop:
			return
		default:
		}
		poll := []unix.PollFd{{Fd: int32(fd), Events: unix.POLLIN}}
		n, err := unix.Poll(poll, 100)
		if err == unix.EINTR {
			continue
		}
		if err != nil {
			return
		}
		if n == 0 {
			continue
		}
		if poll[0].Revents&(unix.POLLIN|unix.POLLHUP|unix.POLLERR) == 0 {
			return
		}
		count, err := unix.Read(fd, buf)
		if count > 0 {
			_, _ = output.Write(buf[:count])
		}
		if err == unix.EINTR || err == unix.EAGAIN {
			continue
		}
		if err != nil || count == 0 {
			return
		}
	}
}

func finishTerminal(terminal *os.File, stop chan struct{}, done chan struct{}) {
	select {
	case <-done:
	case <-time.After(250 * time.Millisecond):
		close(stop)
		<-done
	}
	_ = terminal.Close()
}
