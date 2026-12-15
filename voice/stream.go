// Package voice segments mono PCM for hands-free clients.
package voice

import "context"

// Frame holds 20 ms at 16 kHz. Clients supply echo-cancelled samples.
type Frame [320]int16

// Stream belongs to one authorized session. Call Push and Reset serially.
// Threshold is the minimum RMS amplitude, in signed PCM units.
type Stream struct {
	Threshold   uint16
	frames      []Frame
	loud, quiet int
	cancel      context.CancelFunc
}

// Push returns a complete utterance and its playback context, or nil, nil.
// Stop and flush playback on cancellation. Independent tasks must not inherit
// this context: interrupting a spoken reply should not abort a user's work.
func (s *Stream) Push(f Frame) ([]Frame, context.Context) {
	var power int64
	for _, v := range f {
		power += int64(v) * int64(v)
	}
	level := s.Threshold
	if level == 0 {
		level = 600
	}
	active := power >= int64(level)*int64(level)*int64(len(f))
	if s.loud < 3 {
		if !active {
			s.loud = 0
			s.frames = s.frames[:0]
			return nil, nil
		}
		s.loud++
		if s.loud == 3 && s.cancel != nil {
			s.cancel()
			s.cancel = nil
		}
	}
	s.frames = append(s.frames, f)
	if active {
		s.quiet = 0
	} else {
		s.quiet++
	}
	// End on 500 ms of silence; bound capture even with sustained noise.
	if s.quiet < 25 && len(s.frames) < 1500 {
		return nil, nil
	}
	out := s.frames[:len(s.frames)-s.quiet]
	s.frames, s.loud, s.quiet = nil, 0, 0
	ctx, cancel := context.WithCancel(context.Background())
	s.cancel = cancel
	return out, ctx
}

// Reset on mute, lock, disconnect, or audio focus loss.
func (s *Stream) Reset() {
	if s.cancel != nil {
		s.cancel()
	}
	*s = Stream{Threshold: s.Threshold}
}
