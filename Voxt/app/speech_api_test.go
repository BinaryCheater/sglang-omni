package main

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"io"
	"math"
	"mime/multipart"
	"net"
	"net/http"
	"strings"
	"testing"
	"time"

	"github.com/coder/websocket"

	"github.com/sgl-project/sglang-omni/Voxt/internal/asr"
	"github.com/sgl-project/sglang-omni/Voxt/internal/helper/proto"
	"github.com/sgl-project/sglang-omni/Voxt/internal/meeting"
	"github.com/sgl-project/sglang-omni/Voxt/internal/models"
	"github.com/sgl-project/sglang-omni/Voxt/internal/omni"
	"github.com/sgl-project/sglang-omni/Voxt/internal/omni/omnitest"
	"github.com/sgl-project/sglang-omni/Voxt/internal/resident"
	"github.com/sgl-project/sglang-omni/Voxt/internal/session"
	"github.com/sgl-project/sglang-omni/Voxt/internal/settings"
	"github.com/sgl-project/sglang-omni/Voxt/internal/speechapi"
	"github.com/sgl-project/sglang-omni/Voxt/internal/store"
)

// freePort is a port nobody listens on.
func freePort(t *testing.T) int {
	t.Helper()
	ln, err := speechapi.Listen(0)
	if err != nil {
		t.Fatal(err)
	}
	defer ln.Close()
	return ln.Addr().(*net.TCPAddr).Port
}

// newKeys is a memory keyring for new apps.
func newKeys(t *testing.T) *memKeys {
	k := &memKeys{m: map[string]string{}}
	useKeys(t, k)
	return k
}

// speechTone is a WAV of a second of a tone in quiet, 16 kHz.
func speechTone() []byte {
	var pcm []byte
	for i := range 32000 {
		a := 10.0
		if i > 8000 && i < 24000 {
			a = 9000
		}
		v := int16(a * math.Sin(2*math.Pi*300*float64(i)/16000))
		pcm = append(pcm, byte(v), byte(v>>8))
	}
	return asr.WAV(pcm, 16000)
}

// apiUpload posts wav and returns the answer.
func apiUpload(t *testing.T, address, key string, wav []byte, fields ...string) (int, string) {
	t.Helper()
	var body bytes.Buffer
	form := multipart.NewWriter(&body)
	part, err := form.CreateFormFile("file", "a.wav")
	if err != nil {
		t.Fatal(err)
	}
	part.Write(wav)
	for i := 0; i < len(fields); i += 2 {
		form.WriteField(fields[i], fields[i+1])
	}
	form.Close()
	req, err := http.NewRequestWithContext(t.Context(), "POST", address+"/audio/transcriptions", &body)
	if err != nil {
		t.Fatal(err)
	}
	req.Header.Set("Content-Type", form.FormDataContentType())
	req.Header.Set("Authorization", "Bearer "+key)
	res, err := http.DefaultClient.Do(req)
	if err != nil {
		t.Fatal(err)
	}
	defer res.Body.Close()
	data, err := io.ReadAll(res.Body)
	if err != nil {
		t.Fatal(err)
	}
	return res.StatusCode, string(data)
}

// openSpeechApp is a session app whose speech API listens, over the fake
// Omni runtime.
func openSpeechApp(t *testing.T, events string, set func(*settings.Settings)) (a *sessionApp, address, key string) {
	t.Helper()
	newKeys(t)
	port := freePort(t)
	a = newSessionApp(t, events, func(s *settings.Settings) {
		s.SpeechAPI = settings.SpeechAPI{On: true, Port: port}
		s.Features.Transcribe.Enhance = false
		s.General.MainLanguage = "zh"
		if set != nil {
			set(s)
		}
	}, realLocal{installed: []string{models.ASRAccurate, models.ASRFast}})
	a.syncSpeechAPI()
	a.pump("the speech API", func() bool { return a.speechAPI.listening || a.speechAPI.err != nil })
	if a.speechAPI.err != nil {
		t.Fatal(a.speechAPI.err)
	}
	return a, a.speechAPIModel().Address, a.speechAPI.key
}

// TestSpeechAPI: another app's uploads and live audio go through the
// app's own models: Transcribe's by default, loaded for the request and
// held for a live session, then unloaded when idle.
func TestSpeechAPI(t *testing.T) {
	if _, err := openUploadedAudio("/nonexistent"); err == nil {
		t.Fatal("opened nothing")
	}
	logFile := fakeOmni(t, omnitest.Opts{Text: "来自 Omni 的文本"})
	events := omniEvents(t)
	newRT := omniNewRuntime
	omniNewRuntime = func(c omni.Config) *omni.Runtime {
		c.IdleTimeout = 50 * time.Millisecond
		return newRT(c)
	}
	t.Cleanup(func() { omniNewRuntime = newRT })
	a, address, key := openSpeechApp(t, "", func(s *settings.Settings) { s.Features.Transcribe.ASR = models.ASRFast })

	// A live session: the model stays through its quiet, longer than idle.
	conn, _, err := websocket.Dial(t.Context(), strings.Replace(address, "http", "ws", 1)+"/realtime?intent=transcription",
		&websocket.DialOptions{HTTPHeader: http.Header{"Authorization": {"Bearer " + key}}})
	if err != nil {
		t.Fatal(err)
	}
	defer conn.CloseNow()
	send := func(msg map[string]any) {
		t.Helper()
		data, err := json.Marshal(msg)
		if err != nil {
			t.Fatal(err)
		}
		if err := conn.Write(t.Context(), websocket.MessageText, data); err != nil {
			t.Fatal(err)
		}
	}
	until := func(kind string) map[string]any {
		t.Helper()
		ctx, cancel := context.WithTimeout(t.Context(), 10*time.Second)
		defer cancel()
		for {
			_, data, err := conn.Read(ctx)
			if err != nil {
				t.Fatalf("no %s: %v", kind, err)
			}
			var ev map[string]any
			if err := json.Unmarshal(data, &ev); err != nil {
				t.Fatal(err)
			}
			if ev["type"] == kind {
				return ev
			}
		}
	}
	send(map[string]any{"type": "session.update", "session": map[string]any{"turn_detection": nil}})
	until("session.updated")
	for quiet, over := time.After(200*time.Millisecond), false; !over; { // four idle times
		select {
		case e := <-events:
			if e.Kind == resident.Unloaded {
				t.Fatal("the model unloaded during the session")
			}
		case <-quiet:
			over = true
		}
	}
	send(map[string]any{"type": "input_audio_buffer.append", "audio": speechTone()[44:]})
	until("transcription.segment") // before the commit
	send(map[string]any{"type": "input_audio_buffer.commit"})
	if got := until("conversation.item.input_audio_transcription.completed")["transcript"]; got != "来自 Omni 的文本" {
		t.Errorf("transcript %v", got)
	}
	send(map[string]any{"type": "transcription.done"})
	until("transcription.completed")
	waitUnloaded(t, events, models.ASRFast)

	if entries, err := a.lib.store.History().List(t.Context(), store.HistoryQuery{}); err != nil || len(entries) != 0 {
		t.Errorf("the history has %d entries: %v", len(entries), err)
	}
	if n := len(omnitest.Of(omnitest.Records(logFile), "launch")); n != 1 {
		t.Errorf("%d servers started", n)
	}
	address, _ = strings.CutSuffix(address, "/v1")
	a.quit()
	if _, err := net.DialTimeout("tcp", strings.TrimPrefix(address, "http://"), time.Second); err == nil {
		t.Error("the port is open after quit")
	}
}

// TestSpeechAPIWaits: while the user dictates, and in a meeting also while
// it is paused, other apps hear "busy", and the dictation gets its text.
func TestSpeechAPIWaits(t *testing.T) {
	fakeOmni(t, omnitest.Opts{Text: "听写"})
	a, address, key := openSpeechApp(t, script(t, hotkeyLine(0, "transcribe/0", proto.PhaseTrigger)), func(s *settings.Settings) { s.Features.Transcribe.ASR = models.ASRFast })
	a.pump("the recording", func() bool { return a.sess.State == session.Recording })
	connect := func() int {
		req, err := http.NewRequestWithContext(t.Context(), "GET", address+"/realtime?intent=transcription", nil)
		if err != nil {
			t.Fatal(err)
		}
		req.Header.Set("Authorization", "Bearer "+key)
		res, err := http.DefaultClient.Do(req)
		if err != nil {
			t.Fatal(err)
		}
		defer res.Body.Close()
		return res.StatusCode
	}
	if got := connect(); got != http.StatusServiceUnavailable {
		t.Errorf("while dictating: %d", got)
	}
	a.pump("some audio", func() bool { return len(a.sess.Levels) >= 5 })
	a.stopSession()
	a.pump("the end", func() bool { return a.sess.State.Ended() })
	if a.sess.State != session.Done || a.sess.Raw != "听写" {
		t.Fatalf("the dictation: %s %q %+v", a.sess.State, a.sess.Raw, a.sess.Problem)
	}
	a.pump("the models to be free", func() bool { return !a.speechPriority.Taken() })
	a.meetingChanged(meeting.Snapshot{ID: "m", State: meeting.StatePaused})
	if got := connect(); got != http.StatusServiceUnavailable {
		t.Errorf("in a paused meeting: %d", got)
	}
	a.meetingChanged(meeting.Snapshot{ID: "m", State: meeting.StateDone})
	if got := connect(); got == http.StatusServiceUnavailable {
		t.Error("still busy after the meeting")
	}
}

// TestSpeechAPISettings: off by default; on, it makes a key and keeps it;
// a new key replaces it; a port in use says so; off closes the port.
func TestSpeechAPISettings(t *testing.T) {
	keys := newKeys(t)
	a, _, tt := newTestApp(t)
	a.local = readyLocal()
	if a.syncSpeechAPI(); a.speechAPI.stop != nil || a.speechAPIModel().On {
		t.Fatal("on by default")
	}
	status := func(key string) int {
		req, err := http.NewRequestWithContext(t.Context(), "GET", a.speechAPIModel().Address+"/models", nil)
		if err != nil {
			t.Fatal(err)
		}
		req.Header.Set("Authorization", "Bearer "+key)
		res, err := http.DefaultClient.Do(req)
		if err != nil {
			t.Fatal(err)
		}
		defer res.Body.Close()
		return res.StatusCode
	}
	port := freePort(t)
	a.updateSettings(func(s *settings.Settings) { s.SpeechAPI.Port = port })
	openPrivacy(t, a, tt)
	a.setSpeechAPI(true)
	frames(tt)
	first, err := keys.Get(speechAPIAccount)
	if err != nil || len(first) < 40 || !a.speechAPI.listening || status(first) != 200 {
		t.Fatalf("key %d characters, %v, listening %v %v", len(first), err, a.speechAPI.listening, a.speechAPI.err)
	}
	if !has(tt, fmt.Sprintf("http://127.0.0.1:%d/v1", port)) || has(tt, first) {
		t.Errorf("shown %q", firstTexts(tt))
	}
	copied := ""
	a.copyText = func(text string) error { copied = text; return nil }
	if a.copySpeechAPIKey(); copied != first {
		t.Errorf("copied %q", copied)
	}
	a.renewSpeechAPIKey()
	second, err := keys.Get(speechAPIAccount)
	if err != nil || second == first || status(first) != 401 || status(second) != 200 {
		t.Errorf("the new key does not replace the old one (%v)", err)
	}

	taken, err := speechapi.Listen(0)
	if err != nil {
		t.Fatal(err)
	}
	defer taken.Close()
	used := taken.Addr().(*net.TCPAddr).Port
	a.laterHook = func(_ time.Duration, fn func()) { fn() }
	a.setSpeechAPIPort(float64(used))
	if m := a.speechAPIModel(); m.Address != "" || !strings.Contains(m.Problem, fmt.Sprint(used)) {
		t.Errorf("a port in use: %+v", m)
	}
	a.setSpeechAPIPort(float64(port))
	if status(second) != 200 { // the key stays
		t.Error("the port moved back, and the API did not")
	}
	a.setSpeechAPI(false)
	if _, err := net.DialTimeout("tcp", fmt.Sprintf("127.0.0.1:%d", port), time.Second); err == nil {
		t.Error("the port is open with the setting off")
	}
}
