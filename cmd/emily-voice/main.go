package main

import (
	"bytes"
	"context"
	"encoding/binary"
	"errors"
	"flag"
	"fmt"
	"io"
	"log"
	"os"
	"os/exec"
	"os/signal"
	"strings"
	"sync"
	"sync/atomic"
	"syscall"
	"time"
	"unicode/utf8"

	"github.com/HuskerMinion/techo5-dot/voice"
)

const (
	frameBytes       = len(voice.Frame{}) * 2
	maxQuestionRunes = 1000
)

func main() {
	python := flag.String("python", "python3", "Python with the device adapter dependencies")
	adapter := flag.String("adapter", "", "Path to the device adapter")
	threshold := flag.Uint("threshold", 0, "Minimum speech RMS (0 uses the engine default)")
	flag.Parse()
	if *adapter == "" || *threshold > 32767 {
		flag.Usage()
		os.Exit(2)
	}
	token := os.Getenv("EMILY_VOICE_TOKEN")
	os.Unsetenv("EMILY_VOICE_TOKEN")
	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	defer stop()
	if err := run(ctx, *python, *adapter, token, uint16(*threshold)); err != nil && ctx.Err() == nil {
		log.Fatal(err)
	}
}

func run(ctx context.Context, python, adapter, token string, threshold uint16) error {
	ctx, cancel := context.WithCancel(ctx)
	defer cancel()
	whisper, err := startRecognizer(ctx, python, adapter)
	if err != nil {
		return fmt.Errorf("Whisper: %w", err)
	}
	defer func() {
		cancel()
		whisper.close()
	}()
	device := exec.CommandContext(ctx, python, "-B", adapter, "audio")
	device.Stderr = os.Stderr
	input, err := device.StdoutPipe()
	if err != nil {
		return err
	}
	output, err := device.StdinPipe()
	if err != nil {
		return err
	}
	if err := device.Start(); err != nil {
		return err
	}

	mic, speaker := make(chan voice.Frame), make(chan voice.Playback)
	captureDone := make(chan error, 1)
	engineDone := make(chan struct{})
	var busy atomic.Bool
	reply := replyTo(ctx, python, adapter, token, whisper)
	if os.Getenv("EMILY_VOICE_SPEAKER_GUARD") == "1" {
		answer := reply
		reply = func(turn context.Context, audio []voice.Frame, play func(voice.Frame) error) {
			busy.Store(true)
			defer busy.Store(false)
			answer(turn, audio, play)
		}
	}
	go func() {
		defer close(mic)
		captureDone <- capture(ctx, input, mic, &busy)
	}()
	go func() {
		defer close(engineDone)
		defer close(speaker)
		voice.Run(ctx, threshold, mic, reply, speaker)
	}()
	playErr := playDevice(ctx, output, speaker)
	cancel()
	captureErr := <-captureDone
	<-engineDone
	deviceErr := device.Wait()
	if playErr != nil {
		return fmt.Errorf("playback: %w", playErr)
	}
	if captureErr != nil && !errors.Is(captureErr, io.EOF) {
		return fmt.Errorf("capture: %w", captureErr)
	}
	if deviceErr != nil {
		return fmt.Errorf("audio device: %w", deviceErr)
	}
	return nil
}

func capture(ctx context.Context, input io.Reader, mic chan<- voice.Frame, busy *atomic.Bool) error {
	for {
		var frame voice.Frame
		if err := binary.Read(input, binary.LittleEndian, &frame); err != nil {
			return err
		}
		if busy.Load() {
			frame = voice.Frame{}
		}
		select {
		case mic <- frame:
		case <-ctx.Done():
			return ctx.Err()
		}
	}
}

func playDevice(ctx context.Context, output io.Writer, speaker <-chan voice.Playback) error {
	var interrupted <-chan struct{}
	var packet [1 + frameBytes]byte
	stop := func() error {
		interrupted = nil
		packet[0] = 'S'
		_, err := output.Write(packet[:1])
		return err
	}
	for {
		select {
		case <-ctx.Done():
			return ctx.Err()
		case <-interrupted:
			if err := stop(); err != nil {
				return err
			}
		case next, ok := <-speaker:
			if !ok {
				return stop()
			}
			if interrupted != nil && next.Turn.Done() != interrupted {
				if err := stop(); err != nil {
					return err
				}
			}
			if next.Turn.Err() != nil {
				continue
			}
			interrupted = next.Turn.Done()
			packet[0] = 'P'
			for index, sample := range next.Audio {
				binary.LittleEndian.PutUint16(packet[1+2*index:], uint16(sample))
			}
			if _, err := output.Write(packet[:]); err != nil {
				return err
			}
		}
	}
}

func replyTo(session context.Context, python, adapter, token string, whisper *recognizer) voice.Reply {
	var history struct {
		sync.Mutex
		question, answer string
	}
	asking := make(chan struct{}, 1)
	stage := func(ctx context.Context, name string, timeout time.Duration, input []byte) ([]byte, error) {
		start := time.Now()
		ctx, cancel := context.WithTimeout(ctx, timeout)
		defer cancel()
		cmd := exec.CommandContext(ctx, python, "-B", adapter, name)
		cmd.Stdin = bytes.NewReader(input)
		cmd.Stderr = os.Stderr
		if name == "ask" && token != "" {
			cmd.Env = append(os.Environ(), "EMILY_VOICE_TOKEN="+token)
		}
		out, err := cmd.Output()
		if err != nil && ctx.Err() == nil {
			log.Printf("%s failed: %v", name, err)
		} else if errors.Is(ctx.Err(), context.DeadlineExceeded) {
			log.Printf("%s timed out", name)
		} else if err == nil {
			log.Printf("%s %d ms", name, time.Since(start).Milliseconds())
		}
		return out, err
	}
	ask := func(turn context.Context, question string) (string, error) {
		select {
		case asking <- struct{}{}:
			defer func() { <-asking }()
		case <-turn.Done():
			return "", turn.Err()
		}
		if err := turn.Err(); err != nil {
			return "", err
		}
		history.Lock()
		prompt := withHistory(question, history.question, history.answer)
		history.Unlock()
		// Hermes can still be working after barge-in. Wait for it to finish
		// before issuing another request, even when we will discard its answer.
		answer, err := stage(session, "ask", 40*time.Second, []byte(prompt))
		return strings.TrimSpace(string(answer)), err
	}
	return func(turn context.Context, input []voice.Frame, play func(voice.Frame) error) {
		pcm := make([]byte, len(input)*frameBytes)
		for i, frame := range input {
			for j, sample := range frame {
				binary.LittleEndian.PutUint16(pcm[i*frameBytes+2*j:], uint16(sample))
			}
		}
		start := time.Now()
		transcript, err := whisper.transcribe(session, turn, pcm)
		if err != nil && turn.Err() == nil {
			log.Printf("transcribe failed: %v", err)
		}
		if err != nil || turn.Err() != nil {
			return
		}
		log.Printf("transcribe %d ms", time.Since(start).Milliseconds())
		question := strings.TrimSpace(transcript)
		if question == "" || utf8.RuneCountInString(question) > maxQuestionRunes {
			return
		}
		answer, err := ask(turn, question)
		if err != nil || answer == "" || turn.Err() != nil {
			return
		}
		audio, err := stage(turn, "synthesize", 20*time.Second, []byte(answer))
		if err != nil || len(audio) == 0 || len(audio)%2 != 0 {
			return
		}
		for offset := 0; offset < len(audio); offset += frameBytes {
			var frame voice.Frame
			samples := audio[offset:min(offset+frameBytes, len(audio))]
			for i := 0; i < len(samples)/2; i++ {
				frame[i] = int16(binary.LittleEndian.Uint16(samples[2*i:]))
			}
			if play(frame) != nil {
				return
			}
			if offset == 0 && !strings.HasPrefix(answer, "[Emily private]\n") {
				history.Lock()
				if turn.Err() == nil {
					history.question, history.answer = question, answer
				}
				history.Unlock()
			}
		}
	}
}

func withHistory(question, previous, answer string) string {
	const prefix = "Conversa anterior:\nPergunta: "
	const separator = "\nResposta: "
	const next = "\nNova pergunta: "
	limit := maxQuestionRunes - utf8.RuneCountInString(prefix+separator+next+question)
	if previous == "" || limit < 80 {
		return question
	}
	oldQuestion := []rune(previous)
	oldQuestion = oldQuestion[:min(len(oldQuestion), limit/2)]
	oldAnswer := []rune(answer)
	oldAnswer = oldAnswer[:min(len(oldAnswer), limit-len(oldQuestion))]
	return prefix + string(oldQuestion) + separator + string(oldAnswer) + next + question
}
