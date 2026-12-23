package main

import (
	"context"
	"net"
	"path/filepath"
	"sync/atomic"
	"testing"
	"time"
)

func TestShouldCancelInertiaOnHyprEvent(t *testing.T) {
	cases := []struct {
		line string
		want bool
	}{
		{"workspace>>2", true},
		{"workspacev2>>2,2", true},
		{"activewindow>>firefox,Mozilla Firefox", true},
		{"activewindowv2>>55a1b2c3", true},
		{"focusedmon>>eDP-1,1", true},
		{"focusedmonv2>>eDP-1,1", true},
		{"activespecial>>special,eDP-1", true},
		{"activespecialv2>>-99,special,eDP-1", true},
		{"windowtitle>>foo", false},
		{"openwindow>>1,2,3,4", false},
		{"submap>>resize", false},
		{"", false},
	}
	for _, tc := range cases {
		if got := shouldCancelInertiaOnHyprEvent(tc.line); got != tc.want {
			t.Errorf("shouldCancelInertiaOnHyprEvent(%q) = %v, want %v", tc.line, got, tc.want)
		}
	}
}

func TestWatchHyprlandSocketCancelsInertia(t *testing.T) {
	sockPath := filepath.Join(t.TempDir(), ".socket2.sock")
	ln, err := net.Listen("unix", sockPath)
	if err != nil {
		t.Fatal(err)
	}
	defer ln.Close()

	var cancelled atomic.Int32
	cancelCh := make(chan struct{}, 4)

	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()

	done := make(chan struct{})
	go func() {
		defer close(done)
		watchHyprlandSocket(ctx, sockPath, func() {
			cancelled.Add(1)
			cancelCh <- struct{}{}
		})
	}()

	conn, err := ln.Accept()
	if err != nil {
		t.Fatal(err)
	}
	defer conn.Close()

	if _, err := conn.Write([]byte("windowtitle>>ignored\n")); err != nil {
		t.Fatal(err)
	}
	select {
	case <-cancelCh:
		t.Fatal("non-focus event cancelled inertia")
	case <-time.After(50 * time.Millisecond):
	}

	if _, err := conn.Write([]byte("workspace>>2\n")); err != nil {
		t.Fatal(err)
	}
	select {
	case <-cancelCh:
	case <-time.After(time.Second):
		t.Fatal("workspace switch did not cancel inertia")
	}

	if got := cancelled.Load(); got != 1 {
		t.Fatalf("cancelled = %d, want 1", got)
	}

	cancel()
	select {
	case <-done:
	case <-time.After(time.Second):
		t.Fatal("watcher goroutine did not exit after ctx cancel")
	}
}
