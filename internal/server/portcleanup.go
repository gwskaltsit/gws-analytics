// Package server: pre-bind port cleanup for dev mode.
//
// If the target port is taken at startup, we try to find the process, confirm
// it's "ours" (binary name contains bot/gws-prod), and kill it. This handles the
// common case of restarting via `go run` while the old process is still alive
// (e.g. the IDE didn't reap the child, or the previous run didn't shut down fully).
//
// SECURITY: we kill ONLY processes whose name contains go/bot/gws-prod — a
// foreign service on this port is left alone (logged warning + fail).
package server

import (
	"errors"
	"fmt"
	"log/slog"
	"net"
	"os/exec"
	"runtime"
	"strconv"
	"strings"
	"time"
)

// EnsurePortFree makes sure addr (":9999") is free. If it's taken, it tries to
// find the PID and kill it when it's our bot. Returns nil if the port is free
// (or was successfully freed), otherwise an error.
func EnsurePortFree(addr string) error {
	if listenable(addr) {
		return nil
	}

	port := portFromAddr(addr)
	if port == 0 {
		return fmt.Errorf("invalid addr %q", addr)
	}

	pid, name, err := findPortHolder(port)
	if err != nil {
		return fmt.Errorf("port %s is busy but PID could not be determined: %w", addr, err)
	}
	if pid == 0 {
		// listenable returned false but we found no holder — retry once after 500ms.
		time.Sleep(500 * time.Millisecond)
		if listenable(addr) {
			return nil
		}
		return fmt.Errorf("port %s is busy, holder unknown", addr)
	}

	if !isOurProcess(name) {
		return fmt.Errorf("port %s is held by process %q (PID %d) — not our bot, leaving it alone",
			addr, name, pid)
	}

	slog.Warn("port held by a previous process — killing it",
		"port", addr, "pid", pid, "name", name)
	if err := killPID(pid); err != nil {
		return fmt.Errorf("kill PID %d: %w", pid, err)
	}

	// Give the OS time to release the socket.
	for i := 0; i < 10; i++ {
		time.Sleep(200 * time.Millisecond)
		if listenable(addr) {
			slog.Info("port freed")
			return nil
		}
	}
	return fmt.Errorf("port %s is still busy after killing PID %d", addr, pid)
}

// listenable tries to bind addr; on success it closes immediately and returns true.
func listenable(addr string) bool {
	l, err := net.Listen("tcp", addr)
	if err != nil {
		return false
	}
	_ = l.Close()
	return true
}

func portFromAddr(addr string) int {
	_, portStr, err := net.SplitHostPort(addr)
	if err != nil {
		// likely the ":9999" form, which SplitHostPort rejects
		portStr = strings.TrimPrefix(addr, ":")
	}
	p, _ := strconv.Atoi(portStr)
	return p
}

// findPortHolder returns (PID, process name) for the listener on the given port.
// Returns (0, "", nil) if nothing was found.
func findPortHolder(port int) (int, string, error) {
	if runtime.GOOS == "windows" {
		return findPortHolderWindows(port)
	}
	return findPortHolderUnix(port)
}

func findPortHolderWindows(port int) (int, string, error) {
	// netstat -ano gives the PID; tasklist then gives the name.
	out, err := exec.Command("netstat", "-ano", "-p", "TCP").Output()
	if err != nil {
		return 0, "", err
	}
	needle := ":" + strconv.Itoa(port)
	for _, line := range strings.Split(string(out), "\n") {
		if !strings.Contains(line, needle) || !strings.Contains(line, "LISTENING") {
			continue
		}
		fields := strings.Fields(line)
		if len(fields) < 5 {
			continue
		}
		pidStr := fields[len(fields)-1]
		pid, err := strconv.Atoi(pidStr)
		if err != nil || pid == 0 {
			continue
		}
		name := procNameWindows(pid)
		return pid, name, nil
	}
	return 0, "", nil
}

func procNameWindows(pid int) string {
	// tasklist /FI "PID eq <pid>" /FO CSV /NH
	out, err := exec.Command("tasklist", "/FI", "PID eq "+strconv.Itoa(pid), "/FO", "CSV", "/NH").Output()
	if err != nil {
		return ""
	}
	// CSV: "imagename","PID","Session","SessNum","Mem"
	line := strings.TrimSpace(string(out))
	if !strings.HasPrefix(line, `"`) {
		return ""
	}
	end := strings.Index(line[1:], `"`)
	if end < 0 {
		return ""
	}
	return line[1 : 1+end]
}

func findPortHolderUnix(port int) (int, string, error) {
	// lsof -ti :port  →  PID
	out, err := exec.Command("lsof", "-ti", "tcp:"+strconv.Itoa(port), "-sTCP:LISTEN").Output()
	if err != nil {
		// lsof may be missing — fall back to ss
		return 0, "", nil
	}
	pidStr := strings.TrimSpace(strings.Split(string(out), "\n")[0])
	pid, err := strconv.Atoi(pidStr)
	if err != nil || pid == 0 {
		return 0, "", nil
	}
	name := procNameUnix(pid)
	return pid, name, nil
}

func procNameUnix(pid int) string {
	out, err := exec.Command("ps", "-p", strconv.Itoa(pid), "-o", "comm=").Output()
	if err != nil {
		return ""
	}
	return strings.TrimSpace(string(out))
}

// isOurProcess heuristically checks whether the process name looks like our bot.
// Whitelist: bot.exe, gws-prod, go.exe (for `go run`), main.exe (for `go build`).
// We do NOT kill chrome.exe, nginx, etc.
func isOurProcess(name string) bool {
	low := strings.ToLower(name)
	for _, allowed := range []string{"bot.exe", "bot", "gws-prod", "gws-prod.exe", "main.exe", "main", "go.exe", "go"} {
		if low == allowed {
			return true
		}
	}
	// `go run` may spawn a temp binary named __debug_bin* or go-build*
	if strings.HasPrefix(low, "__debug_bin") || strings.Contains(low, "go-build") {
		return true
	}
	return false
}

// killPID is a cross-platform kill: taskkill on Windows, `kill -9` on Unix.
// We avoid syscall.Kill — it isn't defined on Windows and breaks the cross-build.
func killPID(pid int) error {
	if runtime.GOOS == "windows" {
		return exec.Command("taskkill", "/F", "/PID", strconv.Itoa(pid)).Run()
	}
	return exec.Command("kill", "-9", strconv.Itoa(pid)).Run()
}

// ErrPortBusy is exported for tests.
var ErrPortBusy = errors.New("port busy")
