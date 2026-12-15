package voice

import (
	"context"
	"encoding/json"
	"github.com/coder/websocket"
	"github.com/coder/websocket/wsjson"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"
)

func TestLiveSession(t *testing.T) {
	ctx, cancel := context.WithTimeout(context.Background(), 3*time.Second)
	defer cancel()
	if GeminiLive(ctx, "test", nil, nil, nil) == nil {
		t.Fatal("missing guard accepted")
	}
	mic := make(chan Frame, 1)
	mic <- Frame{-2}
	speaker := make(chan LiveAudio, 1)
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		c, err := websocket.Accept(w, r, nil)
		if err != nil {
			t.Error(err)
			return
		}
		defer c.CloseNow()
		var init map[string]any
		if wsjson.Read(ctx, c, &init) != nil || init["setup"] == nil {
			t.Error("setup missing")
			return
		}
		send := func(data string) {
			if err := c.Write(ctx, websocket.MessageText, []byte(data)); err != nil {
				t.Error(err)
			}
		}
		send(`{"setupComplete":{}}`)
		var input struct {
			RealtimeInput struct {
				Audio struct {
					Data     []byte
					MimeType string
				}
			}
		}
		if err := wsjson.Read(ctx, c, &input); err != nil {
			t.Error(err)
			return
		}
		a := input.RealtimeInput.Audio
		if len(a.Data) != 640 || a.Data[0] != 254 || a.Data[1] != 255 || a.MimeType != "audio/pcm;rate=16000" {
			t.Error("wrong microphone format")
		}
		send(`{"serverContent":{"modelTurn":{"parts":[{"inlineData":{"mimeType":"audio/pcm;rate=24000","data":"AQI="}}]}}}`)
		send(`{"serverContent":{"interrupted":true}}`)
		send(`{"usageMetadata":{"totalTokenCount":12}}`)
		<-ctx.Done()
	}))
	defer func() { cancel(); server.Close() }()
	c, _, err := websocket.Dial(ctx, "ws"+strings.TrimPrefix(server.URL, "http"), nil)
	if err != nil {
		t.Fatal(err)
	}
	defer c.CloseNow()
	seen := false
	err = runLive(ctx, c, func(u json.RawMessage) bool {
		seen = true
		select {
		case p := <-speaker:
			if p.Turn.Err() == nil || string(p.PCM) != "\x01\x02" {
				t.Error("interruption or playback failed")
			}
		default:
			t.Error("no output")
		}
		return false
	}, mic, speaker)
	if !seen || err == nil || !strings.Contains(err.Error(), "spending guard") {
		t.Fatalf("guard: %v", err)
	}
}
