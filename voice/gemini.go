package voice

import (
	"context"
	"encoding/binary"
	"encoding/json"
	"errors"
	"net/http"
	"time"

	"github.com/coder/websocket"
	"github.com/coder/websocket/wsjson"
)

// LiveAudio carries mono PCM16LE at 24 kHz. Discard queued audio when Turn ends.
type LiveAudio struct {
	Turn context.Context
	PCM  []byte
}

// GeminiLive requires an external spending guard. It must authorize startup
// (nil usage) and every usage update. Only open the microphone after setup.
func GeminiLive(ctx context.Context, key string, allow func(json.RawMessage) bool, mic <-chan Frame, speaker chan<- LiveAudio) error {
	if key == "" || allow == nil || !allow(nil) {
		return errors.New("missing credentials or spending authorization")
	}
	const endpoint = "wss://generativelanguage.googleapis.com/ws/google.ai.generativelanguage.v1beta.GenerativeService.BidiGenerateContent"
	setup, cancel := context.WithTimeout(ctx, 10*time.Second)
	defer cancel()
	conn, _, err := websocket.Dial(setup, endpoint, &websocket.DialOptions{
		HTTPHeader: http.Header{"X-Goog-Api-Key": {key}},
		HTTPClient: &http.Client{CheckRedirect: func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse }},
	})
	if err != nil {
		return errors.New("live connection failed")
	}
	defer conn.CloseNow()
	return runLive(ctx, conn, allow, mic, speaker)
}

func runLive(ctx context.Context, conn *websocket.Conn, allow func(json.RawMessage) bool, mic <-chan Frame, speaker chan<- LiveAudio) error {
	ctx, stop := context.WithCancel(ctx)
	defer stop()
	setup, cancel := context.WithTimeout(ctx, 10*time.Second)
	defer cancel()
	const init = `{"setup":{"model":"models/gemini-4-live","generationConfig":{"responseModalities":["AUDIO"]}}}`
	if err := conn.Write(setup, websocket.MessageText, []byte(init)); err != nil {
		return err
	}
	var ready struct{ SetupComplete *struct{} }
	if err := wsjson.Read(setup, conn, &ready); err != nil {
		return err
	}
	if ready.SetupComplete == nil {
		return errors.New("live setup rejected")
	}
	cancel()
	done := make(chan error, 1)
	go func() {
		done <- sendMic(ctx, conn, mic)
		stop()
	}()
	err := receiveAudio(ctx, conn, allow, speaker)
	stop()
	if sendErr := <-done; sendErr != nil && !errors.Is(sendErr, context.Canceled) {
		return sendErr
	}
	return err
}

func sendMic(ctx context.Context, conn *websocket.Conn, mic <-chan Frame) error {
	for {
		select {
		case <-ctx.Done():
			return ctx.Err()
		case f, ok := <-mic:
			if !ok {
				return nil
			}
			b := make([]byte, 2*len(f))
			for i, v := range f {
				binary.LittleEndian.PutUint16(b[i*2:], uint16(v))
			}
			audio := map[string]any{"mimeType": "audio/pcm;rate=16000", "data": b}
			if err := wsjson.Write(ctx, conn, map[string]any{"realtimeInput": map[string]any{"audio": audio}}); err != nil {
				return err
			}
		}
	}
}

func receiveAudio(ctx context.Context, conn *websocket.Conn, allow func(json.RawMessage) bool, speaker chan<- LiveAudio) error {
	for {
		turn, interrupt := context.WithCancel(ctx)
		err := receiveUntilInterrupted(turn, conn, allow, speaker)
		interrupt()
		if err != nil {
			return err
		}
	}
}

func receiveUntilInterrupted(turn context.Context, conn *websocket.Conn, allow func(json.RawMessage) bool, speaker chan<- LiveAudio) error {
	for {
		var event struct {
			UsageMetadata json.RawMessage
			ServerContent struct {
				Interrupted bool
				ModelTurn   struct {
					Parts []struct {
						InlineData struct {
							MimeType string
							Data     []byte
						}
					}
				}
			}
		}
		if err := wsjson.Read(turn, conn, &event); err != nil {
			return err
		}
		if event.UsageMetadata != nil && !allow(event.UsageMetadata) {
			return errors.New("spending guard stopped session")
		}
		if event.ServerContent.Interrupted {
			return nil
		}
		for _, part := range event.ServerContent.ModelTurn.Parts {
			a := part.InlineData
			if len(a.Data) == 0 {
				continue
			}
			if a.MimeType != "audio/pcm;rate=24000" || len(a.Data)%2 != 0 {
				return errors.New("unexpected live audio format")
			}
			select {
			case speaker <- LiveAudio{turn, a.Data}:
			case <-turn.Done():
				return turn.Err()
			default:
				return errors.New("playback queue full")
			}
		}
	}
}
