// Package speechapi is Voxt's speech recognition for other apps on this
// Mac: an HTTP server on 127.0.0.1 with OpenAI's transcription endpoints
// (docs/speech-api.md): GET /v1/models, POST /v1/audio/transcriptions
// (upload.go) and the WebSocket GET /v1/realtime (realtime.go).
//
// It opens models only through an Engine, the app's, whose uses give way
// to the user's own dictation and meetings (asr.Yielding): a request
// answers "busy" while the user has a use, and ends when they start one.
// Every request needs the bearer key; a browser's never get in (guard).
// It keeps nothing of a request, and Config.Log never gets audio or text.
//
// Imports: asr, dsp, fileasr, lang, vad.
package speechapi

import (
	"context"
	"crypto/sha256"
	"crypto/subtle"
	"errors"
	"fmt"
	"net"
	"net/http"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/sgl-project/sglang-omni/Voxt/internal/asr"
	"github.com/sgl-project/sglang-omni/Voxt/internal/dsp"
	"github.com/sgl-project/sglang-omni/Voxt/internal/lang"
	"github.com/sgl-project/sglang-omni/Voxt/internal/vad"
)

// Limits bound what clients take; a zero field takes DefaultLimits'.
type Limits struct {
	Requests     int           // uploads and WebSockets at the same time
	UploadBytes  int64         // one upload
	Audio        time.Duration // one upload's recording
	MessageBytes int64         // one WebSocket message
	Idle         time.Duration // a WebSocket without a message; an upload whose body stalls
	Utterance    time.Duration // a WebSocket's audio without a commit
}

// DefaultLimits are docs/speech-api.md's.
var DefaultLimits = Limits{
	Requests: 4, UploadBytes: 100 << 20, Audio: 2 * time.Hour,
	MessageBytes: 8 << 20, Idle: 5 * time.Minute, Utterance: 10 * time.Minute,
}

// Model is an installed speech model.
type Model struct{ ID, Name string }

// Recognizer is what the API needs of a speech model.
type Recognizer interface {
	asr.FileTranscriber
	asr.Streamer
}

// Speech is a model open for one request, with dictation's settings.
type Speech struct {
	ASR Recognizer
	// Release ends the hold that keeps the model loaded.
	Release func()
	// File and Stream are dictation's requests, without the audio.
	File   asr.FileRequest
	Stream asr.StreamRequest
	// Script is the one Chinese is written in ("zh-Hans"); "" leaves it.
	Script string
	// Sound processes the audio first; nil: not. SkipSilence answers a
	// recording without speech with no text, and Speech finds the speech
	// the energy detector (with the parameters VAD) missed; nil for none.
	Sound       *dsp.Params
	SkipSilence bool
	VAD         vad.Params
	Speech      vad.Model
}

// Engine is the app's speech recognition.
type Engine interface {
	// Models lists the installed models, the default first. Memory only.
	Models() []Model
	// Busy reports whether the user has the speech recognition now.
	Busy() bool
	// Open loads model id and holds it until Release or until ctx, an
	// asr.Yielding one, ends. It fails with asr.ErrBusy while the user
	// has the speech recognition.
	Open(ctx context.Context, id string) (*Speech, error)
}

// Audio is an audio file as mono samples at its own rate; Read ends with
// io.EOF (macx.AudioFile).
type Audio interface {
	SampleRate() int
	Read(samples []float32) (int, error)
	Close() error
}

// Config is a Server's.
type Config struct {
	Engine Engine
	// Key is the bearer key; a server without one refuses everything.
	Key string
	// Decode opens an uploaded audio file.
	Decode func(path string) (Audio, error)
	Limits Limits
	// Log gets a line per request, without its content; nil: none.
	Log func(level, msg string)
}

// Server answers the API's requests.
type Server struct {
	cfg  Config
	slot chan struct{} // a token per running request

	mu    sync.Mutex
	model string // what the running requests use
	uses  int
}

// New is a server; Serve runs it.
func New(cfg Config) *Server {
	d := DefaultLimits
	l := &cfg.Limits
	if l.Requests == 0 {
		l.Requests = d.Requests
	}
	if l.UploadBytes == 0 {
		l.UploadBytes = d.UploadBytes
	}
	if l.Audio == 0 {
		l.Audio = d.Audio
	}
	if l.MessageBytes == 0 {
		l.MessageBytes = d.MessageBytes
	}
	if l.Idle == 0 {
		l.Idle = d.Idle
	}
	if l.Utterance == 0 {
		l.Utterance = d.Utterance
	}
	if cfg.Log == nil {
		cfg.Log = func(string, string) {}
	}
	return &Server{cfg: cfg, slot: make(chan struct{}, l.Requests)}
}

// Listen opens port on 127.0.0.1, the one interface the API has.
func Listen(port int) (net.Listener, error) {
	return net.Listen("tcp4", net.JoinHostPort("127.0.0.1", strconv.Itoa(port)))
}

// Serve answers requests until ctx ends; then it ends the running ones,
// closes ln and returns once they are gone.
func (s *Server) Serve(ctx context.Context, ln net.Listener) error {
	var mu sync.Mutex
	var running sync.WaitGroup
	closed := false
	handler := s.handler()
	srv := &http.Server{
		Handler: http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			mu.Lock()
			if closed {
				mu.Unlock()
				return
			}
			running.Add(1)
			mu.Unlock()
			defer running.Done()
			handler.ServeHTTP(w, r)
		}),
		BaseContext:       func(net.Listener) context.Context { return ctx },
		ReadHeaderTimeout: 10 * time.Second,
		IdleTimeout:       time.Minute,
		MaxHeaderBytes:    16 << 10,
	}
	stop := context.AfterFunc(ctx, func() { srv.Close() })
	defer stop()
	err := srv.Serve(ln)
	if ctx.Err() != nil {
		mu.Lock()
		closed = true
		mu.Unlock()
		running.Wait() // a WebSocket is hijacked: Close does not wait for it
		return nil
	}
	return err
}

func (s *Server) handler() http.Handler {
	mux := http.NewServeMux()
	mux.HandleFunc("GET /v1/models", s.models)
	mux.HandleFunc("POST /v1/audio/transcriptions", s.transcriptions)
	mux.HandleFunc("GET /v1/realtime", s.realtime)
	mux.HandleFunc("/", func(w http.ResponseWriter, _ *http.Request) {
		writeError(w, &apiError{status: http.StatusNotFound, kind: kindRequest, code: "not_found", message: "Voxt has no such endpoint."})
	})
	return s.guard(mux)
}

// guard refuses a web page's requests (an Origin, or a Host a page's own
// name resolved to: DNS rebinding), then those without the key.
func (s *Server) guard(next http.Handler) http.Handler {
	want := sha256.Sum256([]byte(s.cfg.Key))
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		h := w.Header()
		h.Set("Cache-Control", "no-store")
		h.Set("X-Content-Type-Options", "nosniff")
		if len(r.Header.Values("Origin")) > 0 {
			writeError(w, &apiError{status: http.StatusForbidden, kind: kindRequest, code: "origin_refused", message: "Web pages cannot use Voxt's speech API."})
			return
		}
		if !loopbackHost(r) {
			writeError(w, &apiError{status: http.StatusForbidden, kind: kindRequest, code: "host_refused", message: "Use the address 127.0.0.1."})
			return
		}
		scheme, key, _ := strings.Cut(r.Header.Get("Authorization"), " ")
		got := sha256.Sum256([]byte(strings.TrimSpace(key)))
		if s.cfg.Key == "" || !strings.EqualFold(scheme, "Bearer") || subtle.ConstantTimeCompare(got[:], want[:]) != 1 {
			h.Set("WWW-Authenticate", "Bearer")
			writeError(w, &apiError{status: http.StatusUnauthorized, kind: kindRequest, code: "invalid_api_key", message: "The API key is missing or wrong. Copy it from Voxt's Settings → Privacy."})
			return
		}
		next.ServeHTTP(w, r)
	})
}

// loopbackHost reports whether the request names this Mac's loopback and
// the port it came in on.
func loopbackHost(r *http.Request) bool {
	addr, ok := r.Context().Value(http.LocalAddrContextKey).(*net.TCPAddr)
	if !ok {
		return false
	}
	host, port, err := net.SplitHostPort(r.Host)
	return err == nil && port == strconv.Itoa(addr.Port) && (host == "127.0.0.1" || strings.EqualFold(host, "localhost"))
}

func (s *Server) models(w http.ResponseWriter, _ *http.Request) {
	type model struct {
		ID      string `json:"id"`
		Object  string `json:"object"`
		Created int    `json:"created"`
		OwnedBy string `json:"owned_by"`
		Name    string `json:"name"`
	}
	data := []model{}
	for _, m := range s.cfg.Engine.Models() {
		data = append(data, model{ID: m.ID, Object: "model", OwnedBy: "voxt", Name: m.Name})
	}
	writeJSON(w, http.StatusOK, map[string]any{"object": "list", "data": data})
}

// openAIModels are the names clients send when the user cannot choose:
// they mean the default model.
var openAIModels = []string{"", "default", "whisper-1", "gpt-4o-transcribe", "gpt-4o-mini-transcribe", "gpt-realtime-whisper"}

// pick is the installed model a request's model names.
func (s *Server) pick(want string) (Model, error) {
	models := s.cfg.Engine.Models()
	if len(models) == 0 {
		return Model{}, &apiError{status: http.StatusServiceUnavailable, kind: kindServer, code: "no_model", message: "No speech model is installed in Voxt."}
	}
	want = strings.TrimSpace(want)
	for _, m := range models {
		if m.ID == want {
			return m, nil
		}
	}
	for _, name := range openAIModels {
		if name == want {
			return models[0], nil
		}
	}
	return Model{}, &apiError{status: http.StatusNotFound, kind: kindRequest, code: "model_not_found", param: "model",
		message: fmt.Sprintf("The model %q is not installed. GET /v1/models lists the installed ones; leave model out for the default.", want)}
}

// enter takes a request's place, when the user and the other clients
// leave one.
func (s *Server) enter() (leave func(), err error) {
	if s.cfg.Engine.Busy() {
		return nil, asr.ErrBusy
	}
	select {
	case s.slot <- struct{}{}:
		return sync.OnceFunc(func() { <-s.slot }), nil
	default:
		return nil, &apiError{status: http.StatusTooManyRequests, kind: kindServer, code: "too_many_requests", message: fmt.Sprintf("Voxt answers at most %d requests at the same time.", s.cfg.Limits.Requests)}
	}
}

// open opens the model want names, unless a running request uses another:
// the runtime keeps one in memory. The hold ends with ctx, an
// asr.Yielding one, so that the user never waits for a client.
func (s *Server) open(ctx context.Context, want string) (*Speech, Model, error) {
	m, err := s.pick(want)
	if err != nil {
		return nil, m, err
	}
	s.mu.Lock()
	if s.uses > 0 && s.model != m.ID {
		other := s.model
		s.mu.Unlock()
		return nil, m, &apiError{status: http.StatusServiceUnavailable, kind: kindServer, code: "busy", message: fmt.Sprintf("Another app is using the model %s. Try again later.", other)}
	}
	s.model = m.ID
	s.uses++
	s.mu.Unlock()
	done := func() {
		s.mu.Lock()
		s.uses--
		s.mu.Unlock()
	}
	sp, err := s.cfg.Engine.Open(ctx, m.ID)
	if err != nil {
		done()
		return nil, m, err
	}
	release := sp.Release
	sp.Release = sync.OnceFunc(func() {
		if release != nil {
			release()
		}
		done()
	})
	context.AfterFunc(ctx, sp.Release)
	return sp, m, nil
}

// checkLanguage refuses a language Voxt does not know; "" is dictation's.
func checkLanguage(language string) error {
	if language != "" && lang.Canonical(language) == "" {
		return badRequest("invalid_language", "language", fmt.Sprintf("Voxt does not know the language %q. Use a code such as zh or en, or leave it out.", language))
	}
	return nil
}

// with is sp for a request's own language and prompt, "" for dictation's.
func (sp *Speech) with(language, prompt string) *Speech {
	c := *sp
	if language != "" {
		c.File.Lang, c.Stream.Lang = language, language
		if l := lang.Canonical(language); l != "zh" && l != "yue" {
			c.Script = "" // Japanese has Chinese characters too
		}
	}
	if prompt != "" {
		c.File.Prompt, c.Stream.Prompt = prompt, prompt
	}
	return &c
}

// text is a recognised text as the API gives it.
func (sp *Speech) text(s string) string {
	return strings.TrimSpace(lang.RenderChineseScript(s, sp.Script))
}

// log notes a request's end.
func (s *Server) log(what string, m Model, audio time.Duration, err error) {
	level, msg := "info", fmt.Sprintf("speech API: %s, %s, %s of audio", what, m.ID, audio.Round(100*time.Millisecond))
	if err != nil {
		e := toAPIError(err)
		level, msg = "warning", msg+": "+e.code
		var detail *asr.Error
		if e.code != "busy" && errors.As(err, &detail) {
			msg += ": " + detail.Detail
		}
	}
	s.cfg.Log(level, msg)
}
