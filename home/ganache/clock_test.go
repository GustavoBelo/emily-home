package ganache

import (
	"testing"
	"time"
)

func TestClock(t *testing.T) {
	for _, tc := range []struct {
		h, m  int
		use24 bool
		want  [4]byte
	}{
		{0, 0, true, [4]byte{0x3f, 0x3f, 0x3f, 0x3f}},
		{0, 1, false, [4]byte{0x06, 0x5b, 0x3f, 0x06}},
		{12, 0, false, [4]byte{0x06, 0x5b, 0x3f, 0x3f}},
		{13, 5, false, [4]byte{0, 0x06, 0x3f, 0x6d}},
		{23, 59, true, [4]byte{0x5b, 0x4f, 0x6d, 0x6f}},
	} {
		at := time.Date(2000, 1, 1, tc.h, tc.m, 0, 0, time.FixedZone("test", 3600))
		if got := Clock(at, tc.use24); !got.Colon || got.Digits != tc.want {
			t.Errorf("%v (24h=%t): got %+v, want %x with colon", at, tc.use24, got, tc.want)
		}
	}
}
