//go:build windows

package main

import (
	"fmt"
	"os/exec"
	"strconv"
	"strings"
	"unicode"
	"unsafe"

	"golang.org/x/sys/windows"
)

// readProcessArgs 在 Windows 上查询目标进程的命令行参数列表。
func readProcessArgs(pid int) ([]string, error) {
	if pid <= 0 {
		return nil, fmt.Errorf("无效进程 ID")
	}
	out, err := exec.Command("powershell", "-NoProfile", "-Command", "(Get-CimInstance Win32_Process -Filter 'ProcessId="+strconv.Itoa(pid)+"').CommandLine").Output()
	if err != nil {
		return nil, err
	}
	args := splitWindowsCmdline(strings.TrimSpace(string(out)))
	if len(args) == 0 {
		return nil, fmt.Errorf("进程 %d 命令行为空", pid)
	}
	return args, nil
}

// readProcessEnv 在 Windows 上读取目标进程 PEB 中的环境变量块。
func readProcessEnv(pid int) (map[string]string, error) {
	if pid <= 0 {
		return nil, fmt.Errorf("无效进程 ID")
	}
	handle, err := windows.OpenProcess(windows.PROCESS_QUERY_INFORMATION|windows.PROCESS_VM_READ, false, uint32(pid))
	if err != nil {
		return nil, err
	}
	defer windows.CloseHandle(handle)

	var pbi windows.PROCESS_BASIC_INFORMATION
	var retLen uint32
	if err := windows.NtQueryInformationProcess(handle, windows.ProcessBasicInformation, unsafe.Pointer(&pbi), uint32(unsafe.Sizeof(pbi)), &retLen); err != nil {
		return nil, err
	}
	peb := uintptr(unsafe.Pointer(pbi.PebBaseAddress))
	if peb == 0 {
		return nil, fmt.Errorf("进程 %d 缺少 PEB", pid)
	}
	var params uintptr
	if err := readProcessUintptr(handle, peb+0x20, &params); err != nil {
		return nil, err
	}
	var envPtr uintptr
	if err := readProcessUintptr(handle, params+0x80, &envPtr); err != nil {
		return nil, err
	}
	raw, err := readProcessEnvBlock(handle, envPtr)
	if err != nil {
		return nil, err
	}
	return parseWindowsEnvBlock(raw), nil
}

// readProcessUintptr 从目标进程指定内存地址读取一个指针大小的无符号整数。
func readProcessUintptr(handle windows.Handle, addr uintptr, dest *uintptr) error {
	var n uintptr
	return windows.ReadProcessMemory(handle, addr, (*byte)(unsafe.Pointer(dest)), unsafe.Sizeof(*dest), &n)
}

// readProcessEnvBlock 从目标进程地址空间分块读取以双 NUL 结尾的 UTF-16 环境块。
func readProcessEnvBlock(handle windows.Handle, addr uintptr) ([]uint16, error) {
	const chunk = 256
	var out []uint16
	for offset := uintptr(0); offset < 1<<20; offset += chunk * 2 {
		buf := make([]uint16, chunk)
		var n uintptr
		if err := windows.ReadProcessMemory(handle, addr+offset, (*byte)(unsafe.Pointer(&buf[0])), chunk*2, &n); err != nil && len(out) == 0 {
			return nil, err
		}
		out = append(out, buf...)
		for i := 1; i < len(out); i++ {
			if out[i-1] == 0 && out[i] == 0 {
				return out[:i+1], nil
			}
		}
	}
	return nil, fmt.Errorf("进程环境块过长或无法结束")
}

// parseWindowsEnvBlock 将 UTF-16 环境块解析为环境变量键值对映射。
func parseWindowsEnvBlock(raw []uint16) map[string]string {
	out := map[string]string{}
	start := 0
	for i, v := range raw {
		if v != 0 {
			continue
		}
		if i == start {
			break
		}
		item := windows.UTF16ToString(raw[start:i])
		if k, val, ok := strings.Cut(item, "="); ok && k != "" {
			out[k] = val
		}
		start = i + 1
	}
	return out
}

// splitWindowsCmdline 按引号边界拆分 Windows 命令行字符串。
func splitWindowsCmdline(s string) []string {
	var args []string
	var b strings.Builder
	inQuote := false
	for _, r := range s {
		switch {
		case r == '"':
			inQuote = !inQuote
		case unicode.IsSpace(r) && !inQuote:
			if b.Len() > 0 {
				args = append(args, b.String())
				b.Reset()
			}
		default:
			b.WriteRune(r)
		}
	}
	if b.Len() > 0 {
		args = append(args, b.String())
	}
	return args
}
