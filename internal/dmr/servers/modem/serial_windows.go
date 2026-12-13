// SPDX-License-Identifier: AGPL-3.0-or-later
// DMRHub - Run a DMR network server in a single binary
// Copyright (C) 2023-2026 Jacob McSwain
//
// This program is free software: you can redistribute it and/or modify
// it under the terms of the GNU Affero General Public License as published by
// the Free Software Foundation, either version 3 of the License, or
// (at your option) any later version.
//
// This program is distributed in the hope that it will be useful,
// but WITHOUT ANY WARRANTY; without even the implied warranty of
// MERCHANTABILITY or FITNESS FOR A PARTICULAR PURPOSE.  See the
// GNU Affero General Public License for more details.
//
// You should have received a copy of the GNU Affero General Public License
// along with this program. If not, see <https://www.gnu.org/licenses/>.
//
// The source code is available at <https://github.com/USA-RedDragon/DMRHub>

//go:build windows

package modem

import (
	"errors"
	"fmt"
	"os"
	"slices"
	"strings"
	"sync"
	"sync/atomic"
	"time"
	"unsafe"

	"golang.org/x/sys/windows"
)

var errBaud = errors.New("serial speed not supported")

// serialSpeeds are the speeds that OpenSerial takes, the same as on Linux.
var serialSpeeds = []int{9600, 19200, 38400, 57600, 115200, 230400, 460800, 921600} //nolint:gochecknoglobals // a constant

const (
	// comBuffer is the size of the buffers that the driver and the port
	// read into and write from.
	comBuffer = 4096
	// readPoll bounds how long one ReadFile waits for the first octet, so
	// that a Read sees a Close that came between two ReadFile calls. A
	// ReadFile returns as soon as an octet comes, so it adds no latency.
	readPoll = 100
	// writeWait bounds how long one WriteFile waits on a stalled device
	// before Write checks for a Close and tries the rest again.
	writeWait = 1000
	// dcbBinary is the fBinary bit of DCB.Flags, which Windows requires.
	dcbBinary = 0x1
)

// comPath returns the name to open the COM port path by. Windows finds
// COM1 to COM9 by their bare names, but COM10 and up only in the \\.\
// device namespace, so put every bare name there.
func comPath(path string) string {
	if strings.HasPrefix(path, `\\`) {
		return path
	}
	return `\\.\` + path
}

// OpenSerial opens the COM port path, such as COM3, raw, 8N1, at baud,
// with no flow control. It asserts DTR and RTS, as Linux does when it
// opens a serial device. Close of the Port makes a waiting Read or Write
// return.
func OpenSerial(path string, baud int) (Port, error) {
	if !slices.Contains(serialSpeeds, baud) {
		return nil, fmt.Errorf("%w: %d", errBaud, baud)
	}
	name, err := windows.UTF16PtrFromString(comPath(path))
	if err != nil {
		return nil, fmt.Errorf("open %s: %w", path, err)
	}
	h, err := windows.CreateFile(name, windows.GENERIC_READ|windows.GENERIC_WRITE, 0, nil,
		windows.OPEN_EXISTING, windows.FILE_FLAG_OVERLAPPED, 0)
	if err != nil {
		return nil, fmt.Errorf("open %s: %w", path, err)
	}
	if err := setRaw(h, uint32(baud)); err != nil { //nolint:gosec // one of serialSpeeds
		_ = windows.CloseHandle(h)
		return nil, fmt.Errorf("set up %s: %w", path, err)
	}
	p, err := newComPort(h, path)
	if err != nil {
		_ = windows.CloseHandle(h)
		return nil, fmt.Errorf("set up %s: %w", path, err)
	}
	return p, nil
}

// comPort is a COM port opened for overlapped I/O, so that a Read and a
// Write can wait at the same time: Windows runs the I/O of a handle that
// is not overlapped one call at a time.
type comPort struct {
	h    windows.Handle
	path string

	// rmu and wmu let one Read and one Write run at a time, each with its
	// own OVERLAPPED and buffer. The buffers are on the heap, where they
	// stay put while the driver fills or drains them.
	rmu  sync.Mutex
	rov  windows.Overlapped
	rbuf []byte
	wmu  sync.Mutex
	wov  windows.Overlapped
	wbuf []byte

	closed    atomic.Bool
	closeOnce sync.Once
	closeErr  error
}

// newComPort wraps h, a handle opened for overlapped I/O. It takes h, to
// close with the port, only when it returns no error.
func newComPort(h windows.Handle, path string) (*comPort, error) {
	p := &comPort{h: h, path: path, rbuf: make([]byte, comBuffer), wbuf: make([]byte, comBuffer)}
	var err error
	if p.rov.HEvent, err = windows.CreateEvent(nil, 1, 0, nil); err != nil {
		return nil, fmt.Errorf("create an event: %w", err)
	}
	if p.wov.HEvent, err = windows.CreateEvent(nil, 1, 0, nil); err != nil {
		_ = windows.CloseHandle(p.rov.HEvent)
		return nil, fmt.Errorf("create an event: %w", err)
	}
	return p, nil
}

func setRaw(h windows.Handle, baud uint32) error {
	if err := windows.SetupComm(h, comBuffer, comBuffer); err != nil {
		return fmt.Errorf("set the buffer sizes: %w", err)
	}
	var dcb windows.DCB
	dcb.DCBlength = uint32(unsafe.Sizeof(dcb))
	if err := windows.GetCommState(h, &dcb); err != nil {
		return fmt.Errorf("get the port state: %w", err)
	}
	dcb.BaudRate = baud
	dcb.ByteSize = 8
	dcb.Parity = windows.NOPARITY
	dcb.StopBits = windows.ONESTOPBIT
	// Binary, no parity check, no CTS/DSR/XON flow control, no error
	// character, no abort on error; DTR and RTS on.
	dcb.Flags = dcbBinary | windows.DTR_CONTROL_ENABLE | windows.RTS_CONTROL_ENABLE
	if err := windows.SetCommState(h, &dcb); err != nil {
		return fmt.Errorf("set the port state: %w", err)
	}
	// MAXDWORD for the interval and the multiplier makes ReadFile return
	// at once with the octets there are, wait for the first octet when
	// there are none, and give up with none after readPoll.
	t := windows.CommTimeouts{
		ReadIntervalTimeout:        windows.INFINITE,
		ReadTotalTimeoutMultiplier: windows.INFINITE,
		ReadTotalTimeoutConstant:   readPoll,
		WriteTotalTimeoutConstant:  writeWait,
	}
	if err := windows.SetCommTimeouts(h, &t); err != nil {
		return fmt.Errorf("set the timeouts: %w", err)
	}
	if err := windows.PurgeComm(h, windows.PURGE_RXABORT|windows.PURGE_RXCLEAR|
		windows.PURGE_TXABORT|windows.PURGE_TXCLEAR); err != nil {
		return fmt.Errorf("flush: %w", err)
	}
	return nil
}

// overlapped runs one overlapped ReadFile or WriteFile and waits for it.
func (p *comPort) overlapped(ov *windows.Overlapped, op func() error) (int, error) {
	if err := op(); err != nil && !errors.Is(err, windows.ERROR_IO_PENDING) {
		return 0, err
	}
	var n uint32
	if err := windows.GetOverlappedResult(p.h, ov, &n, true); err != nil {
		return int(n), err
	}
	return int(n), nil
}

func (p *comPort) Read(b []byte) (int, error) {
	p.rmu.Lock()
	defer p.rmu.Unlock()
	if len(b) == 0 {
		return 0, nil
	}
	buf := p.rbuf[:min(len(b), len(p.rbuf))]
	for {
		if p.closed.Load() {
			return 0, os.ErrClosed
		}
		n, err := p.overlapped(&p.rov, func() error { return windows.ReadFile(p.h, buf, nil, &p.rov) })
		if err != nil {
			if p.closed.Load() {
				return 0, os.ErrClosed
			}
			return 0, fmt.Errorf("read %s: %w", p.path, err)
		}
		if n > 0 {
			return copy(b, buf[:n]), nil
		}
	}
}

func (p *comPort) Write(b []byte) (int, error) {
	p.wmu.Lock()
	defer p.wmu.Unlock()
	done := 0
	for done < len(b) {
		if p.closed.Load() {
			return done, os.ErrClosed
		}
		buf := p.wbuf[:copy(p.wbuf, b[done:])]
		n, err := p.overlapped(&p.wov, func() error { return windows.WriteFile(p.h, buf, nil, &p.wov) })
		done += n
		if err != nil {
			if p.closed.Load() {
				return done, os.ErrClosed
			}
			return done, fmt.Errorf("write %s: %w", p.path, err)
		}
	}
	return done, nil
}

// Close cancels the I/O that waits, waits for Read and Write to return,
// and closes the port.
func (p *comPort) Close() error {
	p.closeOnce.Do(func() {
		p.closed.Store(true)
		// Cancel until Read and Write have returned: one may have started
		// its ReadFile or WriteFile after it saw the port open but after
		// an earlier cancel.
		for _, mu := range []*sync.Mutex{&p.rmu, &p.wmu} {
			for !mu.TryLock() {
				_ = windows.CancelIoEx(p.h, nil)
				time.Sleep(time.Millisecond)
			}
		}
		defer p.rmu.Unlock()
		defer p.wmu.Unlock()
		p.closeErr = windows.CloseHandle(p.h)
		_ = windows.CloseHandle(p.rov.HEvent)
		_ = windows.CloseHandle(p.wov.HEvent)
	})
	return p.closeErr
}
