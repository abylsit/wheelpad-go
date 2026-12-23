package main

import (
	"errors"
	"os"
	"syscall"
	"testing"
	"unsafe"

	"github.com/holoplot/go-evdev"
)

func TestUinputStructSizes(t *testing.T) {
	if got := unsafe.Sizeof(uinputSetup{}); got != 92 {
		t.Fatalf("uinputSetup size = %d, want 92", got)
	}
	if got := unsafe.Sizeof(uinputAbsSetup{}); got != 28 {
		t.Fatalf("uinputAbsSetup size = %d, want 28", got)
	}
}

func TestDoIoctlPreservesErrno(t *testing.T) {
	// ioctl arguments may be integer values, not memory addresses.
	if err := doIoctl(^uintptr(0), 0, uintptr(1)); !errors.Is(err, syscall.EBADF) {
		t.Fatalf("invalid descriptor: got %v, want EBADF", err)
	}
}

func TestUinputBitIoctls(t *testing.T) {
	if os.Getenv("WHEELPAD_TEST_UINPUT") != "1" {
		t.Skip("set WHEELPAD_TEST_UINPUT=1 to configure an isolated uinput descriptor")
	}
	// Configure only: never create a device, grab physical input or send events.
	file, err := os.OpenFile("/dev/uinput", os.O_WRONLY|syscall.O_NONBLOCK, 0)
	if err != nil {
		t.Fatal(err)
	}
	defer file.Close()
	for _, tc := range []struct {
		name string
		set  func(uintptr, uintptr) error
		bit  uintptr
	}{
		{"event", ioctlUISETEVBIT, 1}, // EV_KEY
		{"key", ioctlUISETKEYBIT, 30}, // KEY_A
		{"relative", ioctlUISETRELBIT, 0},
		{"absolute", ioctlUISETABSBIT, 0},
		{"misc", ioctlUISETMSCBIT, 0},
		{"led", ioctlUISETLEDBIT, 0},
		{"sound", ioctlUISETSNDBIT, 0},
		{"force-feedback", ioctlUISETFFBIT, 0x50}, // FF_RUMBLE
		{"switch", ioctlUISETSWBIT, 0},
		{"property", ioctlUISETPROPBIT, 0},
	} {
		t.Run(tc.name, func(t *testing.T) {
			if err := tc.set(file.Fd(), tc.bit); err != nil {
				t.Fatalf("set bit %d: %v", tc.bit, err)
			}
		})
	}
	t.Run("abs-setup", func(t *testing.T) {
		if err := ioctlUISETEVBIT(file.Fd(), 0x03); err != nil { // EV_ABS
			t.Fatalf("set EV_ABS: %v", err)
		}
		abs := uinputAbsSetup{
			Code: 0, // ABS_X
			Absinfo: evdev.AbsInfo{
				Minimum:    0,
				Maximum:    528,
				Resolution: 12,
			},
		}
		if err := ioctlUIABSSETUP(file.Fd(), &abs); err != nil {
			t.Fatalf("UI_ABS_SETUP: %v", err)
		}
	})
	t.Run("dev-setup", func(t *testing.T) {
		var setup uinputSetup
		setup.ID = evdev.InputID{BusType: 0x18, Vendor: 0x06cb, Product: 0xcdea, Version: 0x0100}
		copy(setup.Name[:], "wheelpad-test-virtual")
		if err := ioctlUIDEVSETUP(file.Fd(), &setup); err != nil {
			t.Fatalf("UI_DEV_SETUP: %v", err)
		}
	})
}
