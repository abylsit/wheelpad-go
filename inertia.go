package main

import (
	"context"
	"math"
	"sync"
	"time"

	"github.com/holoplot/go-evdev"
)

// InertiaEngine simulates decay/inertia scroll when finger is lifted.
type InertiaEngine struct {
	vScroll      *evdev.InputDevice
	writeMutex   *sync.Mutex
	friction     float64
	minVelocity  float64
	stopVelocity float64
	gain         float64
	// horizontalGain scales horizontal scrolling, both finger-driven and gliding, so a
	// flick carries on at the speed the finger had.
	horizontalGain     float64
	horizontalFriction float64
	interval           time.Duration
	enabled            bool

	mu        sync.Mutex
	cancelFn  context.CancelFunc
	inhibited bool
	remainder [2]int32
}

// NewInertiaEngine creates a new InertiaEngine.
func NewInertiaEngine(vScroll *evdev.InputDevice, writeMutex *sync.Mutex, cfg InertiaConfig) *InertiaEngine {
	return &InertiaEngine{
		vScroll:            vScroll,
		writeMutex:         writeMutex,
		friction:           cfg.Friction,
		horizontalFriction: cfg.HorizontalFriction,
		minVelocity:        cfg.MinVelocity,
		stopVelocity:       cfg.StopVelocity,
		gain:               cfg.Gain,
		interval:           time.Duration(cfg.Interval * float64(time.Second)),
		enabled:            cfg.Enabled,
	}
}

// Trigger starts the inertia scrolling loop. If an existing loop is active, it gets canceled first.
func (ie *InertiaEngine) Trigger(angularVelocity float64, direction int32, horizontal bool, hiresStep int32) {
	ie.mu.Lock()
	defer ie.mu.Unlock()
	ie.stopLocked()

	if !ie.enabled || ie.inhibited || math.Abs(angularVelocity) <= ie.minVelocity {
		return
	}

	ctx, cancel := context.WithCancel(context.Background())
	ie.cancelFn = cancel

	go ie.run(ctx, ie.launchVelocity(angularVelocity), direction, horizontal, hiresStep)
}

// launchVelocity scales the glide speed; configs without gain keep the release velocity.
func (ie *InertiaEngine) launchVelocity(angularVelocity float64) float64 {
	velocity := math.Abs(angularVelocity)
	if ie.gain > 0 {
		velocity *= ie.gain
	}
	return velocity
}

// Stop cancels any active inertia scrolling loop.
func (ie *InertiaEngine) Stop() {
	ie.mu.Lock()
	defer ie.mu.Unlock()

	ie.stopLocked()
}

// SetInhibited cancels momentum and prevents new glides while a WM modifier is held.
// Direct finger-driven scroll events remain available for workspace switching.
func (ie *InertiaEngine) SetInhibited(inhibited bool) {
	ie.mu.Lock()
	defer ie.mu.Unlock()
	ie.inhibited = inhibited
	if inhibited {
		ie.stopLocked()
	}
}

// Caller holds mu. Synchronize cancellation with writes so a pending timer tick
// cannot emit another momentum event after Stop or SetInhibited returns.
func (ie *InertiaEngine) stopLocked() {
	if ie.cancelFn != nil {
		ie.writeMutex.Lock()
		ie.cancelFn()
		ie.cancelFn = nil
		ie.writeMutex.Unlock()
	}
}

// stoppingVelocity keeps configs without stop_velocity compatible.
func (ie *InertiaEngine) stoppingVelocity() float64 {
	if ie.stopVelocity > 0 {
		return ie.stopVelocity
	}
	return ie.minVelocity
}

// glideFriction lets horizontal glides, which start faster by horizontalGain, slow down sooner.
func (ie *InertiaEngine) glideFriction(horizontal bool) float64 {
	if horizontal && ie.horizontalFriction > 0 {
		return ie.horizontalFriction
	}
	return ie.friction
}

// glideStep is the scroll distance for one 16 ms reference tick at the given speed.
func (ie *InertiaEngine) glideStep(velocity float64, horizontal bool, hiresStep int32) float64 {
	step := float64(hiresStep) * (velocity / 2.0)
	if horizontal && ie.horizontalGain > 0 {
		step *= ie.horizontalGain
	}
	return step
}

// run performs the periodic scroll events with fractional accumulation and rate-independent decay.
func (ie *InertiaEngine) run(ctx context.Context, velocity float64, direction int32, horizontal bool, hiresStep int32) {
	ticker := time.NewTicker(ie.interval)
	defer ticker.Stop()

	// Older configs retain their original stopping threshold.
	stopVelocity := ie.stoppingVelocity()
	refScale := ie.interval.Seconds() / 0.016
	decay := math.Pow(ie.glideFriction(horizontal), refScale)
	var accum float64

	for velocity > stopVelocity {
		select {
		case <-ctx.Done():
			return
		case <-ticker.C:
			step := ie.glideStep(velocity, horizontal, hiresStep) * refScale
			// Stop horizontal glides before clicks drift more than 300ms apart.
			if horizontal && step/ie.interval.Seconds() < 120.0/0.30 {
				return
			}
			accum += step
			emit := int32(math.Floor(accum))
			if emit > 0 {
				accum -= float64(emit)
				ie.writeScrollContext(ctx, direction*emit, horizontal)
			}

			velocity *= decay
		}
	}
}

// abs is a simple helper returning absolute value of an int32.
func abs(n int32) int32 {
	if n < 0 {
		return -n
	}
	return n
}

// wheelSteps keeps legacy detents consistent with high-resolution units (120 per detent).
func wheelSteps(remainder *int32, value int32) int32 {
	*remainder += value
	steps := *remainder / 120
	*remainder -= steps * 120
	return steps
}

// horizontalClicks turns horizontal movement into whole detents (multiples of 120).
// Ghostty rounds each horizontal event on its own, so partial detents are lost there.
// A reversal drops the leftover so the new direction responds immediately.
func horizontalClicks(remainder *int32, value int32) int32 {
	if (*remainder > 0 && value < 0) || (*remainder < 0 && value > 0) {
		*remainder = 0
	}
	return wheelSteps(remainder, value)
}

// scaleHorizontal applies horizontal_gain; unset or invalid gains leave the value alone.
func (ie *InertiaEngine) scaleHorizontal(value int32) int32 {
	if ie.horizontalGain <= 0 {
		return value
	}
	return int32(math.Round(float64(value) * ie.horizontalGain))
}

func (ie *InertiaEngine) writeScroll(value int32, horizontal bool) {
	if horizontal {
		value = ie.scaleHorizontal(value)
	}
	ie.writeScrollContext(context.Background(), value, horizontal)
}

func (ie *InertiaEngine) writeScrollContext(ctx context.Context, value int32, horizontal bool) {
	ie.writeMutex.Lock()
	defer ie.writeMutex.Unlock()
	if ctx.Err() != nil {
		return
	}
	legacy, hires := evdev.EvCode(evdev.REL_WHEEL), evdev.EvCode(evdev.REL_WHEEL_HI_RES)
	var steps int32
	if horizontal {
		legacy, hires = evdev.REL_HWHEEL, evdev.REL_HWHEEL_HI_RES
		steps = horizontalClicks(&ie.remainder[1], value)
		if steps == 0 {
			return
		}
		value = steps * 120
	} else {
		steps = wheelSteps(&ie.remainder[0], value)
	}
	if steps != 0 {
		ie.vScroll.WriteOne(&evdev.InputEvent{Type: evdev.EV_REL, Code: legacy, Value: steps})
	}
	ie.vScroll.WriteOne(&evdev.InputEvent{Type: evdev.EV_REL, Code: hires, Value: value})
	ie.vScroll.WriteOne(&evdev.InputEvent{Type: evdev.EV_SYN, Code: evdev.SYN_REPORT})
}
