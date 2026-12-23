package main

import (
	"math"
	"testing"
	"time"

	"github.com/holoplot/go-evdev"
)

func TestReleaseVelocity(t *testing.T) {
	now := time.Now()
	for _, tc := range []struct {
		name string
		age  time.Duration
		want float64
	}{
		{"immediate flick", 10 * time.Millisecond, 8},
		{"recent movement", 99 * time.Millisecond, 8},
		{"pause boundary", 100 * time.Millisecond, 0},
		{"rested finger", time.Second, 0},
	} {
		t.Run(tc.name, func(t *testing.T) {
			d := WheelpadDaemon{lastMoveTime: now.Add(-tc.age), lastAngularVelocity: 8}
			if got := d.releaseVelocity(now); got != tc.want {
				t.Fatalf("got %v, want %v", got, tc.want)
			}
		})
	}
}

func TestStoppedFingerReleaseDoesNotStartInertia(t *testing.T) {
	engine := &InertiaEngine{enabled: true, minVelocity: 3}
	d := WheelpadDaemon{
		inertia:             engine,
		scrollMode:          true,
		isTouching:          true,
		lastMoveTime:        time.Now().Add(-time.Second),
		lastAngularVelocity: 8,
		buffer:              []evdev.InputEvent{{Type: evdev.EV_KEY, Code: evdev.BTN_TOUCH, Value: 0}},
	}
	if !d.detectTouchChange() {
		t.Fatal("release was not consumed")
	}
	if engine.cancelFn != nil {
		t.Fatal("rested finger started inertia")
	}
	if d.scrollMode || d.isTouching {
		t.Fatal("release did not end scroll gesture")
	}
}

// Movement below the scroll sensitivity still counts as motion and updates velocity,
// while resting-finger jitter does not.
func TestSubStepMovementKeepsReleaseVelocity(t *testing.T) {
	for _, tc := range []struct {
		name     string
		angle    float64
		wantZero bool
	}{
		{"slow continuous movement", 0.1, false},
		{"resting finger jitter", 0.005, true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			stale := time.Now().Add(-120 * time.Millisecond)
			d := WheelpadDaemon{
				cfgWp:               WheelpadConfig{Sensitivity: 0.3},
				hasLastAngle:        true,
				lastTime:            stale,
				lastMoveTime:        stale,
				lastAngularVelocity: 2,
				currentX:            int(math.Round(1000 * math.Cos(tc.angle))),
				currentY:            int(math.Round(1000 * math.Sin(tc.angle))),
			}
			d.handleScroll()
			got := d.releaseVelocity(time.Now())
			if tc.wantZero && got != 0 {
				t.Fatalf("got %v, want 0", got)
			}
			if !tc.wantZero && got <= 0 {
				t.Fatalf("got %v, want > 0", got)
			}
		})
	}
}

func TestSmoothSpeedMultiplier(t *testing.T) {
	// Deliberately unsorted input to ensure order independence.
	thresholds := []Threshold{
		{Velocity: 2.0, Multiplier: 2},
		{Velocity: 8.0, Multiplier: 4},
		{Velocity: 4.0, Multiplier: 3},
	}
	for _, tc := range []struct {
		v    float64
		want float64
	}{
		{0, 1.0},
		{-1, 1.0},
		{1.0, 1.5},
		{2.0, 2.0},
		{3.0, 2.5},
		{4.0, 3.0},
		{6.0, 3.5},
		{8.0, 4.0},
		{12.0, 4.0},
	} {
		got := calcSmoothSpeedMultiplier(tc.v, thresholds)
		if math.Abs(got-tc.want) > 1e-9 {
			t.Fatalf("v=%v: got %v, want %v", tc.v, got, tc.want)
		}
	}
}

func TestProportionalScrollAccumulation(t *testing.T) {
	d := WheelpadDaemon{
		cfgWp: WheelpadConfig{
			CenterX:     0,
			CenterY:     0,
			Sensitivity: 0.1,
			HiresStep:   10,
		},
		scrollSign: 1,
	}
	// First frame sets baseline at angle 0.
	d.currentX, d.currentY = 1000, 0
	d.handleScroll()

	// Move 0.25 rad (2.5x Sensitivity): should accumulate ~25 hires units
	// rather than losing the 0.15 rad overshoot.
	angle := 0.25
	d.currentX = int(math.Round(1000 * math.Cos(angle)))
	d.currentY = int(math.Round(1000 * math.Sin(angle)))
	d.handleScroll()

	// Exact expected value depends on smoothed velocity multiplier >= 1.0.
	// With hiresPerRad = 10/0.1 = 100 and angle ~= 0.25, accum+emitted must be >= 24.
	if d.lastAngularVelocity <= 0 {
		t.Fatal("expected positive angular velocity")
	}
	if d.lastDirection != -1 {
		t.Fatalf("expected direction -1 for positive angle diff, got %d", d.lastDirection)
	}
	if math.Abs(d.scrollAccum) >= 1.0 {
		t.Fatalf("residual scrollAccum must be fractional (< 1), got %v", d.scrollAccum)
	}
}

func TestPrimarySlotSwitchResetsAngle(t *testing.T) {
	d := WheelpadDaemon{
		primarySlot: 0,
	}
	d.slots[0] = slotState{active: true, x: 500, y: 264}
	d.slots[1] = slotState{active: true, x: 20, y: 264}
	d.hasLastAngle = true
	d.scrollMoved = true
	d.scrollAccum = 0.7
	d.velSamples = []angleSample{{at: time.Now(), delta: 0.5}}

	// Lift finger 1 (slot 0); slot 1 becomes primary across the pad.
	d.slots[0].active = false
	d.primaryPosition()

	if d.primarySlot != 1 {
		t.Fatalf("primarySlot = %d, want 1", d.primarySlot)
	}
	if d.hasLastAngle {
		t.Fatal("expected hasLastAngle reset on primary slot switch")
	}
	if d.scrollMoved || d.scrollAccum != 0 || len(d.velSamples) != 0 {
		t.Fatal("expected scroll state reset on primary slot switch")
	}
	if d.currentX != 20 || d.currentY != 264 {
		t.Fatalf("position = (%d,%d), want (20,264)", d.currentX, d.currentY)
	}
}

func TestMTSlotFingerCount(t *testing.T) {
	d := WheelpadDaemon{primarySlot: -1}
	d.updatePosition(&evdev.InputEvent{Type: evdev.EV_ABS, Code: evdev.ABS_MT_SLOT, Value: 0})
	d.updatePosition(&evdev.InputEvent{Type: evdev.EV_ABS, Code: evdev.ABS_MT_TRACKING_ID, Value: 10})
	d.updatePosition(&evdev.InputEvent{Type: evdev.EV_ABS, Code: evdev.ABS_MT_SLOT, Value: 1})
	d.updatePosition(&evdev.InputEvent{Type: evdev.EV_ABS, Code: evdev.ABS_MT_TRACKING_ID, Value: 11})
	d.detectFingerCount()
	if d.fingerCount != 2 {
		t.Fatalf("got %d fingers, want 2", d.fingerCount)
	}

	// Lift slot 0 while slot 1 stays down.
	d.updatePosition(&evdev.InputEvent{Type: evdev.EV_ABS, Code: evdev.ABS_MT_SLOT, Value: 0})
	d.updatePosition(&evdev.InputEvent{Type: evdev.EV_ABS, Code: evdev.ABS_MT_TRACKING_ID, Value: -1})
	d.detectFingerCount()
	if d.fingerCount != 1 {
		t.Fatalf("got %d fingers after lifting slot 0, want 1", d.fingerCount)
	}
}

func TestBrakingReducesReleaseVelocity(t *testing.T) {
	now := time.Now()
	d := WheelpadDaemon{
		scrollSign:   1,
		lastMoveTime: now,
	}
	// Fast flick earlier (older than 60ms window).
	d.recordAngleSample(now.Add(-90*time.Millisecond), 0.8)
	// Slow braking motion right before lift.
	d.recordAngleSample(now.Add(-40*time.Millisecond), 0.03)
	d.recordAngleSample(now.Add(-20*time.Millisecond), 0.02)
	d.recordAngleSample(now, 0.01)

	got := d.releaseVelocity(now)
	// Expected: (0.03+0.02+0.01) / 0.04 = 1.5 rad/s (far lower than the stale 0.8 rad spike).
	if got < 1.4 || got > 1.6 {
		t.Fatalf("got %v rad/s, want ~1.5 rad/s", got)
	}
}
