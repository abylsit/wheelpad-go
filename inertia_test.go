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
