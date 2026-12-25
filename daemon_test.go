package main

import (
	"math"
	"sync"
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

// contact is one finger at an angle on a radius-235 circle; the zero value is lifted.
type contact struct {
	down  bool
	angle float64
}

func newTwoFingerDaemon() *WheelpadDaemon {
	return &WheelpadDaemon{
		cfgWp: WheelpadConfig{
			CenterX: 264, CenterY: 264, Deadzone: 195, Sensitivity: 0.05, HiresStep: 8,
		},
		primarySlot: -1,
		scrollSign:  1,
	}
}

// touchFrame feeds one multitouch report through the daemon as the kernel would send it.
func touchFrame(d *WheelpadDaemon, contacts ...contact) {
	send := func(ty evdev.EvType, code evdev.EvCode, value int32) {
		e := evdev.InputEvent{Type: ty, Code: code, Value: value}
		d.buffer = append(d.buffer, e)
		d.updatePosition(&e)
	}
	down := func() (count int) {
		for _, s := range d.slots {
			if s.active {
				count++
			}
		}
		return count
	}
	before := down()
	for i, c := range contacts {
		wasDown := d.slots[i].active
		send(evdev.EV_ABS, evdev.ABS_MT_SLOT, int32(i))
		if !c.down {
			if wasDown {
				send(evdev.EV_ABS, evdev.ABS_MT_TRACKING_ID, -1)
			}
			continue
		}
		if !wasDown {
			send(evdev.EV_ABS, evdev.ABS_MT_TRACKING_ID, int32(100+i))
		}
		send(evdev.EV_ABS, evdev.ABS_MT_POSITION_X, int32(math.Round(264+235*math.Cos(c.angle))))
		send(evdev.EV_ABS, evdev.ABS_MT_POSITION_Y, int32(math.Round(264+235*math.Sin(c.angle))))
	}
	after := down()
	if before == 0 && after > 0 {
		send(evdev.EV_KEY, evdev.BTN_TOUCH, 1)
	} else if before > 0 && after == 0 {
		send(evdev.EV_KEY, evdev.BTN_TOUCH, 0)
	}
	d.processFrame()
	d.buffer = d.buffer[:0]
}

// land starts a gesture. The engine is only present for that frame, because
// scrolling with one would write to a device the tests do not have.
func land(d *WheelpadDaemon, contacts ...contact) {
	d.inertia = &InertiaEngine{}
	touchFrame(d, contacts...)
	d.inertia = nil
}

func TestEitherFingerScrollsWhileOtherRests(t *testing.T) {
	for _, tc := range []struct {
		name  string
		mover int
		step  float64
		want  int32
	}{
		{"first finger moves", 0, 0.03, -1},
		{"second finger moves", 1, 0.03, -1},
		{"second finger moves back", 1, -0.03, 1},
		{"second finger moves very slowly", 1, 0.006, -1},
	} {
		t.Run(tc.name, func(t *testing.T) {
			d := newTwoFingerDaemon()
			c := []contact{{true, 2.4}, {true, 0.8}}
			land(d, c...)
			for i := 0; i < 20; i++ {
				c[tc.mover].angle += tc.step
				// The resting finger still reports a little sensor noise.
				c[1-tc.mover].angle += 0.004 * float64(1-2*(i%2))
				touchFrame(d, c...)
			}
			if d.primarySlot != tc.mover {
				t.Fatalf("following finger %d, want %d", d.primarySlot, tc.mover)
			}
			if !d.lastHorizontal || d.lastDirection != tc.want {
				t.Fatalf("horizontal=%v direction=%d, want true %d", d.lastHorizontal, d.lastDirection, tc.want)
			}
		})
	}
}

func TestCirclingTogetherKeepsOneSource(t *testing.T) {
	d := newTwoFingerDaemon()
	a := contact{true, 2.4}
	b := contact{true, 0.8}
	land(d, a, b)
	for i := 0; i < 20; i++ {
		a.angle += 0.03
		b.angle += 0.035
		touchFrame(d, a, b)
		if d.primarySlot != 0 {
			t.Fatalf("frame %d: source jumped to finger %d", i, d.primarySlot)
		}
	}
}

func TestFingerInsideDeadzoneNeverTakesOver(t *testing.T) {
	d := newTwoFingerDaemon()
	land(d, contact{true, 2.4})
	d.slots[1] = slotState{active: true, fresh: true, x: 274, y: 264}
	touchFrame(d, contact{true, 2.4})
	d.slots[1].x, d.slots[1].y = 264, 274 // a quarter turn, right next to the center
	touchFrame(d, contact{true, 2.4})
	if d.primarySlot != 0 {
		t.Fatalf("following finger %d, want 0", d.primarySlot)
	}
}

func TestLiftingOneFingerKeepsAxis(t *testing.T) {
	for _, tc := range []struct {
		name           string
		verticalFrames int
		wantHorizontal bool
	}{
		{"sideways from the start", 0, true},
		{"began as a vertical scroll", 10, false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			d := newTwoFingerDaemon()
			a := contact{true, 2.4}
			b := contact{true, 0.8}
			land(d, a)
			for i := 0; i < tc.verticalFrames; i++ {
				a.angle += 0.05
				touchFrame(d, a)
			}
			for i := 0; i < 10; i++ {
				a.angle += 0.05
				touchFrame(d, a, b)
			}
			if !d.lastHorizontal {
				t.Fatal("two fingers did not scroll sideways")
			}
			for i := 0; i < 10; i++ {
				a.angle += 0.05
				touchFrame(d, a, contact{})
			}
			if d.lastHorizontal != tc.wantHorizontal {
				t.Fatalf("horizontal=%v, want %v", d.lastHorizontal, tc.wantHorizontal)
			}
		})
	}
}

func TestScrollingFingerLiftsBeforeRestingOne(t *testing.T) {
	rest := contact{true, 2.4}
	setup := func(moved time.Duration) (*WheelpadDaemon, *InertiaEngine) {
		d := newTwoFingerDaemon()
		land(d, rest, contact{true, 0.8})
		now := time.Now()
		d.primarySlot = 1
		d.lastHorizontal = true
		d.lastAngularVelocity = 8
		d.lastMoveTime = now.Add(-moved)
		d.velSamples = []angleSample{{now.Add(-moved - 20*time.Millisecond), 0.1}, {now.Add(-moved), 0.1}}
		// The hour-long interval keeps the glide from writing to a device.
		engine := &InertiaEngine{enabled: true, minVelocity: 3, interval: time.Hour, writeMutex: &sync.Mutex{}}
		d.inertia = engine
		return d, engine
	}

	t.Run("flick glides on after the resting finger lifts", func(t *testing.T) {
		d, engine := setup(0)
		defer engine.Stop()
		touchFrame(d, rest, contact{})
		if engine.cancelFn == nil {
			t.Fatal("flick did not start a glide")
		}
		touchFrame(d, contact{}, contact{})
		if engine.cancelFn == nil {
			t.Fatal("lifting the resting finger cancelled the glide")
		}
	})
	t.Run("landing again stops the glide", func(t *testing.T) {
		d, engine := setup(0)
		defer engine.Stop()
		touchFrame(d, rest, contact{})
		touchFrame(d, rest, contact{true, 0.8})
		if engine.cancelFn != nil {
			t.Fatal("glide kept running under a new touch")
		}
	})
	t.Run("stopped finger leaves no speed behind", func(t *testing.T) {
		d, engine := setup(time.Second)
		defer engine.Stop()
		touchFrame(d, rest, contact{})
		touchFrame(d, contact{}, contact{})
		if engine.cancelFn != nil {
			t.Fatal("stale speed started a glide")
		}
	})
}

func TestRestingFingerNeedsDeliberateTurnToTakeOver(t *testing.T) {
	for _, tc := range []struct {
		name  string
		shift float64
		want  bool
	}{
		{"hand shifts during a flick", 0.1, false},
		{"finger starts turning", 0.4, true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			d := newTwoFingerDaemon()
			rest := contact{true, 2.4}
			land(d, rest, contact{true, 0.8})
			touchFrame(d, rest, contact{true, 1.0})
			if d.primarySlot != 1 {
				t.Fatalf("following finger %d, want 1", d.primarySlot)
			}
			for i := 0; i < 10; i++ {
				rest.angle += tc.shift / 10
				touchFrame(d, rest, contact{})
			}
			if d.scrollMoved != tc.want {
				t.Fatalf("resting finger scrolls: %v, want %v", d.scrollMoved, tc.want)
			}
		})
	}
}

func TestDriftBetweenStrokesDoesNotScrollOnLanding(t *testing.T) {
	d := newTwoFingerDaemon()
	rest := contact{true, 2.4}
	land(d, rest, contact{true, 0.8})
	touchFrame(d, rest, contact{true, 1.0})
	touchFrame(d, rest, contact{})
	rest.angle += 0.1
	touchFrame(d, rest, contact{})
	touchFrame(d, rest, contact{true, 0.8})
	touchFrame(d, rest, contact{true, 0.8})
	if d.scrollMoved || d.scrollAccum != 0 {
		t.Fatalf("landing scrolled by the resting finger's drift (accum %v)", d.scrollAccum)
	}
}

// flicking returns a daemon whose finger in the given slot is mid-flick, with an engine
// whose hour-long interval keeps a glide from writing to a device.
func flicking(slot int, contacts ...contact) (*WheelpadDaemon, *InertiaEngine) {
	d := newTwoFingerDaemon()
	land(d, contacts...)
	now := time.Now()
	d.primarySlot = slot
	d.lastAngularVelocity = 8
	d.lastMoveTime = now
	d.velSamples = []angleSample{{now.Add(-20 * time.Millisecond), 0.1}, {now, 0.1}}
	engine := &InertiaEngine{enabled: true, minVelocity: 3, interval: time.Hour, writeMutex: &sync.Mutex{}}
	d.inertia = engine
	return d, engine
}

func TestLandingInTheFrameOfALiftDoesNotGlide(t *testing.T) {
	a, b := contact{true, 2.4}, contact{true, 0.8}
	for _, tc := range []struct {
		name          string
		flicker       int
		before, after []contact
	}{
		{"third finger lands", 1, []contact{a, b, {}}, []contact{a, {}, {true, 0.4}}},
		{"one finger swaps for another", 0, []contact{a, {}}, []contact{{}, b}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			d, engine := flicking(tc.flicker, tc.before...)
			defer engine.Stop()
			touchFrame(d, tc.after...)
			if engine.cancelFn != nil || d.takeoverGuard {
				t.Fatalf("glide=%v guard=%v, want neither", engine.cancelFn != nil, d.takeoverGuard)
			}
		})
	}
}

func TestReplacedFingerDoesNotInheritSpeed(t *testing.T) {
	d, engine := flicking(0, contact{true, 2.4})
	defer engine.Stop()
	// The slot gets a new tracking ID without a lift in between.
	d.updatePosition(&evdev.InputEvent{Type: evdev.EV_ABS, Code: evdev.ABS_MT_SLOT, Value: 0})
	d.updatePosition(&evdev.InputEvent{Type: evdev.EV_ABS, Code: evdev.ABS_MT_TRACKING_ID, Value: 500})
	touchFrame(d, contact{true, 0.8})
	touchFrame(d, contact{})
	if engine.cancelFn != nil {
		t.Fatal("a finger that never moved started a glide")
	}
}

func TestCenterFingerNeverScrollsAfterRimFingerLifts(t *testing.T) {
	d, engine := flicking(0, contact{true, 2.4})
	defer engine.Stop()
	d.slots[1] = slotState{active: true, x: 274, y: 264}
	touchFrame(d, contact{})
	if engine.cancelFn == nil {
		t.Fatal("flick did not glide")
	}
	for _, p := range [][2]int{{264, 274}, {254, 264}, {264, 254}} {
		d.slots[1].x, d.slots[1].y = p[0], p[1]
		touchFrame(d, contact{})
	}
	if d.primarySlot != -1 || d.scrollMoved || engine.cancelFn == nil {
		t.Fatalf("center finger took over: slot=%d scrolled=%v glide=%v", d.primarySlot, d.scrollMoved, engine.cancelFn != nil)
	}
}

func TestBriefCenterTouchDoesNotLockSideways(t *testing.T) {
	d := newTwoFingerDaemon()
	a := contact{true, 2.4}
	land(d, a)
	d.slots[1] = slotState{active: true, x: 274, y: 264}
	a.angle += 0.05
	touchFrame(d, a)
	d.slots[1].active = false
	for i := 0; i < 5; i++ {
		a.angle += 0.05
		touchFrame(d, a)
	}
	if d.lastHorizontal {
		t.Fatal("vertical scroll stayed sideways after a brief center touch")
	}
}
