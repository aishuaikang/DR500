package gnss

import (
	"bufio"
	"context"
	"io"
	"log"
	"os"
	"time"

	"golang.org/x/sys/unix"
)

// Run follows the stable USB device link across unplug/replug. Never send
// configuration commands to the receiver or start another reader per request.
func (r *Receiver) Run(ctx context.Context, path string) {
	var previous string
	for ctx.Err() == nil {
		err := r.read(ctx, path)
		if ctx.Err() != nil {
			return
		}
		if err.Error() != previous {
			log.Printf("定位串口 %s 不可用，自动重试：%v", path, err)
			previous = err.Error()
		}
		select {
		case <-ctx.Done():
			return
		case <-time.After(2 * time.Second):
		}
	}
}

func (r *Receiver) read(ctx context.Context, path string) error {
	file, err := os.OpenFile(path, os.O_RDONLY|unix.O_NOCTTY|unix.O_NONBLOCK, 0)
	if err != nil {
		return err
	}
	defer file.Close()
	fd := int(file.Fd())
	saved, err := unix.IoctlGetTermios(fd, unix.TCGETS)
	if err != nil {
		return err
	}
	raw := unix.Termios{Cflag: unix.B115200 | unix.CS8 | unix.CLOCAL | unix.CREAD}
	raw.Cc[unix.VMIN] = 1
	if err := unix.IoctlSetTermios(fd, unix.TCSETS, &raw); err != nil {
		return err
	}
	defer unix.IoctlSetTermios(fd, unix.TCSETS, saved)
	r.connect(true)
	defer r.connect(false)
	// The nonblocking tty is pollable by Go. Cancel a blocked read on shutdown.
	stop := context.AfterFunc(ctx, func() { file.SetReadDeadline(time.Now()) })
	defer stop()
	lines := bufio.NewScanner(file)
	lines.Buffer(make([]byte, 1024), 4096)
	for lines.Scan() {
		r.ingest(lines.Text(), time.Now())
	}
	if err := lines.Err(); err != nil {
		return err
	}
	return io.EOF
}
