package main

import (
	"context"
	"os"
	"sync"
	"testing"
	"time"
)

func TestWheelSteps(t *testing.T) {
	cases := []struct {
		values, want []int32
		remainder    int32
	}{
		{[]int32{60, 60, 60, 60}, []int32{0, 1, 0, 1}, 0},
		{[]int32{-60, -60, -30}, []int32{0, -1, 0}, -30},
		{[]int32{60, -60, -120, 240}, []int32{0, 0, -1, 2}, 0},
		{[]int32{300}, []int32{2}, 60},
	}
	for _, c := range cases {
		var r int32
		for i, v := range c.values {
			if got := wheelSteps(&r, v); got != c.want[i] {
				t.Fatalf("%v at %d: got %d want %d", c.values, i, got, c.want[i])
			}
		}
		if r != c.remainder {
			t.Fatalf("remainder %d want %d", r, c.remainder)
		}
	}
}

func TestSmallMovementDoesNotStartGlide(t *testing.T) {
	engine := &InertiaEngine{enabled: true, minVelocity: 3, stopVelocity: 0.2}
	for _, velocity := range []float64{0, 0.5, -2.9, 3} {
		engine.Trigger(velocity, 1, false, 10)
		if engine.cancelFn != nil {
			t.Fatalf("velocity %v started a glide", velocity)
		}
	}
}

func TestStoppingVelocity(t *testing.T) {
	for _, c := range []struct{ stop, want float64 }{{0, 3}, {-1, 3}, {0.2, 0.2}} {
		engine := &InertiaEngine{minVelocity: 3, stopVelocity: c.stop}
		if got := engine.stoppingVelocity(); got != c.want {
			t.Fatalf("stop_velocity=%v: got %v want %v", c.stop, got, c.want)
		}
	}
}

func TestInertiaConfig(t *testing.T) {
	for _, c := range []struct {
		config string
		want   float64
	}{
		{"[inertia]\nmin_velocity = 3\n", 3},
		{"[inertia]\nmin_velocity = 3\nstop_velocity = 0.2\n", 0.2},
	} {
		path := t.TempDir() + "/config.toml"
		if err := os.WriteFile(path, []byte(c.config), 0600); err != nil {
			t.Fatal(err)
		}
		cfg, err := LoadConfig(path)
		if err != nil {
			t.Fatal(err)
		}
		engine := NewInertiaEngine(nil, nil, cfg.Inertia)
		if got := engine.stoppingVelocity(); got != c.want {
			t.Fatalf("got stopping velocity %v want %v", got, c.want)
		}
	}
}

func TestModifierInhibitsMomentum(t *testing.T) {
	engine := &InertiaEngine{
		enabled: true, minVelocity: 3, interval: time.Hour,
		writeMutex: &sync.Mutex{},
	}
	defer engine.Stop()

	engine.Trigger(8, 1, false, 10)
	if engine.cancelFn == nil {
		t.Fatal("normal flick did not start momentum")
	}
	engine.SetInhibited(true)
	if engine.cancelFn != nil {
		t.Fatal("modifier press did not cancel existing momentum")
	}
	engine.Trigger(8, 1, false, 10)
	if engine.cancelFn != nil {
		t.Fatal("flick while modifier held started momentum")
	}
	engine.SetInhibited(false)
	if engine.cancelFn != nil {
		t.Fatal("modifier release resumed old momentum")
	}
	engine.Trigger(8, 1, false, 10)
	if engine.cancelFn == nil {
		t.Fatal("new flick after modifier release did not start momentum")
	}
}

func TestCancelledMomentumDoesNotWrite(t *testing.T) {
	engine := &InertiaEngine{writeMutex: &sync.Mutex{}}
	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	// vScroll is nil: a stale timer event must not attempt any device writes.
	engine.writeScrollContext(ctx, 120, false)
	if engine.remainder != [2]int32{} {
		t.Fatal("cancelled momentum changed wheel remainders")
	}
}

func TestMomentumControlsConcurrent(t *testing.T) {
	engine := &InertiaEngine{
		enabled: true, minVelocity: 3, interval: time.Hour,
		writeMutex: &sync.Mutex{},
	}
	defer engine.Stop()
	var wg sync.WaitGroup
	for i := 0; i < 4; i++ {
		wg.Add(1)
		go func() {
			defer wg.Done()
			for j := 0; j < 100; j++ {
				engine.Trigger(8, 1, false, 10)
				engine.SetInhibited(true)
				engine.SetInhibited(false)
				engine.Stop()
			}
		}()
	}
	wg.Wait()
}

func TestLaunchVelocity(t *testing.T) {
	for _, c := range []struct{ gain, want float64 }{{0, 4}, {-1, 4}, {1, 4}, {2, 8}} {
		engine := &InertiaEngine{gain: c.gain}
		if got := engine.launchVelocity(-4); got != c.want {
			t.Fatalf("gain=%v: got %v want %v", c.gain, got, c.want)
		}
	}
}

func TestHorizontalClicks(t *testing.T) {
	var r int32
	for i, c := range []struct{ value, want int32 }{
		{60, 0}, {60, 1}, {100, 0}, {-60, 0}, {-60, -1}, {240, 2},
	} {
		if got := horizontalClicks(&r, c.value); got != c.want {
			t.Fatalf("event %d: got %d want %d", i, got, c.want)
		}
	}
}

func TestScaleHorizontal(t *testing.T) {
	for _, c := range []struct {
		gain float64
		want int32
	}{{0, -10}, {-1, -10}, {1, -10}, {6, -60}} {
		engine := &InertiaEngine{horizontalGain: c.gain}
		if got := engine.scaleHorizontal(-10); got != c.want {
			t.Fatalf("gain=%v: got %d want %d", c.gain, got, c.want)
		}
	}
}

func TestConfigNormalize(t *testing.T) {
	cfg := Config{
		Wheelpad: WheelpadConfig{
			Sensitivity: 0,
			HiresStep:   -5,
		},
		Speed: SpeedConfig{
			Thresholds: []Threshold{
				{Velocity: 2.0, Multiplier: 2},
				{Velocity: 8.0, Multiplier: 4},
				{Velocity: 4.0, Multiplier: 3},
			},
		},
		Inertia: InertiaConfig{
			Friction: 1.05,
			Interval: 0,
		},
	}
	cfg.Normalize()

	if cfg.Wheelpad.Sensitivity != 0.3 {
		t.Fatalf("Sensitivity = %v, want 0.3", cfg.Wheelpad.Sensitivity)
	}
	if cfg.Wheelpad.HiresStep != 60 {
		t.Fatalf("HiresStep = %d, want 60", cfg.Wheelpad.HiresStep)
	}
	if cfg.Inertia.Friction != 0.999 {
		t.Fatalf("Friction = %v, want 0.999", cfg.Inertia.Friction)
	}
	if cfg.Inertia.Interval != 0.016 {
		t.Fatalf("Interval = %v, want 0.016", cfg.Inertia.Interval)
	}
	wantOrder := []float64{8.0, 4.0, 2.0}
	for i, w := range wantOrder {
		if cfg.Speed.Thresholds[i].Velocity != w {
			t.Fatalf("threshold[%d].Velocity = %v, want %v", i, cfg.Speed.Thresholds[i].Velocity, w)
		}
	}

	cfg.Inertia.Friction = -0.2
	cfg.Normalize()
	if cfg.Inertia.Friction != 0 {
		t.Fatalf("negative Friction = %v, want 0", cfg.Inertia.Friction)
	}
}

func TestHorizontalInertiaStopsBeforeLateClicks(t *testing.T) {
	// With hiresStep=10 and velocity=1.0 at 16ms interval:
	// step = 5 units/tick = 312.5 units/s < 400 units/s (120 / 0.30s),
	// so run() must exit on the first tick without calling writeScrollContext.
	engine := &InertiaEngine{
		enabled:      true,
		friction:     0.985,
		minVelocity:  0.1,
		stopVelocity: 0.05,
		interval:     2 * time.Millisecond,
		writeMutex:   &sync.Mutex{},
	}
	ctx, cancel := context.WithTimeout(context.Background(), 200*time.Millisecond)
	defer cancel()
	done := make(chan struct{})
	go func() {
		defer close(done)
		engine.run(ctx, 0.2, 1, true, 10)
	}()
	select {
	case <-done:
	case <-ctx.Done():
		t.Fatal("horizontal inertia did not stop cleanly before timeout")
	}
}

func TestHorizontalGlideFollowsGainAndFriction(t *testing.T) {
	for _, tc := range []struct {
		name                     string
		gain, horizontalFriction float64
		wantStep, wantFriction   float64
	}{
		{"unset keeps vertical behavior", 0, 0, 20, 0.985},
		{"gain and friction apply", 6, 0.95, 120, 0.95},
	} {
		t.Run(tc.name, func(t *testing.T) {
			ie := &InertiaEngine{friction: 0.985, horizontalGain: tc.gain, horizontalFriction: tc.horizontalFriction}
			if got := ie.glideStep(5, true, 8); got != tc.wantStep {
				t.Fatalf("horizontal step %v, want %v", got, tc.wantStep)
			}
			if got := ie.glideFriction(true); got != tc.wantFriction {
				t.Fatalf("horizontal friction %v, want %v", got, tc.wantFriction)
			}
			if ie.glideStep(5, false, 8) != 20 || ie.glideFriction(false) != 0.985 {
				t.Fatal("vertical glide changed")
			}
		})
	}
}
