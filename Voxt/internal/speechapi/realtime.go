package speechapi

import (
	"context"
	"crypto/rand"
	"encoding/base64"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"slices"
	"strings"
	"sync"
	"time"

	"github.com/coder/websocket"

	"github.com/sgl-project/sglang-omni/Voxt/internal/asr"
)

// openUtterances bounds the utterances of a session whose text is not
// final yet; more audio waits.
const openUtterances = 4

// writeTimeout bounds one message to a client that stopped reading.
const writeTimeout = 10 * time.Second

// live is one WebSocket session. run's goroutine owns what is not
// guarded; a goroutine per utterance sends its text (follow).
type live struct {
	s    *Server
	id   string
	conn *websocket.Conn
	// ctx is the session's life and an asr.Yielding one.
	ctx    context.Context
	cancel context.CancelFunc

	set   liveSettings
	sound *pipeline // made again when set changes
	base  *Speech   // the open model, nil before the first audio or update
	model Model
	sent  time.Duration // the audio of the utterances, for the log

	cur       *utterance // the one taking audio
	last      string     // the id of the last committed one
	count     int
	open      chan struct{} // a token per utterance not final yet
	following sync.WaitGroup

	mu    sync.Mutex // the socket's writes and what follows
	index int        // transcription.segment's event_index
	texts []string   // the final texts, by utterance
}

// utterance is one stretch of audio with a text of its own (an item, in
// OpenAI's words).
type utterance struct {
	n      int
	id     string
	sp     *Speech
	stream asr.Stream
	frame  []byte // not sent yet
	bytes  int
}

func (s *Server) realtime(w http.ResponseWriter, r *http.Request) {
	query := r.URL.Query()
	if intent := query.Get("intent"); intent != "transcription" {
		writeError(w, badRequest("invalid_intent", "intent", "Voxt only transcribes: connect to /v1/realtime?intent=transcription."))
		return
	}
	if _, err := s.pick(query.Get("model")); err != nil {
		writeError(w, err)
		return
	}
	leave, err := s.enter()
	if err != nil {
		writeError(w, err)
		return
	}
	defer leave()
	conn, err := websocket.Accept(w, r, &websocket.AcceptOptions{Subprotocols: []string{"realtime"}})
	if err != nil {
		return // Accept answered
	}
	defer conn.CloseNow()
	conn.SetReadLimit(s.cfg.Limits.MessageBytes)
	ctx, cancel := asr.Yielding(r.Context())
	l := &live{s: s, id: rand.Text(), conn: conn, ctx: ctx, cancel: cancel,
		set: liveSettings{model: query.Get("model"), rate: defaultRate, turns: defaultTurns()}, open: make(chan struct{}, openUtterances)}
	err = l.run(r.Context())
	err = cause(ctx, err)
	cancel() // the streams end, and the hold
	if err != nil {
		l.close(err)
	}
	l.following.Wait()
	if l.base != nil {
		l.base.Release()
		s.log("served a live session", l.model, l.sent, err)
	}
}

var (
	errLeft = errors.New("the client left")
	errIdle = &apiError{status: http.StatusRequestTimeout, kind: kindRequest, code: "idle_timeout", message: "The session sent nothing for too long."}
)

// run answers the client's messages until it is done (nil), leaves, or
// the session ends. Reading goes on while a model loads, so that a client
// that leaves is noticed. reading is not the session's context: its end
// would close the socket before the client hears why.
func (l *live) run(reading context.Context) error {
	messages := make(chan []byte, 16)
	go func() {
		defer close(messages)
		for {
			kind, data, err := l.conn.Read(reading)
			if err != nil {
				l.cancel()
				return
			}
			if kind != websocket.MessageText {
				data = nil // an unknown message
			}
			select {
			case messages <- data:
			case <-l.ctx.Done():
				return
			}
		}
	}()
	l.emit("session.created", map[string]any{"session": l.session()})
	idle := time.NewTimer(l.s.cfg.Limits.Idle)
	defer idle.Stop()
	for {
		select {
		case data, ok := <-messages:
			if !ok {
				return errLeft
			}
			done, err := l.handle(data)
			if done || l.ctx.Err() != nil {
				return errOr(err, l.ctx.Err())
			}
			if err != nil {
				if toAPIError(err).kind == kindServer {
					return err // the model does not open
				}
				// A mistake in a message: the session goes on.
				l.emit("error", map[string]any{"error": toAPIError(err).object()})
			}
			idle.Reset(l.s.cfg.Limits.Idle)
		case <-idle.C:
			return errIdle
		case <-l.ctx.Done():
			return l.ctx.Err()
		}
	}
}

func errOr(err, other error) error {
	if err != nil {
		return err
	}
	return other
}

// close tells the client why the session ends.
func (l *live) close(err error) {
	if errors.Is(err, errLeft) || errors.Is(err, context.Canceled) {
		l.conn.Close(websocket.StatusGoingAway, "Voxt closed the session")
		return
	}
	e := toAPIError(err)
	l.emit("error", map[string]any{"error": e.object()})
	code := websocket.StatusInternalError
	switch {
	case e.status == http.StatusServiceUnavailable:
		code = websocket.StatusTryAgainLater
	case e.kind == kindRequest:
		code = websocket.StatusPolicyViolation
	}
	l.conn.Close(code, e.code)
}

// emit sends an event; a client that does not take it ends the session.
func (l *live) emit(kind string, event map[string]any) {
	l.mu.Lock()
	defer l.mu.Unlock()
	l.emitLocked(kind, event)
}

func (l *live) emitLocked(kind string, event map[string]any) {
	event["type"] = kind
	event["event_id"] = "event_" + rand.Text()
	data, err := json.Marshal(event)
	if err == nil {
		ctx, cancel := context.WithTimeout(context.Background(), writeTimeout)
		defer cancel()
		err = l.conn.Write(ctx, websocket.MessageText, data)
	}
	if err != nil {
		l.cancel()
	}
}

// handle answers one message; done: the client has all it asked for.
func (l *live) handle(data []byte) (done bool, err error) {
	var msg struct {
		Type    string          `json:"type"`
		Audio   string          `json:"audio"`
		Session json.RawMessage `json:"session"`
	}
	if json.Unmarshal(data, &msg) != nil {
		return false, badRequest("invalid_message", "", "A message is a JSON object with a type.")
	}
	switch msg.Type {
	case "session.update", "transcription_session.update":
		if err := l.update(msg.Session); err != nil {
			return false, err
		}
		l.emit(msg.Type+"d", map[string]any{"session": l.session()})
		return false, nil
	case "input_audio_buffer.append":
		pcm, err := base64.StdEncoding.DecodeString(msg.Audio)
		if err != nil {
			return false, badRequest("invalid_audio", "audio", "audio is base64 of 16-bit little-endian mono PCM.")
		}
		return false, l.append(pcm)
	case "input_audio_buffer.commit":
		if l.cur == nil && l.set.turns == nil {
			return false, badRequest("input_audio_buffer_commit_empty", "", "There is no audio to commit.")
		}
		return false, l.commit()
	case "input_audio_buffer.clear":
		if l.cur != nil {
			l.cur.stream.Close()
			l.cur = nil
		}
		l.sound = nil
		l.emit("input_audio_buffer.cleared", map[string]any{})
		return false, nil
	case "transcription.done":
		return true, l.finish()
	}
	return false, badRequest("unknown_message", "type", fmt.Sprintf("Voxt does not know the message type %q.", clip(msg.Type)))
}

func clip(s string) string {
	if r := []rune(s); len(r) > 64 {
		return string(r[:64]) + "…"
	}
	return s
}

// load opens the session's model, once.
func (l *live) load() error {
	if l.base != nil {
		return nil
	}
	sp, m, err := l.s.open(l.ctx, l.set.model)
	if err != nil {
		return err
	}
	l.base, l.model = sp, m
	return nil
}

// append takes audio at the session's rate. With turn detection an
// utterance is the speech between two pauses, else what came since the
// last commit.
func (l *live) append(pcm []byte) error {
	if err := l.load(); err != nil {
		return err
	}
	if l.sound == nil {
		l.sound = newPipeline(l.set, l.base)
	}
	for _, p := range l.sound.process(pcm) {
		if p.started {
			l.emit("input_audio_buffer.speech_started", map[string]any{"audio_start_ms": p.at.Milliseconds(), "item_id": l.itemID(l.count)})
		}
		if len(p.pcm) > 0 {
			if err := l.hear(p.pcm); err != nil {
				return err
			}
		}
		if p.stopped {
			l.emit("input_audio_buffer.speech_stopped", map[string]any{"audio_end_ms": p.at.Milliseconds(), "item_id": l.itemID(l.count - 1)})
			if err := l.commit(); err != nil {
				return err
			}
		}
	}
	return nil
}

func (l *live) itemID(n int) string { return fmt.Sprintf("item_%s_%d", l.id, n) }

// hear gives audio to the utterance, the first of it opening one.
func (l *live) hear(pcm []byte) error {
	if l.cur == nil {
		select {
		case l.open <- struct{}{}:
		case <-l.ctx.Done():
			return l.ctx.Err()
		}
		sp := l.base.with(l.set.language, l.set.prompt)
		stream, err := sp.ASR.Open(l.ctx, sp.Stream)
		if err != nil {
			<-l.open
			return err
		}
		u := &utterance{n: l.count, id: l.itemID(l.count), sp: sp, stream: stream}
		l.count++
		l.cur = u
		l.mu.Lock()
		l.texts = append(l.texts, "")
		l.mu.Unlock()
		l.following.Go(func() {
			defer func() { <-l.open }()
			l.follow(u)
		})
	}
	u := l.cur
	u.bytes += len(pcm)
	l.sent += asr.Duration(pcm, asr.SampleRate)
	u.frame = append(u.frame, pcm...)
	if len(u.frame) >= asr.BytesPerSecond/10 {
		if err := u.flush(); err != nil {
			l.cur = nil // the stream failed, which follow says; the next audio opens another
			return nil
		}
	}
	if time.Duration(u.bytes)*time.Second/asr.BytesPerSecond >= l.s.cfg.Limits.Utterance {
		return l.commit()
	}
	return nil
}

func (u *utterance) flush() error {
	frame := u.frame
	u.frame = nil
	if len(frame) == 0 {
		return nil
	}
	return u.stream.Send(frame)
}

// commit ends the utterance; its final text follows.
func (l *live) commit() error {
	u := l.cur
	if u == nil {
		return nil
	}
	l.cur = nil
	var previous any
	if l.last != "" {
		previous = l.last
	}
	l.last = u.id
	l.emit("input_audio_buffer.committed", map[string]any{"item_id": u.id, "previous_item_id": previous})
	// A stream that failed says so in its events (follow), not here.
	_ = u.flush()
	_ = u.stream.Finish()
	return nil
}

// finish commits what is left and sends the whole text once every
// utterance has its own.
func (l *live) finish() error {
	if err := l.commit(); err != nil {
		return err
	}
	l.following.Wait() // the streams end with the session at the latest
	if err := l.ctx.Err(); err != nil {
		return err
	}
	l.mu.Lock()
	texts := slices.DeleteFunc(slices.Clone(l.texts), func(s string) bool { return s == "" })
	l.mu.Unlock()
	l.emit("transcription.completed", map[string]any{"text": asr.JoinText(texts)})
	return errOr(l.ctx.Err(), l.conn.Close(websocket.StatusNormalClosure, ""))
}

// follow sends an utterance's text as it comes: OpenAI's deltas, which
// only grow, and the native servers' transcription.segment, the whole
// hypothesis each time.
func (l *live) follow(u *utterance) {
	defer u.stream.Close()
	var d deltas
	shown := ""
	item := func(more map[string]any) map[string]any {
		more["item_id"], more["content_index"] = u.id, 0
		return more
	}
	const transcription = "conversation.item.input_audio_transcription."
	show := func(text, delta string, final bool) {
		l.mu.Lock()
		defer l.mu.Unlock()
		if delta != "" {
			l.emitLocked(transcription+"delta", item(map[string]any{"delta": delta}))
		}
		if final || text != shown {
			l.index++
			l.emitLocked("transcription.segment", map[string]any{"event_index": l.index, "segment_id": u.n, "item_id": u.id, "text": text, "is_final": final})
		}
		shown = text
	}
	for ev := range u.stream.Events() {
		if l.ctx.Err() != nil {
			continue // the session's end says why
		}
		text := u.sp.text(ev.Text)
		switch ev.Kind {
		case asr.EventPartial:
			show(text, d.partial(text), false)
		case asr.EventFinal:
			show(text, d.final(text), true)
			l.mu.Lock()
			l.texts[u.n] = text
			l.emitLocked(transcription+"completed", item(map[string]any{"transcript": text,
				"usage": map[string]any{"type": "duration", "seconds": ev.Result.Duration.Seconds()}}))
			l.mu.Unlock()
		case asr.EventError:
			l.emit(transcription+"failed", item(map[string]any{"error": toAPIError(ev.Err).object()}))
			l.s.log("a live utterance failed", l.model, 0, ev.Err)
		}
	}
}

// session is the session as its events show it.
func (l *live) session() map[string]any {
	var turns any
	if t := l.set.turns; t != nil {
		turns = map[string]any{"type": "server_vad", "prefix_padding_ms": t.prefix.Milliseconds(), "silence_duration_ms": t.silence.Milliseconds()}
	}
	model := strings.TrimSpace(l.set.model)
	if m, err := l.s.pick(model); err == nil {
		model = m.ID
	}
	return map[string]any{"id": "sess_" + l.id, "object": "realtime.transcription_session", "type": "transcription",
		"audio": map[string]any{"input": map[string]any{
			"format":         map[string]any{"type": "audio/pcm", "rate": l.set.rate},
			"transcription":  map[string]any{"model": model, "language": l.set.language, "prompt": l.set.prompt},
			"turn_detection": turns,
		}}}
}
