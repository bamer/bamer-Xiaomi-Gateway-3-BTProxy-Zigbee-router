package main

// The gateway's LED and button, for the Zigbee router's endpoints.
//
// LED: one RGB LED on three GPIOs (red 57, green 56, blue 54), as /bin/set_led.sh drives them: each colour only on
// or off, so 7 colours. Xiaomi's basic_gw also sets them (blue: running) but leaves a value written here alone.
// Button: /dev/input/event0 ("lumi_key", key code 102). basic_gw reads it too (without a grab), so every reader gets
// every event. The driver reports value 0 when the button goes down and 1 when it comes up (recorded on the device).

import (
	"encoding/binary"
	"io"
	"os"
	"strings"
	"sync"
	"time"
)

var ledPins = [3]string{"/sys/class/gpio/gpio57/value", "/sys/class/gpio/gpio56/value", "/sys/class/gpio/gpio54/value"}

type gatewayLED struct {
	mu             sync.Mutex
	identify       chan struct{} // closed to end the running blink
	until          time.Time     // end of the running blink
	saved          [3]bool       // the LED before the blink
	colour         [3]bool       // what "on" lights when the LED is dark
	permitActive   bool          // true while a pairing window is open
	permitForever  bool          // true for permit duration 0xFF
	permitUntil    time.Time     // end of the pairing window (when !permitForever)
	permitColour   [3]bool       // blink colour while pairing is open
	permitInterval time.Duration // blink interval while pairing is open
}

func newGatewayLED() *gatewayLED { return &gatewayLED{colour: [3]bool{true, true, true}} }

// shown is what the LED shows (during a blink: what it showed before it).
func (l *gatewayLED) shown() [3]bool {
	if l.identify != nil {
		return l.saved
	}
	return readPins()
}

func readPins() (v [3]bool) {
	for i, p := range ledPins {
		b, err := os.ReadFile(p)
		v[i] = err == nil && strings.TrimSpace(string(b)) == "1"
	}
	return
}

func writePins(v [3]bool) {
	for i, p := range ledPins {
		s := "0"
		if v[i] {
			s = "1"
		}
		if err := os.WriteFile(p, []byte(s), 0); err != nil {
			debugf("zigbee: LED: %v", err)
		}
	}
}

// On is true when any colour is lit.
func (l *gatewayLED) On() bool {
	l.mu.Lock()
	defer l.mu.Unlock()
	return l.shown() != [3]bool{}
}

// Colour is the lit colour, or when dark the one "on" lights.
func (l *gatewayLED) Colour() [3]bool {
	l.mu.Lock()
	defer l.mu.Unlock()
	if v := l.shown(); v != [3]bool{} {
		return v
	}
	return l.colour
}

// SetBase atomically stops any running blink, updates the steady colour, and lights it.
func (l *gatewayLED) SetBase(c [3]bool) {
	if c == [3]bool{} {
		return
	}
	l.mu.Lock()
	defer l.mu.Unlock()
	l.permitActive = false
	l.permitForever = false
	l.permitUntil = time.Time{}
	l.colour = c
	l.stopLocked(false)
	writePins(c)
}

// Set turns the LED on (keeping a lit colour) or off, ending a blink.
func (l *gatewayLED) Set(on bool) {
	l.mu.Lock()
	defer l.mu.Unlock()
	v := l.shown()
	l.permitActive = false
	l.permitForever = false
	l.permitUntil = time.Time{}
	l.stopLocked(false)
	switch {
	case !on:
		v = [3]bool{}
	case v == [3]bool{}:
		v = l.colour
	}
	writePins(v)
}

// SetColour sets the colour "on" lights, and shows it now when the LED is lit (after a blink, when it ends).
func (l *gatewayLED) SetColour(c [3]bool) {
	if c == [3]bool{} {
		return
	}
	l.mu.Lock()
	defer l.mu.Unlock()
	l.colour = c
	switch {
	case l.identify != nil:
		if l.saved != [3]bool{} {
			l.saved = c
		}
	case readPins() != [3]bool{}:
		writePins(c)
	}
}

func (l *gatewayLED) stopLocked(restore bool) {
	if l.identify == nil {
		return
	}
	close(l.identify)
	l.identify = nil
	if restore {
		writePins(l.saved)
	}
}

// IdentifyLeft is the time the running blink still takes.
func (l *gatewayLED) IdentifyLeft() time.Duration {
	l.mu.Lock()
	defer l.mu.Unlock()
	if l.identify == nil {
		return 0
	}
	return max(0, time.Until(l.until))
}

// Identify blinks the LED for d, then puts back what it showed; d = 0 stops a running blink.
func (l *gatewayLED) Identify(d time.Duration) {
	l.flashColour([3]bool{true, true, true}, 400*time.Millisecond, d)
}

// SetPermitBlink blinks colour while a pairing window is open (forever when forever is true),
// restoring the steady base colour when it closes or expires. d <= 0 and !forever closes it.
func (l *gatewayLED) SetPermitBlink(colour [3]bool, interval, d time.Duration, forever bool) {
	l.mu.Lock()
	defer l.mu.Unlock()
	if !forever && d <= 0 {
		l.permitActive = false
		l.permitForever = false
		l.permitUntil = time.Time{}
		l.saved = l.colour
		l.stopLocked(true)
		return
	}
	l.permitActive = true
	l.permitForever = forever
	l.permitColour = colour
	l.permitInterval = interval
	if forever {
		l.permitUntil = time.Time{}
	} else {
		l.permitUntil = time.Now().Add(d)
	}
	l.startBlinkLocked(colour, interval, d, forever, l.colour)
}

// flashColour blinks a diagnostic colour for d, then resumes any active pairing blink or restores the previous state.
func (l *gatewayLED) flashColour(colour [3]bool, interval, d time.Duration) {
	l.mu.Lock()
	defer l.mu.Unlock()
	if d <= 0 {
		if l.permitActive && (l.permitForever || time.Now().Before(l.permitUntil)) {
			l.resumePermitLocked()
			return
		}
		l.stopLocked(true)
		return
	}
	saved := l.saved
	if l.identify == nil {
		saved = readPins()
	}
	l.startBlinkLocked(colour, interval, d, false, saved)
}

func (l *gatewayLED) resumePermitLocked() {
	if l.permitForever {
		l.startBlinkLocked(l.permitColour, l.permitInterval, 0, true, l.colour)
		return
	}
	left := time.Until(l.permitUntil)
	if left <= 0 {
		l.permitActive = false
		l.saved = l.colour
		l.stopLocked(true)
		return
	}
	l.startBlinkLocked(l.permitColour, l.permitInterval, left, false, l.colour)
}

func (l *gatewayLED) startBlinkLocked(colour [3]bool, interval, d time.Duration, forever bool, restore [3]bool) {
	if l.identify != nil {
		close(l.identify)
	}
	l.saved = restore
	stop := make(chan struct{})
	l.identify = stop
	if forever {
		l.until = time.Time{}
	} else {
		l.until = time.Now().Add(d)
	}
	// Light the blink colour immediately so short pairing windows show feedback without waiting a full interval.
	writePins(colour)
	go func() {
		t := time.NewTicker(interval)
		defer t.Stop()
		var end <-chan time.Time
		if !forever {
			timer := time.NewTimer(d)
			defer timer.Stop()
			end = timer.C
		}
		lit := true
		for {
			select {
			case <-stop:
				return
			case <-end:
				l.mu.Lock()
				if l.identify == stop {
					if l.permitActive && (l.permitForever || time.Now().Before(l.permitUntil)) {
						l.resumePermitLocked()
					} else {
						l.permitActive = false
						l.permitForever = false
						l.stopLocked(true)
					}
				}
				l.mu.Unlock()
				return
			case <-t.C:
				lit = !lit
				l.mu.Lock()
				if l.identify == stop {
					if lit {
						writePins(colour)
					} else {
						writePins([3]bool{})
					}
				}
				l.mu.Unlock()
			}
		}
	}()
}

type buttonEvent uint8

const (
	buttonShort buttonEvent = iota
	buttonLong
)

type buttonAction string

const (
	buttonSingle    buttonAction = "single"
	buttonDouble    buttonAction = "double"
	buttonTriple    buttonAction = "triple"
	buttonMultiple  buttonAction = "multiple"
	buttonLongPress buttonAction = "long"
)

type buttonClassifier struct{ count int }

func (c *buttonClassifier) short() { c.count++ }

func (c *buttonClassifier) flush() (buttonAction, bool) {
	n := c.count
	c.count = 0
	switch n {
	case 0:
		return "", false
	case 1:
		return buttonSingle, true
	case 2:
		return buttonDouble, true
	case 3:
		return buttonTriple, true
	default:
		return buttonMultiple, true
	}
}

// watchButton classifies releases, then groups short presses 400 ms apart into click counts.
func watchButton(path string, actions chan<- buttonAction) {
	events := make(chan buttonEvent, 8)
	go classifyButton(events, actions)
	for {
		f, err := os.Open(path)
		if err != nil {
			debugf("zigbee: button: %v", err)
			return
		}
		readButton(f, events)
		f.Close()
		time.Sleep(5 * time.Second)
	}
}

func classifyButton(events <-chan buttonEvent, actions chan<- buttonAction) {
	var clicks buttonClassifier
	var timer *time.Timer
	var timeout <-chan time.Time
	stop := func() {
		if timer != nil {
			timer.Stop()
			timer, timeout = nil, nil
		}

	}

	for {
		select {
		case ev := <-events:
			if ev == buttonLong {
				stop()
				if action, ok := clicks.flush(); ok {
					actions <- action
				}

				actions <- buttonLongPress
				continue
			}
			clicks.short()
			stop()
			timer = time.NewTimer(400 * time.Millisecond)
			timeout = timer.C
		case <-timeout:
			if action, ok := clicks.flush(); ok {
				actions <- action
			}
			timer, timeout = nil, nil
		}

	}
}

// readButton reads 32-bit struct input_event records (time 8 bytes, type, code, value) until r fails.
// Releases under 2 s are short presses; 2-4 s are long. Longer presses stay Xiaomi's pairing/reset actions.
func readButton(r io.Reader, events chan<- buttonEvent) {
	var ev [16]byte
	var down time.Time
	for {
		if _, err := io.ReadFull(r, ev[:]); err != nil {
			debugf("zigbee: button: %v", err)
			return
		}
		typ, value := binary.LittleEndian.Uint16(ev[8:]), int32(binary.LittleEndian.Uint32(ev[12:]))
		if typ != 1 { // EV_KEY
			continue
		}
		switch value {
		case 0: // down
			down = time.Now()
		case 1: // up
			if !down.IsZero() {
				d := time.Since(down)
				event := buttonShort
				if d >= 2*time.Second && d < 4*time.Second {
					event = buttonLong
				} else if d >= 4*time.Second {
					down = time.Time{}
					continue
				}
				select {
				case events <- event:
				default:
				}
			}
			down = time.Time{}
		}
	}
}
