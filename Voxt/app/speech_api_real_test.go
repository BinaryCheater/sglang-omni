package main

// The speech API with the real speech models on a Mac, by hand
// (docs/speech-api.md, Development): VOXTNEW_SPEECH_API=1, the runtime in
// VOXTNEW_OMNI_RUNTIME, the models read from the user's library. The app
// runs on a temporary data folder, without a window or a helper; speech is
// made with macOS's say. VOXTNEW_SPEECH_API_SERVE=5m then keeps the server
// that long, for curl and other clients.

import (
	"context"
	"encoding/json"
	"net/http"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/coder/websocket"

	"github.com/sgl-project/sglang-omni/Voxt/internal/asr"
	"github.com/sgl-project/sglang-omni/Voxt/internal/models"
	"github.com/sgl-project/sglang-omni/Voxt/internal/omni"
	"github.com/sgl-project/sglang-omni/Voxt/internal/settings"
	"github.com/sgl-project/sglang-omni/Voxt/internal/speechapi"
)

const speechAPISample = "今天下午三点我们开会讨论新版本的发布计划。请大家提前准备好测试结果。如果时间不够，我们明天上午继续。"

func sayWAV(t *testing.T, text string) []byte {
	t.Helper()
	path := filepath.Join(t.TempDir(), "speech.wav")
	if out, err := exec.Command("say", "-v", "Tingting", "-o", path, "--data-format=LEI16@16000", text).CombinedOutput(); err != nil {
		t.Fatalf("say: %v %s", err, out)
	}
	data, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	return data
}

func TestSpeechAPIReal(t *testing.T) {
	if os.Getenv("VOXTNEW_SPEECH_API") != "1" {
		t.Skip("set VOXTNEW_SPEECH_API=1 on a Mac with the speech models (docs/speech-api.md)")
	}
	const idle = 5 * time.Second
	events := omniEvents(t)
	newRT := omniNewRuntime
	omniNewRuntime = func(c omni.Config) *omni.Runtime {
		c.IdleTimeout = idle
		return newRT(c)
	}
	t.Cleanup(func() { omniNewRuntime = newRT })
	newKeys(t)
	port := freePort(t)
	a := newSessionApp(t, "", func(s *settings.Settings) {
		s.SpeechAPI = settings.SpeechAPI{On: true, Port: port}
		s.Features.Transcribe.ASR = models.ASRAccurate
		s.General.MainLanguage = "zh"
	}, realLocal{hub: realHub})
	a.syncSpeechAPI()
	a.pump("the speech API", func() bool { return a.speechAPI.listening || a.speechAPI.err != nil })
	address, key := a.speechAPIModel().Address, a.speechAPI.key
	wav := sayWAV(t, speechAPISample)
	pcm, _, _, err := asr.ReadWAV(wav)
	if err != nil {
		t.Fatal(err)
	}
	length := asr.Duration(pcm, 0)

	for _, run := range []string{"cold", "warm"} {
		start := time.Now()
		status, body := apiUpload(t, address, key, wav)
		t.Logf("MEASURE upload %s: %v for %v of audio: %d %s", run, time.Since(start).Round(time.Millisecond), length, status, strings.TrimSpace(body))
		if status != 200 || !strings.Contains(body, "发布计划") {
			t.Fatal("not the text")
		}
	}
	status, body := apiUpload(t, address, key, wav, "stream", "true")
	t.Logf("stream=true: %d\n%s", status, body)
	if status != 200 || !strings.Contains(body, "transcript.text.delta") || !strings.Contains(body, "transcript.text.done") {
		t.Error("no event stream")
	}

	liveSpeechAPI(t, address, key, pcm)
	ended := time.Now()
	waitUnloaded(t, events, models.ASRAccurate)
	t.Logf("MEASURE idle: unloaded %v after the session (idle time %v)", time.Since(ended).Round(100*time.Millisecond), idle)

	// The user starts while another app has another model.
	if slices.ContainsFunc((&speechEngine{local: a.local, settings: a.settings}).Models(), func(m speechapi.Model) bool { return m.ID == models.ASRMoss }) {
		hold := func() time.Duration {
			start := time.Now()
			p, _, err := a.local.ASR(t.Context(), models.ASRAccurate)
			if err != nil {
				t.Fatal(err)
			}
			release, err := p.(*omni.ASR).Hold(t.Context())
			if err != nil {
				t.Fatal(err)
			}
			took := time.Since(start)
			release()
			return took
		}
		alone := hold()
		waitUnloaded(t, events, models.ASRAccurate)
		answer := make(chan int, 1)
		long := asr.WAV(slices.Repeat(pcm, 20), 0)
		go func() {
			status, _ := apiUpload(t, address, key, long, "model", models.ASRMoss)
			answer <- status
		}()
		waitFor(t, func() {}, func() bool { return slices.Contains(a.runningSpeech(), models.ASRMoss) })
		took := hold()
		t.Logf("MEASURE dictation's model ready: %v alone, %v while another app's upload ran on another model (which got %d)", alone.Round(time.Millisecond), took.Round(time.Millisecond), <-answer)
	}

	if d, err := time.ParseDuration(os.Getenv("VOXTNEW_SPEECH_API_SERVE")); err == nil {
		t.Logf("serving for %v", d)
		os.Stderr.WriteString("VOXT_API=" + address + " VOXT_API_KEY=" + key + "\n") // a key of this run only
		<-time.After(d)
	}
}

// runningSpeech lists the models in memory.
func (a *sessionApp) runningSpeech() []string {
	a.omniMu.Lock()
	defer a.omniMu.Unlock()
	if a.omniRT == nil {
		return nil
	}
	return a.omniRT.Running()
}

// liveSpeechAPI sends pcm as fast as it was spoken and logs when text came.
func liveSpeechAPI(t *testing.T, address, key string, pcm []byte) {
	t.Helper()
	conn, _, err := websocket.Dial(t.Context(), strings.Replace(address, "http", "ws", 1)+"/realtime?intent=transcription",
		&websocket.DialOptions{HTTPHeader: http.Header{"Authorization": {"Bearer " + key}}})
	if err != nil {
		t.Fatal(err)
	}
	defer conn.CloseNow()
	write := func(msg map[string]any) {
		data, err := json.Marshal(msg)
		if err == nil {
			err = conn.Write(t.Context(), websocket.MessageText, data)
		}
		if err != nil {
			t.Error(err)
		}
	}
	write(map[string]any{"type": "session.update", "session": map[string]any{"type": "transcription",
		"audio": map[string]any{"input": map[string]any{"format": map[string]any{"type": "audio/pcm", "rate": 16000}, "turn_detection": nil}}}})
	start := time.Now()
	sent := make(chan time.Time, 1)
	go func() {
		tick := time.NewTicker(100 * time.Millisecond)
		defer tick.Stop()
		for _, frame := range asr.Frames(pcm, 100*time.Millisecond, 0) {
			write(map[string]any{"type": "input_audio_buffer.append", "audio": frame})
			<-tick.C
		}
		sent <- time.Now()
		write(map[string]any{"type": "input_audio_buffer.commit"})
		write(map[string]any{"type": "transcription.done"})
	}()
	ctx, cancel := context.WithTimeout(t.Context(), time.Minute)
	defer cancel()
	early := 0
	for {
		_, data, err := conn.Read(ctx)
		if err != nil {
			t.Fatal(err)
		}
		var ev struct {
			Type, Delta, Text, Transcript string
			Final                         bool `json:"is_final"`
		}
		if err := json.Unmarshal(data, &ev); err != nil {
			t.Fatal(err)
		}
		at := time.Since(start).Round(10 * time.Millisecond)
		if ev.Type == "transcription.segment" && !ev.Final && len(sent) == 0 {
			early++
		}
		t.Logf("%6v %s %s%s%s", at, ev.Type, ev.Delta, ev.Text, ev.Transcript)
		if ev.Type != "transcription.completed" {
			continue
		}
		t.Logf("MEASURE live: %d partials while %v of audio was still being sent; the final %v after its end", early, asr.Duration(pcm, 0), time.Since(<-sent).Round(10*time.Millisecond))
		if early == 0 || !strings.Contains(ev.Text, "发布计划") {
			t.Errorf("%d early partials, text %q", early, ev.Text)
		}
		return
	}
}
