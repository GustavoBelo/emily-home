package voice

import (
	"context"
	"sync"
)

// Reply streams audio to play and must return when ctx is cancelled.
// A player must discard buffered frames when their context is cancelled.
type Reply func(ctx context.Context, input []Frame, play func(Frame) error)

// Run consumes one session until capture closes or the caller revokes access.
// Set threshold to zero for the default. The caller owns both channels.
func Run(ctx context.Context, threshold uint16, mic <-chan Frame, reply Reply, speaker chan<- Playback) {
	s := Stream{Threshold: threshold}
	var workers sync.WaitGroup
	defer workers.Wait()
	defer s.Reset()
	for {
		select {
		case <-ctx.Done():
			return
		case f, ok := <-mic:
			if !ok || ctx.Err() != nil {
				return
			}
			audio, turn := s.Push(f)
			if turn == nil {
				continue
			}
			workers.Add(1)
			go func() {
				defer workers.Done()
				reply(turn, audio, func(f Frame) error {
					if err := turn.Err(); err != nil {
						return err
					}
					select {
					case <-turn.Done():
						return turn.Err()
					case speaker <- Playback{turn, f}:
						return nil
					}
				})
			}()
		}
	}
}

type Playback struct {
	Turn  context.Context
	Audio Frame
}
