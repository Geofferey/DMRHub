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
	"slices"

	"golang.org/x/sys/windows"
	"golang.org/x/sys/windows/registry"
)

// serialComm is the registry key where the serial drivers list the COM
// ports that are there now: each value names a kernel device, such as
// \Device\USBSER000, and holds its COM port.
const serialComm = `HARDWARE\DEVICEMAP\SERIALCOMM`

// SerialPorts returns the COM ports of this host, in the order of their
// numbers, each with the kernel device behind it. It leaves out a port
// whose device is gone: a driver can leave its port in the registry when
// the device is unplugged, but Windows takes away the COM name.
func SerialPorts() []SerialPort {
	k, err := registry.OpenKey(registry.LOCAL_MACHINE, serialComm, registry.QUERY_VALUE)
	if err != nil {
		return []SerialPort{}
	}
	defer func() { _ = k.Close() }()
	names, err := k.ReadValueNames(0)
	if err != nil {
		return []SerialPort{}
	}
	out := make([]SerialPort, 0, len(names))
	for _, name := range names {
		com, _, err := k.GetStringValue(name)
		if err != nil || com == "" || !present(com) {
			continue
		}
		out = append(out, SerialPort{Path: com, Device: name})
	}
	slices.SortFunc(out, func(a, b SerialPort) int { return byNumber(a.Path, b.Path) })
	return out
}

// present reports whether Windows has the COM name com now.
func present(com string) bool {
	name, err := windows.UTF16PtrFromString(com)
	if err != nil {
		return false
	}
	var target [windows.MAX_PATH]uint16
	n, err := windows.QueryDosDevice(name, &target[0], uint32(len(target)))
	return err == nil && n > 0
}
