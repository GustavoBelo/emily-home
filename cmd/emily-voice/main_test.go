package main

import (
	"context"
	"io"
	"testing"
	"time"

	"github.com/HuskerMinion/techo5-dot/voice"
)

func TestPlaybackStopsAndDiscardsOldTurn(t *testing.T) {
	session, cancel := context.WithTimeout(context.Background(), time.Second)
	defer cancel()
	old, interrupt := context.WithCancel(session)
	defer interrupt()
	next, finish := context.WithCancel(session)
	defer finish()
	speaker := make(chan voice.Playback, 3)
	reader, writer := io.Pipe()
	defer reader.Close()
	done := make(chan error, 1)
	go func() { done <- playDevice(session, writer, speaker) }()
	go func() {
		<-session.Done()
		reader.CloseWithError(session.Err())
	}()
	read := func(command byte, sample byte) {
		t.Helper()
		var header [1]byte
		if _, err := io.ReadFull(reader, header[:]); err != nil || header[0] != command {
			t.Fatalf("received command %q, wanted %q: %v", header[0], command, err)
		}
		if command == 'P' {
			var pcm [frameBytes]byte
			if _, err := io.ReadFull(reader, pcm[:]); err != nil || pcm[0] != sample {
				t.Fatalf("received sample %d, wanted %d: %v", pcm[0], sample, err)
			}
		}
	}
	speaker <- voice.Playback{Turn: old, Audio: voice.Frame{1}}
	read('P', 1)
	interrupt()
	speaker <- voice.Playback{Turn: old, Audio: voice.Frame{2}}
	speaker <- voice.Playback{Turn: next, Audio: voice.Frame{3}}
	read('S', 0)
	read('P', 3)
	close(speaker)
	read('S', 0)
	if err := <-done; err != nil {
		t.Fatal(err)
	}
}
