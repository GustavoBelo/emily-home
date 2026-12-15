package main

import (
	"context"
	"encoding/binary"
	"encoding/json"
	"io"
	"os"
	"os/exec"
	"sync"
	"time"
)

type recognizer struct {
	mu     sync.Mutex
	cmd    *exec.Cmd
	input  io.WriteCloser
	output *json.Decoder
}

func startRecognizer(ctx context.Context, python, adapter string) (*recognizer, error) {
	cmd := exec.CommandContext(ctx, python, "-B", adapter, "transcribe")
	cmd.Stderr = os.Stderr
	input, err := cmd.StdinPipe()
	if err != nil {
		return nil, err
	}
	output, err := cmd.StdoutPipe()
	if err != nil {
		input.Close()
		return nil, err
	}
	if err := cmd.Start(); err != nil {
		return nil, err
	}
	return &recognizer{cmd: cmd, input: input, output: json.NewDecoder(output)}, nil
}

func (r *recognizer) transcribe(session, turn context.Context, pcm []byte) (string, error) {
	r.mu.Lock()
	defer r.mu.Unlock()
	if err := turn.Err(); err != nil {
		return "", err
	}
	// Complete the exchange even after barge-in so the next turn can reuse Whisper.
	ctx, cancel := context.WithTimeout(session, 25*time.Second)
	defer cancel()
	disarm := context.AfterFunc(ctx, func() { _ = r.cmd.Process.Kill() })
	defer disarm()
	if err := binary.Write(r.input, binary.LittleEndian, uint32(len(pcm))); err != nil {
		return "", err
	}
	if _, err := r.input.Write(pcm); err != nil {
		return "", err
	}
	var transcript string
	err := r.output.Decode(&transcript)
	return transcript, err
}

func (r *recognizer) close() {
	_ = r.input.Close()
	_ = r.cmd.Wait()
}
