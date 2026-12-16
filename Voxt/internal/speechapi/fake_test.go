package speechapi

import (
	"bytes"
	"context"
	"encoding/binary"
	"encoding/json"
	"errors"
	"io"
	"math"
	"mime/multipart"
	"net/http"
	"os"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/coder/websocket"

	"github.com/sgl-project/sglang-omni/Voxt/internal/asr"
	"github.com/sgl-project/sglang-omni/Voxt/internal/dsp"
)

const testKey = "voxt-test-key"

// fakeEngine is the app's: it holds its model for a request until Release,
// and its uses give way to prio's user.
type fakeEngine struct {
	prio asr.Priority
	// gate, when not nil, holds each Transcribe until it closes.
	gate chan struct{}

	mu      sync.Mutex
	held    int
	opened  []string // the models
	files   []asr.FileRequest
	streams []asr.StreamRequest
	live    []*fakeStream
	openErr error
}

func (e *fakeEngine) Models() []Model {
	return []Model{{"asr.accurate", "Accurate"}, {"asr.fast", "Fast"}}
}

func (e *fakeEngine) Busy() bool { return e.prio.Taken() }

func (e *fakeEngine) Open(ctx context.Context, id string) (*Speech, error) {
	if e.openErr != nil {
		return nil, e.openErr
	}
	end, err := e.prio.Start(ctx)
	if err != nil {
		return nil, err
	}
	e.mu.Lock()
	defer e.mu.Unlock()
	e.held++
	e.opened = append(e.opened, id)
	return &Speech{ASR: recognizer{e}, Script: "zh-Hans", SkipSilence: true, Sound: &dsp.Params{},
		File: asr.FileRequest{Lang: "zh", Hints: []string{"Voxt"}}, Stream: asr.StreamRequest{Lang: "zh"},
		Release: func() {
			end()
			e.mu.Lock()
			e.held--
			e.mu.Unlock()
		}}, nil
}

func (e *fakeEngine) holds() int {
	e.mu.Lock()
	defer e.mu.Unlock()
	return e.held
}

func (e *fakeEngine) Caps() asr.Caps { return asr.Caps{Stream: true, File: true} }

func (e *fakeEngine) Transcribe(ctx context.Context, req asr.FileRequest) (asr.Result, error) {
	e.mu.Lock()
	e.files = append(e.files, req)
	n := len(e.files)
	e.mu.Unlock()
	if e.gate != nil {
		select {
		case <-e.gate:
		case <-ctx.Done():
			return asr.Result{}, asr.NetError(ctx, "fake", ctx.Err())
		}
	}
	return asr.Result{Text: []string{"", "你好臺灣", "hello", "again"}[min(n, 3)]}, nil
}

// fakeStream gives a partial for each 100 ms frame and a final at Finish.
type fakeStream struct {
	ctx    context.Context
	events chan asr.Event
	once   sync.Once
	mu     sync.Mutex
	bytes  int
	words  int
	closed chan struct{}
}

func (f *fakeStream) Events() <-chan asr.Event { return f.events }

func (f *fakeStream) Send(pcm []byte) error {
	f.mu.Lock()
	defer f.mu.Unlock()
	select {
	case <-f.closed:
		return errors.New("closed")
	default:
	}
	f.bytes += len(pcm)
	f.words++
	f.events <- asr.Event{Kind: asr.EventPartial, Text: strings.TrimSpace(strings.Repeat("word ", f.words))}
	return nil
}

func (f *fakeStream) Finish() error {
	f.mu.Lock()
	defer f.mu.Unlock()
	d := asr.Duration(make([]byte, f.bytes), asr.SampleRate)
	f.end(asr.Event{Kind: asr.EventFinal, Text: strings.Repeat("word ", f.words) + "end", Result: asr.Result{Duration: d}})
	return nil
}

func (f *fakeStream) end(ev asr.Event) {
	f.once.Do(func() {
		if ev.Kind != 0 {
			f.events <- ev
		}
		close(f.closed)
		close(f.events)
	})
}

func (f *fakeStream) Close() {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.end(asr.Event{})
}

// recognizer is the fake's model: Open has another meaning in Engine.
type recognizer struct{ *fakeEngine }

func (s recognizer) Open(ctx context.Context, req asr.StreamRequest) (asr.Stream, error) {
	st := &fakeStream{ctx: ctx, events: make(chan asr.Event, 4096), closed: make(chan struct{})}
	s.mu.Lock()
	s.streams = append(s.streams, req)
	s.live = append(s.live, st)
	s.mu.Unlock()
	context.AfterFunc(ctx, func() {
		st.mu.Lock()
		defer st.mu.Unlock()
		st.end(asr.Event{Kind: asr.EventError, Err: asr.NetError(ctx, "fake", ctx.Err())})
	})
	return st, nil
}

// wavFile is a WAV as macx.AudioFile reads it.
type wavFile struct {
	rate int
	pcm  []byte
}

func (w *wavFile) SampleRate() int { return w.rate }
func (w *wavFile) Close() error    { return nil }
func (w *wavFile) Read(out []float32) (int, error) {
	n := min(len(out), len(w.pcm)/2)
	for i := range n {
		out[i] = float32(int16(binary.LittleEndian.Uint16(w.pcm[2*i:]))) / 32768
	}
	w.pcm = w.pcm[2*n:]
	if n == 0 {
		return 0, io.EOF
	}
	return n, nil
}

type fixture struct {
	t      *testing.T
	engine *fakeEngine
	addr   string
	stop   context.CancelFunc
	served chan error
	mu     sync.Mutex
	logs   []string
	paths  []string // the decoded files
}

func serve(t *testing.T, limits Limits) *fixture {
	t.Helper()
	f := &fixture{t: t, engine: &fakeEngine{}, served: make(chan error, 1)}
	ln, err := Listen(0)
	if err != nil {
		t.Fatal(err)
	}
	f.addr = ln.Addr().String()
	s := New(Config{Engine: f.engine, Key: testKey, Limits: limits,
		Decode: func(path string) (Audio, error) {
			f.mu.Lock()
			f.paths = append(f.paths, path)
			f.mu.Unlock()
			data, err := os.ReadFile(path)
			if err != nil {
				return nil, err
			}
			pcm, rate, _, err := asr.ReadWAV(data)
			return &wavFile{rate, pcm}, err
		},
		Log: func(_, msg string) {
			f.mu.Lock()
			f.logs = append(f.logs, msg)
			f.mu.Unlock()
		}})
	ctx, cancel := context.WithCancel(context.Background())
	f.stop = cancel
	go func() { f.served <- s.Serve(ctx, ln) }()
	t.Cleanup(func() {
		cancel()
		<-f.served
		if n := f.engine.holds(); n != 0 {
			t.Errorf("%d holds left", n)
		}
	})
	return f
}

// log waits for the request's line.
func (f *fixture) log() string {
	f.t.Helper()
	out := ""
	waitFor(f.t, "the log line", func() bool {
		f.mu.Lock()
		defer f.mu.Unlock()
		out = strings.Join(f.logs, "\n")
		return out != ""
	})
	return out
}

// sound is d of a 300 Hz tone at amp between two half seconds of quiet.
func sound(rate int, d time.Duration, amp float64) []byte {
	var b []byte
	quiet := rate / 2
	n := int(d.Seconds() * float64(rate))
	for i := range n + 2*quiet {
		a := amp
		if i < quiet || i >= quiet+n {
			a = 0.0005
		}
		b = binary.LittleEndian.AppendUint16(b, uint16(int16(a*32767*math.Sin(2*math.Pi*300*float64(i)/float64(rate)))))
	}
	return b
}

func (f *fixture) form(audio []byte, fields ...string) *http.Request {
	f.t.Helper()
	var body bytes.Buffer
	form := multipart.NewWriter(&body)
	if audio != nil {
		part, err := form.CreateFormFile("file", "a.wav")
		if err != nil {
			f.t.Fatal(err)
		}
		part.Write(audio)
	}
	for i := 0; i < len(fields); i += 2 {
		form.WriteField(fields[i], fields[i+1])
	}
	form.Close()
	req := f.request("POST", "/v1/audio/transcriptions", &body)
	req.Header.Set("Content-Type", form.FormDataContentType())
	return req
}

func (f *fixture) request(method, path string, body io.Reader) *http.Request {
	f.t.Helper()
	req, err := http.NewRequestWithContext(f.t.Context(), method, "http://"+f.addr+path, body)
	if err != nil {
		f.t.Fatal(err)
	}
	req.Header.Set("Authorization", "Bearer "+testKey)
	return req
}

func (f *fixture) do(req *http.Request) (int, string) {
	f.t.Helper()
	res, err := http.DefaultClient.Do(req)
	if err != nil {
		f.t.Fatal(err)
	}
	defer res.Body.Close()
	body, err := io.ReadAll(res.Body)
	if err != nil {
		f.t.Fatal(err)
	}
	return res.StatusCode, string(body)
}

// code is the error code of an answer.
func code(body string) string {
	var e struct{ Error struct{ Code string } }
	_ = json.Unmarshal([]byte(body), &e) // not JSON: no code
	return e.Error.Code
}

type client struct {
	t    *testing.T
	conn *websocket.Conn
}

func (f *fixture) dial(query string) *client {
	f.t.Helper()
	conn, _, err := websocket.Dial(f.t.Context(), "ws://"+f.addr+"/v1/realtime?intent=transcription"+query,
		&websocket.DialOptions{HTTPHeader: http.Header{"Authorization": {"Bearer " + testKey}}, Subprotocols: []string{"realtime"}})
	if err != nil {
		f.t.Fatal(err)
	}
	f.t.Cleanup(func() { conn.CloseNow() })
	return &client{f.t, conn}
}

func (c *client) send(msg map[string]any) {
	c.t.Helper()
	data, err := json.Marshal(msg)
	if err != nil {
		c.t.Fatal(err)
	}
	if err := c.conn.Write(c.t.Context(), websocket.MessageText, data); err != nil {
		c.t.Fatal(err)
	}
}

func (c *client) sendJSON(msg string) {
	c.t.Helper()
	if err := c.conn.Write(c.t.Context(), websocket.MessageText, []byte(msg)); err != nil {
		c.t.Fatal(err)
	}
}

// audio sends pcm in messages of at most 3200 bytes.
func (c *client) audio(pcm []byte) {
	c.t.Helper()
	for part := range slices.Chunk(pcm, 3200) {
		c.send(map[string]any{"type": "input_audio_buffer.append", "audio": part})
	}
}

type event struct {
	Type, Delta, Transcript, Text string
	ItemID                        string `json:"item_id"`
	Final                         bool   `json:"is_final"`
	Error                         struct{ Code string }
	Session                       struct {
		Audio struct {
			Input struct {
				Format        struct{ Rate int }
				Transcription struct{ Model string }
				TurnDetection *struct{} `json:"turn_detection"`
			}
		}
	}
}

// until reads events up to the first of the type kind, which is last.
func (c *client) until(kind string) []event {
	c.t.Helper()
	ctx, cancel := context.WithTimeout(c.t.Context(), 10*time.Second)
	defer cancel()
	var out []event
	for {
		_, data, err := c.conn.Read(ctx)
		if err != nil {
			c.t.Fatalf("no %s: %v; got %+v", kind, err, out)
		}
		var ev event
		if err := json.Unmarshal(data, &ev); err != nil {
			c.t.Fatal(err)
		}
		if out = append(out, ev); ev.Type == kind {
			return out
		}
	}
}

func (c *client) closed() websocket.StatusCode {
	c.t.Helper()
	ctx, cancel := context.WithTimeout(c.t.Context(), 10*time.Second)
	defer cancel()
	for {
		if _, _, err := c.conn.Read(ctx); err != nil {
			return websocket.CloseStatus(err)
		}
	}
}
