//go:build darwin

package main

import (
	"bytes"
	"encoding/binary"
	"fmt"
	"strings"

	"golang.org/x/sys/unix"
)

func readProcessArgs(pid int) ([]string, error) {
	args, _, err := readDarwinProcargs(pid)
	return args, err
}

func readProcessEnv(pid int) (map[string]string, error) {
	_, env, err := readDarwinProcargs(pid)
	return env, err
}

func readDarwinProcargs(pid int) ([]string, map[string]string, error) {
	if pid <= 0 {
		return nil, nil, fmt.Errorf("无效进程 ID")
	}
	buf, err := unix.SysctlRaw("kern.procargs2", pid)
	if err != nil {
		return nil, nil, err
	}
	if len(buf) < 4 {
		return nil, nil, fmt.Errorf("进程 %d 参数块过短", pid)
	}
	argc := int(binary.LittleEndian.Uint32(buf[:4]))
	rest := buf[4:]
	if i := bytes.IndexByte(rest, 0); i >= 0 {
		rest = rest[i+1:]
	}
	for len(rest) > 0 && rest[0] == 0 {
		rest = rest[1:]
	}
	args := make([]string, 0, argc)
	for len(args) < argc {
		i := bytes.IndexByte(rest, 0)
		if i < 0 {
			break
		}
		args = append(args, string(rest[:i]))
		rest = rest[i+1:]
	}
	if len(args) == 0 {
		return nil, nil, fmt.Errorf("进程 %d 命令行为空", pid)
	}
	env := map[string]string{}
	for len(rest) > 0 {
		i := bytes.IndexByte(rest, 0)
		if i < 0 {
			break
		}
		item := string(rest[:i])
		rest = rest[i+1:]
		if item == "" {
			continue
		}
		if k, v, ok := strings.Cut(item, "="); ok && k != "" {
			env[k] = v
		}
	}
	return args, env, nil
}
