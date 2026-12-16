package speechapi

import (
	"context"
	"net/http"
	"os"
	"strings"
	"testing"
	"time"

	"github.com/sgl-project/sglang-omni/Voxt/internal/asr"
)

func TestGuard(t *testing.T) {
	f := serve(t, Limits{})
	for name, tc := range map[string]struct {
		change func(*http.Request)
		status int
		code   string
	}{
		"no key":       {func(r *http.Request) { r.Header.Del("Authorization") }, 401, "invalid_api_key"},
		"wrong key":    {func(r *http.Request) { r.Header.Set("Authorization", "Bearer nope") }, 401, "invalid_api_key"},
		"other scheme": {func(r *http.Request) { r.Header.Set("Authorization", "Basic "+testKey) }, 401, "invalid_api_key"},
		"web page":     {func(r *http.Request) { r.Header.Set("Origin", "http://"+f.addr) }, 403, "origin_refused"},
		"sandboxed":    {func(r *http.Request) { r.Header.Set("Origin", "null") }, 403, "origin_refused"},
		"preflight":    {func(r *http.Request) { r.Method = "OPTIONS"; r.Header.Set("Origin", "https://example.com") }, 403, "origin_refused"},
		"rebound name": {func(r *http.Request) { r.Host = strings.Replace(f.addr, "127.0.0.1", "evil.example", 1) }, 403, "host_refused"},
		"other port":   {func(r *http.Request) { r.Host = "127.0.0.1:1" }, 403, "host_refused"},
		"localhost":    {func(r *http.Request) { r.Host = strings.Replace(f.addr, "127.0.0.1", "localhost", 1) }, 200, ""},
		"the key":      {func(*http.Request) {}, 200, ""},
	} {
		for _, path := range []string{"/v1/models", "/v1/realtime?intent=transcription"} {
			if tc.status == 200 && path != "/v1/models" {
				continue
			}
			req := f.request("GET", path, nil)
			tc.change(req)
			res, err := http.DefaultClient.Do(req)
			if err != nil {
				t.Fatal(err)
			}
			for h := range res.Header {
				if strings.HasPrefix(h, "Access-Control-") {
					t.Errorf("%s: a CORS header %s", name, h)
				}
			}
			res.Body.Close()
			status, body := f.do(req)
			if status != tc.status || code(body) != tc.code {
				t.Errorf("%s %s: %d %s", name, path, status, body)
			}
		}
	}
	status, body := f.do(f.request("GET", "/v1/models", nil))
	if status != 200 || !strings.Contains(body, `"id":"asr.accurate"`) || !strings.Contains(body, `"object":"list"`) {
		t.Errorf("models: %d %s", status, body)
	}
}

// TestNoKeyServesNobody: a server whose key could not be made is closed,
// not open.
func TestNoKeyServesNobody(t *testing.T) {
	h := New(Config{Engine: &fakeEngine{}}).handler()
	ln, err := Listen(0)
	if err != nil {
		t.Fatal(err)
	}
	srv := &http.Server{Handler: h}
	go srv.Serve(ln)
	defer srv.Close()
	req, err := http.NewRequest("GET", "http://"+ln.Addr().String()+"/v1/models", nil)
	if err != nil {
		t.Fatal(err)
	}
	req.Header.Set("Authorization", "Bearer ")
	res, err := http.DefaultClient.Do(req)
	if err != nil {
		t.Fatal(err)
	}
	defer res.Body.Close()
	if res.StatusCode != 401 {
		t.Errorf("status %d", res.StatusCode)
	}
}

func TestUpload(t *testing.T) {
	speech := asr.WAV(sound(16000, time.Second, 0.3), 16000)
	for name, tc := range map[string]struct {
		fields []string
		want   string
	}{
		"json":    {nil, `{"text":"你好台湾"}` + "\n"}, // dictation's script
		"text":    {[]string{"response_format", "text", "model", "whisper-1"}, "你好台湾\n"},
		"srt":     {[]string{"response_format", "srt"}, "1\n00:00:00,"},
		"vtt":     {[]string{"response_format", "vtt"}, "WEBVTT\n\n00:00:00."},
		"verbose": {[]string{"response_format", "verbose_json"}, `"segments":[{"id":0,`},
		"stream":  {[]string{"stream", "true"}, `data: {"delta":"你好台湾","type":"transcript.text.delta"}` + "\n\n" + `data: {"text":"你好台湾","type":"transcript.text.done"}` + "\n\n"},
		"fields":  {[]string{"temperature", "0", "timestamp_granularities[]", "segment"}, `{"text":"你好台湾"}` + "\n"},
	} {
		t.Run(name, func(t *testing.T) {
			f := serve(t, Limits{})
			status, body := f.do(f.form(speech, tc.fields...))
			if status != 200 || !strings.Contains(body, tc.want) {
				t.Errorf("%d %s", status, body)
			}
			if got := f.engine.opened; len(got) != 1 || got[0] != "asr.accurate" {
				t.Errorf("opened %v", got)
			}
			if _, err := os.Stat(f.paths[0]); !os.IsNotExist(err) {
				t.Errorf("the upload is still there: %v", err)
			}
			if logs := f.log(); strings.Contains(logs, "你好") || !strings.Contains(logs, "asr.accurate") {
				t.Errorf("log %q", logs)
			}
		})
	}
}

// TestUploadRequest: the request's fields and its audio, at another rate,
// as the speech model gets them.
func TestUploadRequest(t *testing.T) {
	f := serve(t, Limits{})
	if status, body := f.do(f.form(asr.WAV(sound(48000, time.Second, 0.3), 48000), "model", "asr.fast", "language", "ja", "prompt", "names")); status != 200 || !strings.Contains(body, "臺灣") {
		t.Fatalf("%d %s", status, body) // not Chinese: its characters stay
	}
	got := f.engine.files[0]
	if f.engine.opened[0] != "asr.fast" || got.Lang != "ja" || got.Prompt != "names" || len(got.Hints) != 1 {
		t.Errorf("model %v, request %+v", f.engine.opened, got)
	}
	if d := asr.Duration(got.Audio, 0); d != 2*time.Second {
		t.Errorf("%v of audio at 16 kHz", d)
	}
}

func TestUploadRefused(t *testing.T) {
	f := serve(t, Limits{UploadBytes: 200_000, Audio: 5 * time.Second})
	speech := asr.WAV(sound(16000, time.Second, 0.3), 16000)
	for name, tc := range map[string]struct {
		req    *http.Request
		status int
		code   string
	}{
		"no file":          {f.form(nil, "model", "whisper-1"), 400, "missing_file"},
		"not audio":        {f.form([]byte("hello")), 400, "invalid_audio"},
		"unknown model":    {f.form(speech, "model", "asr.none"), 404, "model_not_found"},
		"unknown language": {f.form(speech, "language", "klingonish"), 400, "invalid_language"},
		"unknown format":   {f.form(speech, "response_format", "xml"), 400, "invalid_response_format"},
		"srt stream":       {f.form(speech, "response_format", "srt", "stream", "true"), 400, "invalid_response_format"},
		"too large":        {f.form(make([]byte, 300_000)), 413, "file_too_large"},
		"too long":         {f.form(asr.WAV(sound(8000, 8*time.Second, 0.3), 8000)), 400, "audio_too_long"},
		"not a form":       {f.request("POST", "/v1/audio/transcriptions", strings.NewReader("{}")), 400, "invalid_form"},
	} {
		if status, body := f.do(tc.req); status != tc.status || code(body) != tc.code {
			t.Errorf("%s: %d %s", name, status, body)
		}
	}
	if len(f.engine.files) != 0 {
		t.Errorf("recognised %d of them", len(f.engine.files))
	}
}

// TestUploadSilence: no speech, no text, and no model that makes some up.
func TestUploadSilence(t *testing.T) {
	f := serve(t, Limits{})
	if status, body := f.do(f.form(asr.WAV(make([]byte, 64000), 16000))); status != 200 || body != `{"text":""}`+"\n" {
		t.Errorf("%d %s", status, body)
	}
	if len(f.engine.files) != 0 {
		t.Error("the model heard silence")
	}
}

// waitFor waits for ok, which other goroutines make true.
func waitFor(t *testing.T, what string, ok func() bool) {
	t.Helper()
	tick := time.NewTicker(time.Millisecond)
	defer tick.Stop()
	for timeout := time.After(10 * time.Second); !ok(); {
		select {
		case <-tick.C:
		case <-timeout:
			t.Fatalf("%s did not happen", what)
		}
	}
}

// start sends an upload whose recognition waits for the gate.
func (f *fixture) start(fields ...string) <-chan string {
	f.t.Helper()
	answer := make(chan string, 1)
	n := f.engine.holds()
	req := f.form(asr.WAV(sound(16000, time.Second, 0.3), 16000), fields...)
	go func() {
		res, err := http.DefaultClient.Do(req)
		if err != nil {
			answer <- err.Error()
			return
		}
		defer res.Body.Close()
		buf := make([]byte, 4096)
		k, _ := res.Body.Read(buf) // the whole short answer
		answer <- res.Status + " " + string(buf[:k])
	}()
	waitFor(f.t, "the upload's use", func() bool { return f.engine.holds() > n })
	return answer
}

// TestUserFirst: nothing starts while the user dictates, and a request
// that runs ends when they start.
func TestUserFirst(t *testing.T) {
	f := serve(t, Limits{})
	f.engine.gate = make(chan struct{})
	done := f.engine.prio.StartUser()
	status, body := f.do(f.form(asr.WAV(sound(16000, time.Second, 0.3), 16000)))
	if status != 503 || code(body) != "busy" {
		t.Fatalf("%d %s", status, body)
	}
	if status, body := f.do(f.request("GET", "/v1/realtime?intent=transcription", nil)); status != 503 || code(body) != "busy" {
		t.Fatalf("realtime: %d %s", status, body)
	}
	done()

	answer := f.start()
	done = f.engine.prio.StartUser()
	defer done()
	if got := <-answer; !strings.HasPrefix(got, "503") || !strings.Contains(got, `"busy"`) {
		t.Errorf("preempted: %s", got)
	}
	if n := f.engine.holds(); n != 0 {
		t.Errorf("%d holds while the user dictates", n)
	}
}

// TestClients: two clients share a model, not two models, and there are
// only so many of them; one that leaves makes room.
func TestClients(t *testing.T) {
	f := serve(t, Limits{Requests: 2})
	f.engine.gate = make(chan struct{})
	first := f.start()
	if status, body := f.do(f.form(asr.WAV(sound(16000, time.Second, 0.3), 16000), "model", "asr.fast")); status != 503 || code(body) != "busy" {
		t.Errorf("another model: %d %s", status, body)
	}
	ctx, leave := context.WithCancel(t.Context())
	req := f.form(asr.WAV(sound(16000, time.Second, 0.3), 16000)).WithContext(ctx)
	go func() {
		if res, err := http.DefaultClient.Do(req); err == nil {
			res.Body.Close()
		}
	}()
	waitFor(t, "the second use", func() bool { return f.engine.holds() == 2 })
	if status, body := f.do(f.form(nil)); status != 429 || code(body) != "too_many_requests" {
		t.Errorf("a third: %d %s", status, body)
	}
	leave()
	waitFor(t, "the client's leaving", func() bool { return f.engine.holds() == 1 })
	close(f.engine.gate)
	if got := <-first; !strings.HasPrefix(got, "200") {
		t.Errorf("the first: %s", got)
	}
}
