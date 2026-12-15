// Package ganache models the B7W644 clock independently of its LED controller.
package ganache

import "time"

// Frame uses logical segments a..g in bits 0..6. A driver maps these to its wiring.
type Frame struct {
	Digits [4]byte
	Colon  bool
}

var segments = [10]byte{0x3f, 0x06, 0x5b, 0x4f, 0x66, 0x6d, 0x7d, 0x07, 0x7f, 0x6f}

// Clock uses the caller's time zone. The zero Frame blanks the display.
func Clock(at time.Time, use24Hour bool) Frame {
	h, m, _ := at.Clock()
	if !use24Hour {
		h = (h+11)%12 + 1
	}
	f := Frame{Colon: true, Digits: [4]byte{
		segments[h/10], segments[h%10], segments[m/10], segments[m%10],
	}}
	if !use24Hour && h < 10 {
		f.Digits[0] = 0
	}
	return f
}
