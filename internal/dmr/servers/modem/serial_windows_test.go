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
	"os"
	"strings"
	"testing"
	"time"
)

func TestComPath(t *testing.T) {
	t.Parallel()
	for in, want := range map[string]string{
		"COM3":        `\\.\COM3`,
		"COM21":       `\\.\COM21`,
		`\\.\COM21`:   `\\.\COM21`,
		`\\?\USB#VID`: `\\?\USB#VID`,
	} {
		if got := comPath(in); got != want {
			t.Errorf("comPath(%q) = %q, want %q", in, got, want)
		}
	}
}

func TestOpenSerialRefusesABadSpeed(t *testing.T) {
	t.Parallel()
	if _, err := OpenSerial("COM1", 1200); !errors.Is(err, errBaud) {
		t.Fatalf("1200 baud: %v", err)
	}
}

func TestOpenSerialFailsOnAMissingPort(t *testing.T) {
	t.Parallel()
	_, err := OpenSerial("COM255", 115200)
	if err == nil || !strings.Contains(err.Error(), "COM255") {
		t.Fatalf("COM255 opened, or the error does not name it: %v", err)
	}
}

func TestSerialPortsAreInOrder(t *testing.T) {
	t.Parallel()
	ports := SerialPorts()
	for i, p := range ports {
		if !strings.HasPrefix(strings.ToUpper(p.Path), "COM") || p.Device == "" {
			t.Errorf("port %d is %+v", i, p)
		}
		if i > 0 && byNumber(ports[i-1].Path, p.Path) > 0 {
			t.Errorf("%s comes before %s", ports[i-1].Path, p.Path)
		}
	}
}

// TestComPortOnAPort runs a port that DMRHUB_TEST_COM names, such as
// COM21: a Read and a Write wait at the same time, and Close makes the
// Read that waits return. Any device does, as nothing needs to answer.
func TestComPortOnAPort(t *testing.T) {
	path := os.Getenv("DMRHUB_TEST_COM")
	if path == "" {
		t.Skip("set DMRHUB_TEST_COM to a COM port to run this test")
	}
	p, err := OpenSerial(path, 115200)
	if err != nil {
		t.Fatal(err)
	}
	read := make(chan error, 1)
	go func() {
		buf := make([]byte, 64)
		for {
			if _, err := p.Read(buf); err != nil {
				read <- err
				return
			}
		}
	}()
	time.Sleep(3 * readPoll * time.Millisecond)

	// The MMDVM get-version command: a write must not wait for the read.
	wrote := make(chan error, 1)
	go func() {
		_, err := p.Write([]byte{0xE0, 0x03, 0x00})
		wrote <- err
	}()
	select {
	case err := <-wrote:
		if err != nil {
			t.Fatalf("write: %v", err)
		}
	case <-time.After(2 * time.Second):
		t.Fatal("the write waited for the read")
	}

	closed := time.Now()
	if err := p.Close(); err != nil {
		t.Fatalf("close: %v", err)
	}
	select {
	case err := <-read:
		if !errors.Is(err, os.ErrClosed) {
			t.Fatalf("read after close: %v", err)
		}
	case <-time.After(2 * time.Second):
		t.Fatal("close did not make the read return")
	}
	if d := time.Since(closed); d > time.Second {
		t.Errorf("close took %v", d)
	}
	if _, err := p.Write([]byte{0}); !errors.Is(err, os.ErrClosed) {
		t.Errorf("write after close: %v", err)
	}
	if err := p.Close(); err != nil {
		t.Errorf("second close: %v", err)
	}
}
