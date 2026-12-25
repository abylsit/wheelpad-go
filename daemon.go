package main

import (
	"math"
	"sync"
	"time"

	"github.com/holoplot/go-evdev"
)

const maxSlots = 10

// A pause before lift means the gesture stopped rather than flicked.
const inertiaReleaseTimeout = 100 * time.Millisecond

// Angle changes smaller than this (radians) are sensor jitter from a resting finger.
const restJitter = 0.02

// velocityWindow is the rolling window used to smooth angular velocity.
const velocityWindow = 60 * time.Millisecond

type angleSample struct {
	at    time.Time
	delta float64
}

// Vertical turning (radians) below which a gesture still counts as sideways from the start,
// so the first finger settling before the second one lands does not matter.
const settleTravel = 0.1

// takeoverTravel is how far (radians) a resting finger must turn before it scrolls once the
// scrolling finger lifted. Hands shift during a flick, and that must not cancel the glide.
const takeoverTravel = 0.15

type slotState struct {
	active bool
	fresh  bool // landed in the current frame
	onRim  bool // landed outside the deadzone
	x, y   int

	// Angle at the start of the current comparison window, see followMovingFinger.
	refAngle float64
}

type WheelpadDaemon struct {
	cfgWp    WheelpadConfig
	cfgSpeed SpeedConfig

	pad     *evdev.InputDevice
	vPad    *VirtualDevice
	vScroll *evdev.InputDevice
	inertia *InertiaEngine

	writeMutex  *sync.Mutex
	cleanupOnce sync.Once
	closed      bool

	buffer []evdev.InputEvent

	isTouching bool
	scrollMode bool

	fingerCount  int
	hasLastAngle bool
	lastAngle    float64
	lastTime     time.Time

	// The finger's last real movement, which may be below the scroll sensitivity.
	lastMoveAngle float64
	lastMoveTime  time.Time

	lastDirection       int32
	lastHorizontal      bool
	lastAngularVelocity float64

	currentX int
	currentY int

	slot           int
	primarySlot    int
	hasMT          bool
	slots          [maxSlots]slotState
	scrollAccum    float64
	scrollMoved    bool
	prevHorizontal bool
	velSamples     []angleSample

	verticalTravel  float64
	stickHorizontal bool
	takeoverGuard   bool

	scrollSign int32
}

// NewWheelpadDaemon instantiates the WheelpadDaemon, establishing grabs and virtual devices.
func NewWheelpadDaemon(devicePath string, cfg Config) (*WheelpadDaemon, error) {
	pad, err := evdev.Open(devicePath)
	if err != nil {
		return nil, err
	}

	err = pad.Grab()
	if err != nil {
		pad.Close()
		return nil, err
	}

	// Virtual touchpad for forwarding normal events (copies physical device capabilities)
	vPad, err := CloneDeviceCustom("LetsNote-Virtual-Touchpad", pad)
	if err != nil {
		pad.Ungrab()
		pad.Close()
		return nil, err
	}

	// Capabilities for virtual scroll: relative vertical and horizontal scroll
	scrollCapabilities := map[evdev.EvType][]evdev.EvCode{
		evdev.EV_REL: {
			evdev.REL_WHEEL,
			evdev.REL_WHEEL_HI_RES,
			evdev.REL_HWHEEL,
			evdev.REL_HWHEEL_HI_RES,
		},
	}

	scrollID := evdev.InputID{
		BusType: 0x03, // USB or virtual standard
		Vendor:  0x0001,
		Product: 0x0001,
		Version: 1,
	}

	vScroll, err := evdev.CreateDevice("LetsNote-Virtual-Wheel", scrollID, scrollCapabilities)
	if err != nil {
		vPad.Close()
		pad.Ungrab()
		pad.Close()
		return nil, err
	}

	writeMutex := &sync.Mutex{}
	inertia := NewInertiaEngine(vScroll, writeMutex, cfg.Inertia)
	inertia.horizontalGain = cfg.Wheelpad.HorizontalGain

	var scrollSign int32 = 1
	if cfg.Wheelpad.NaturalScroll {
		scrollSign = -1
	}

	daemon := &WheelpadDaemon{
		cfgWp:    cfg.Wheelpad,
		cfgSpeed: cfg.Speed,

		pad:     pad,
		vPad:    vPad,
		vScroll: vScroll,
		inertia: inertia,

		writeMutex: writeMutex,

		buffer: make([]evdev.InputEvent, 0, 128),

		isTouching: false,
		scrollMode: false,

		fingerCount:  0,
		hasLastAngle: false,

		lastDirection:       1,
		lastHorizontal:      false,
		lastAngularVelocity: 0.0,

		currentX:    cfg.Wheelpad.CenterX,
		currentY:    cfg.Wheelpad.CenterY,
		primarySlot: -1,

		scrollSign: scrollSign,
	}

	name, _ := pad.Name()
	logInfo("デーモン起動: %s (%s)", name, devicePath)
	return daemon, nil
}

// Cleanup releases grabs and closes both virtual and physical devices safely.
func (d *WheelpadDaemon) Cleanup() {
	d.cleanupOnce.Do(func() {
		if d.inertia != nil {
			d.inertia.Stop()
		}
		if d.pad != nil {
			d.pad.Ungrab()
		}
		if d.writeMutex != nil {
			d.writeMutex.Lock()
			d.closed = true
			if d.vPad != nil {
				d.vPad.Close()
			}
			if d.vScroll != nil {
				d.vScroll.Close()
			}
			d.writeMutex.Unlock()
		} else {
			d.closed = true
			if d.vPad != nil {
				d.vPad.Close()
			}
			if d.vScroll != nil {
				d.vScroll.Close()
			}
		}
		if d.pad != nil {
			d.pad.Close()
		}
	})
}

// Run starts the main read loop.
func (d *WheelpadDaemon) Run() error {
	for {
		event, err := d.pad.ReadOne()
		if err != nil {
			return err
		}

		// Copy the struct value to prevent pointer/buffer reuse bugs in evdev
		d.buffer = append(d.buffer, *event)
		d.updatePosition(event)

		if event.Type == evdev.EV_SYN && event.Code == evdev.SYN_REPORT {
			d.processFrame()
			d.buffer = d.buffer[:0]
		}
	}
}

func (d *WheelpadDaemon) updatePosition(event *evdev.InputEvent) {
	if event.Type != evdev.EV_ABS {
		return
	}
	switch event.Code {
	case evdev.ABS_MT_SLOT:
		if event.Value >= 0 && int(event.Value) < maxSlots {
			d.slot = int(event.Value)
		}
	case evdev.ABS_MT_TRACKING_ID:
		d.hasMT = true
		d.slots[d.slot].active = event.Value >= 0
		d.slots[d.slot].fresh = event.Value >= 0
	case evdev.ABS_MT_POSITION_X:
		d.slots[d.slot].x = int(event.Value)
	case evdev.ABS_MT_POSITION_Y:
		d.slots[d.slot].y = int(event.Value)
	}
}

func (d *WheelpadDaemon) angleAt(x, y int) float64 {
	return math.Atan2(float64(y-d.cfgWp.CenterY), float64(x-d.cfgWp.CenterX))
}

func (d *WheelpadDaemon) isOnRim(x, y int) bool {
	return math.Hypot(float64(x-d.cfgWp.CenterX), float64(y-d.cfgWp.CenterY)) > d.cfgWp.Deadzone
}

// primaryPosition keeps following one finger until it lifts or another one takes over.
// Switching to a different slot resets the angle baseline to avoid a jump spike on lift.
func (d *WheelpadDaemon) primaryPosition() {
	landed := false
	for i := range d.slots {
		s := &d.slots[i]
		if s.active && s.fresh {
			landed = true
			s.onRim = d.isOnRim(s.x, s.y)
			if i == d.primarySlot {
				d.primarySlot = -1 // lifted and replaced within one frame
			}
		}
		s.fresh = false
	}
	if landed {
		// With another finger still resting, BTN_TOUCH does not report this landing.
		if d.inertia != nil {
			d.inertia.Stop()
		}
		if d.takeoverGuard {
			// Forget what the resting finger drifted between strokes.
			d.takeoverGuard = false
			d.hasLastAngle = false
		}
		d.resetRefAngles()
	}

	if d.primarySlot < 0 || !d.slots[d.primarySlot].active {
		if d.lowestActiveSlot(false) < 0 {
			d.primarySlot = -1
			return
		}
		if d.primarySlot >= 0 && d.scrollMode && !landed {
			// The scrolling finger lifted while another one rests: a flick glides from here.
			d.startGlide(time.Now())
			d.takeoverGuard = true
		}
		// A scroll gesture without a rim finger left has nothing to follow.
		d.primarySlot = d.lowestActiveSlot(d.scrollMode)
		d.lastAngularVelocity = 0
		d.hasLastAngle = false
		d.scrollAccum = 0
		d.scrollMoved = false
		d.velSamples = d.velSamples[:0]
		d.resetRefAngles()
	} else if d.scrollMode {
		d.followMovingFinger()
	}
	if d.primarySlot >= 0 {
		d.currentX, d.currentY = d.slots[d.primarySlot].x, d.slots[d.primarySlot].y
	}
}

// lowestActiveSlot returns -1 without a match. Angles near the center are meaningless,
// so scrolling only considers fingers that landed on the rim.
func (d *WheelpadDaemon) lowestActiveSlot(rimOnly bool) int {
	for i, s := range d.slots {
		if s.active && (s.onRim || !rimOnly) {
			return i
		}
	}
	return -1
}

func (d *WheelpadDaemon) rimFingers() int {
	count := 0
	for _, s := range d.slots {
		if s.active && s.onRim {
			count++
		}
	}
	return count
}

func (d *WheelpadDaemon) resetRefAngles() {
	for i := range d.slots {
		d.slots[i].refAngle = d.angleAt(d.slots[i].x, d.slots[i].y)
	}
}

// followMovingFinger lets one finger rest on the rim while another one scrolls.
// Travel is compared over a shared window that ends once any rim finger really moves:
// a finger takes over only if it clearly out-turned the current one, so two fingers
// circling together keep a single, steady source.
func (d *WheelpadDaemon) followMovingFinger() {
	travel := func(s slotState) float64 {
		return math.Abs(normalizeAngle(d.angleAt(s.x, s.y) - s.refAngle))
	}
	own := travel(d.slots[d.primarySlot])
	mover, moved := -1, 0.0
	for i, s := range d.slots {
		if i == d.primarySlot || !s.active || !s.onRim {
			continue
		}
		if t := travel(s); t >= restJitter && t > moved {
			mover, moved = i, t
		}
	}

	if mover >= 0 && moved > 2*own {
		d.primarySlot = mover
		// Start from the window's angle so the movement that triggered this still scrolls.
		d.lastAngle = d.slots[mover].refAngle
		d.lastMoveAngle = d.lastAngle
		d.hasLastAngle = true
		d.scrollMoved = true
		d.velSamples = d.velSamples[:0]
	}
	if mover >= 0 || own >= restJitter {
		d.resetRefAngles()
	}
}

// startGlide starts inertia at the release speed. Without any speed it leaves a glide
// alone that began when the scrolling finger lifted ahead of the resting one.
func (d *WheelpadDaemon) startGlide(now time.Time) {
	velocity := d.releaseVelocity(now)
	logDebug("スクロールモード終了、慣性トリガー: velocity=%.2f horizontal=%v", velocity, d.lastHorizontal)
	if velocity == 0 || d.inertia == nil {
		return
	}
	d.inertia.Trigger(velocity, d.lastDirection, d.lastHorizontal, d.cfgWp.HiresStep)
}

func (d *WheelpadDaemon) processFrame() {
	d.primaryPosition()
	d.detectFingerCount()
	if d.detectTouchChange() {
		return
	}

	if d.scrollMode && d.isTouching {
		if d.primarySlot >= 0 {
			d.handleScroll()
		}
	} else if !d.scrollMode {
		d.forwardEvents()
	}
}

func (d *WheelpadDaemon) detectTouchChange() bool {
	for _, e := range d.buffer {
		if e.Type == evdev.EV_KEY && e.Code == evdev.BTN_TOUCH {
			d.isTouching = e.Value == 1
			logDebug("BTN_TOUCH 変化: isTouching=%v", d.isTouching)

			if d.isTouching {
				// Cancel any active inertia when a new touch begins
				d.inertia.Stop()

				logDebug("タッチ開始座標: X=%d, Y=%d (デッドゾーン=%.2f)", d.currentX, d.currentY, d.cfgWp.Deadzone)
				if d.isOnRim(d.currentX, d.currentY) {
					d.scrollMode = true
					d.lastAngle = d.angleAt(d.currentX, d.currentY)
					d.hasLastAngle = true
					d.lastTime = time.Now()
					d.lastMoveAngle, d.lastMoveTime = d.lastAngle, d.lastTime
					d.lastAngularVelocity = 0.0
					d.scrollAccum = 0
					d.scrollMoved = false
					d.velSamples = d.velSamples[:0]
					d.prevHorizontal = d.fingerCount >= 2
					d.verticalTravel = 0
					d.stickHorizontal = false
					logDebug("スクロールモード開始")
				} else {
					d.scrollMode = false
					logDebug("ノーマルモード開始 (デッドゾーン内)")
				}
			} else {
				logDebug("タッチ終了: scrollMode=%v", d.scrollMode)
				if d.scrollMode {
					// Trigger inertia scrolling when fingers are lifted from scroll mode
					d.startGlide(time.Now())
					d.scrollMode = false
					d.hasLastAngle = false
					d.primarySlot = -1
					d.scrollAccum = 0
					d.scrollMoved = false
					d.velSamples = d.velSamples[:0]
					d.buffer = d.buffer[:0]
					return true
				}
				d.scrollMode = false
				d.primarySlot = -1
				d.scrollAccum = 0
				d.scrollMoved = false
				d.velSamples = d.velSamples[:0]
			}
		}
	}
	return false
}

// lastTime advances only for movement large enough to scroll, so slow but steady
// motion can go longer than the timeout between steps. Judge the pause by the
// last real movement instead; frames may stop entirely while a finger rests.
func (d *WheelpadDaemon) releaseVelocity(now time.Time) float64 {
	if d.lastMoveTime.IsZero() || now.Sub(d.lastMoveTime) >= inertiaReleaseTimeout {
		return 0
	}
	if len(d.velSamples) > 0 {
		v, dirSign := d.smoothedVelocity(now)
		if dirSign != 0 {
			var raw int32 = 1
			if dirSign > 0 {
				raw = -1
			}
			d.lastDirection = raw * d.scrollSign
		}
		return v
	}
	return d.lastAngularVelocity
}

func (d *WheelpadDaemon) recordAngleSample(now time.Time, delta float64) {
	d.velSamples = append(d.velSamples, angleSample{at: now, delta: delta})
	cutoff := now.Add(-velocityWindow)
	drop := 0
	for drop < len(d.velSamples) && d.velSamples[drop].at.Before(cutoff) {
		drop++
	}
	if drop > 0 {
		copy(d.velSamples, d.velSamples[drop:])
		d.velSamples = d.velSamples[:len(d.velSamples)-drop]
	}
}

func (d *WheelpadDaemon) smoothedVelocity(now time.Time) (speed float64, dirSign float64) {
	cutoff := now.Add(-velocityWindow)
	drop := 0
	for drop < len(d.velSamples) && d.velSamples[drop].at.Before(cutoff) {
		drop++
	}
	if drop > 0 {
		copy(d.velSamples, d.velSamples[drop:])
		d.velSamples = d.velSamples[:len(d.velSamples)-drop]
	}
	if len(d.velSamples) == 0 {
		return 0, 0
	}
	var sum float64
	for _, s := range d.velSamples {
		sum += s.delta
	}
	dt := now.Sub(d.velSamples[0].at).Seconds()
	if dt < 0.016 {
		dt = 0.016
	}
	if sum > 0 {
		dirSign = 1
	} else if sum < 0 {
		dirSign = -1
	}
	return math.Abs(sum) / dt, dirSign
}

func (d *WheelpadDaemon) detectFingerCount() {
	if d.hasMT {
		count := 0
		for _, s := range d.slots {
			if s.active {
				count++
			}
		}
		d.fingerCount = count
		return
	}
	var fingerDown bool
	if d.fingerCount == 1 {
		fingerDown = true
	}
	for _, e := range d.buffer {
		if e.Type == evdev.EV_KEY {
			if e.Code == evdev.BTN_TOOL_FINGER {
				if e.Value != 0 {
					fingerDown = true
					if d.fingerCount < 2 {
						d.fingerCount = 1
					}
				} else {
					fingerDown = false
					if d.fingerCount < 2 {
						d.fingerCount = 0
					}
				}
			} else if e.Code == evdev.BTN_TOOL_DOUBLETAP {
				if e.Value != 0 {
					d.fingerCount = 2
				} else if d.fingerCount >= 2 {
					if fingerDown {
						d.fingerCount = 1
					} else {
						d.fingerCount = 0
					}
				}
			}
		}
	}
}

func (d *WheelpadDaemon) handleScroll() {
	currentAngle := d.angleAt(d.currentX, d.currentY)
	now := time.Now()

	if !d.hasLastAngle {
		d.lastAngle = currentAngle
		d.hasLastAngle = true
		d.lastTime = now
		d.lastMoveAngle, d.lastMoveTime = currentAngle, now
		d.scrollAccum = 0
		d.scrollMoved = false
		d.velSamples = d.velSamples[:0]
		return
	}

	if d.takeoverGuard {
		if math.Abs(normalizeAngle(currentAngle-d.lastAngle)) < takeoverTravel {
			return
		}
		// A deliberate turn: scroll from here instead of jumping by the guarded travel.
		d.takeoverGuard = false
		d.lastAngle, d.lastTime = currentAngle, now
		d.lastMoveAngle, d.lastMoveTime = currentAngle, now
		return
	}

	if math.Abs(normalizeAngle(currentAngle-d.lastMoveAngle)) >= restJitter {
		d.lastMoveAngle, d.lastMoveTime = currentAngle, now
	}

	angleDiff := normalizeAngle(currentAngle - d.lastAngle)

	if !d.scrollMoved {
		if math.Abs(angleDiff) < restJitter {
			return
		}
		d.scrollMoved = true
	}

	d.lastAngle = currentAngle
	d.lastTime = now

	if angleDiff == 0 {
		return
	}

	// A gesture that began sideways stays sideways when one finger lifts early.
	horizontal := d.fingerCount >= 2 || d.stickHorizontal
	if !horizontal {
		d.verticalTravel += math.Abs(angleDiff)
	} else if d.verticalTravel < settleTravel && d.rimFingers() >= 2 {
		d.stickHorizontal = true
	}
	if horizontal != d.prevHorizontal {
		d.scrollAccum = 0
		d.velSamples = d.velSamples[:0]
		d.prevHorizontal = horizontal
	}

	d.recordAngleSample(now, angleDiff)
	angularVelocity, _ := d.smoothedVelocity(now)
	mult := calcSmoothSpeedMultiplier(angularVelocity, d.cfgSpeed.Thresholds)

	if d.cfgWp.Sensitivity <= 0 || d.cfgWp.HiresStep <= 0 {
		return
	}

	hiresPerRad := float64(d.cfgWp.HiresStep) / d.cfgWp.Sensitivity
	var rawSign float64 = 1
	if angleDiff > 0 {
		rawSign = -1
	}

	d.scrollAccum += rawSign * float64(d.scrollSign) * math.Abs(angleDiff) * hiresPerRad * mult
	emit := int32(math.Trunc(d.scrollAccum))
	if emit != 0 {
		d.scrollAccum -= float64(emit)
		var dir int32 = 1
		if emit < 0 {
			dir = -1
		}
		d.lastDirection = dir
		d.lastHorizontal = horizontal
		d.lastAngularVelocity = angularVelocity
		if d.inertia != nil {
			// A glide may still run from a finger that lifted while this one stayed.
			d.inertia.Stop()
			d.inertia.writeScroll(emit, horizontal)
		}
	}
}

func (d *WheelpadDaemon) forwardEvents() {
	if d.writeMutex != nil {
		d.writeMutex.Lock()
		defer d.writeMutex.Unlock()
	}
	if d.closed || d.vPad == nil {
		return
	}
	for _, e := range d.buffer {
		// Forward regular touchpad inputs to the virtual touchpad
		d.vPad.WriteOne(&e)
	}
}

func normalizeAngle(diff float64) float64 {
	if diff > math.Pi {
		diff -= 2 * math.Pi
	} else if diff < -math.Pi {
		diff += 2 * math.Pi
	}
	return diff
}

func calcSmoothSpeedMultiplier(angularVelocity float64, thresholds []Threshold) float64 {
	if angularVelocity <= 0 || len(thresholds) == 0 {
		return 1.0
	}
	// Walk thresholds in ascending velocity order regardless of input order.
	points := make([]Threshold, 0, len(thresholds))
	for _, t := range thresholds {
		if t.Velocity > 0 {
			points = append(points, t)
		}
	}
	if len(points) == 0 {
		return 1.0
	}
	// Insertion sort ascending (threshold lists are tiny).
	for i := 1; i < len(points); i++ {
		key := points[i]
		j := i - 1
		for j >= 0 && points[j].Velocity > key.Velocity {
			points[j+1] = points[j]
			j--
		}
		points[j+1] = key
	}

	prevV, prevM := 0.0, 1.0
	for _, p := range points {
		curV, curM := p.Velocity, float64(p.Multiplier)
		if angularVelocity <= curV {
			span := curV - prevV
			if span <= 0 {
				return curM
			}
			frac := (angularVelocity - prevV) / span
			return prevM + frac*(curM-prevM)
		}
		prevV, prevM = curV, curM
	}
	return prevM
}

func calcSpeedMultiplier(angularVelocity float64, thresholds []Threshold) int32 {
	for _, entry := range thresholds {
		if angularVelocity >= entry.Velocity {
			return entry.Multiplier
		}
	}
	return 1
}
