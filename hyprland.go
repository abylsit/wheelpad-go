package main

import (
	"bufio"
	"context"
	"net"
	"os"
	"path/filepath"
	"strings"
	"time"
)

var hyprCancelPrefixes = []string{
	"workspace>>",
	"workspacev2>>",
	"activewindow>>",
	"activewindowv2>>",
	"focusedmon>>",
	"focusedmonv2>>",
	"activespecial>>",
	"activespecialv2>>",
}

func hyprlandEventSocketPath() string {
	sig := os.Getenv("HYPRLAND_INSTANCE_SIGNATURE")
	if sig == "" {
		return ""
	}
	runtimeDir := os.Getenv("XDG_RUNTIME_DIR")
	if runtimeDir == "" {
		runtimeDir = "/tmp"
	}
	return filepath.Join(runtimeDir, "hypr", sig, ".socket2.sock")
}

func shouldCancelInertiaOnHyprEvent(line string) bool {
	for _, prefix := range hyprCancelPrefixes {
		if strings.HasPrefix(line, prefix) {
			return true
		}
	}
	return false
}

func watchHyprlandSocket(ctx context.Context, sockPath string, onCancel func()) {
	if sockPath == "" {
		return
	}
	dialer := &net.Dialer{Timeout: 2 * time.Second}
	for {
		if ctx.Err() != nil {
			return
		}
		conn, err := dialer.DialContext(ctx, "unix", sockPath)
		if err != nil {
			if ctx.Err() != nil {
				return
			}
			logDebug("Hyprland IPC connect failed: %v", err)
			select {
			case <-ctx.Done():
				return
			case <-time.After(time.Second):
			}
			continue
		}

		done := make(chan struct{})
		go func() {
			select {
			case <-ctx.Done():
				conn.Close()
			case <-done:
			}
		}()

		scanner := bufio.NewScanner(conn)
		for scanner.Scan() {
			if shouldCancelInertiaOnHyprEvent(scanner.Text()) {
				logDebug("Cancelling inertia on Hyprland event: %s", scanner.Text())
				onCancel()
			}
		}

		close(done)
		conn.Close()

		if ctx.Err() != nil {
			return
		}
		select {
		case <-ctx.Done():
			return
		case <-time.After(time.Second):
		}
	}
}

func startHyprlandFocusWatcher(ctx context.Context, onCancel func()) {
	path := hyprlandEventSocketPath()
	if path == "" {
		return
	}
	logInfo("Hyprland focus watcher enabled: %s", path)
	go watchHyprlandSocket(ctx, path, onCancel)
}
