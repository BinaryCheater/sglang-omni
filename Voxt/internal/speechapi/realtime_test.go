package speechapi

import (
	"strings"
	"testing"
	"time"

	"github.com/coder/websocket"
)

const manual = `{"type":"session.update","session":{"type":"transcription","audio":{"input":{"format":{"type":"audio/pcm","rate":16000},"transcription":{"model":"asr.fast","language":"en","prompt":"names"},"turn_detection":null}}}}`

// TestRealtime: text comes before the audio ends, the deltas only grow,
// and the final ones agree.
func TestRealtime(t *testing.T) {
	f := serve(t, Limits{})
	c := f.dial("")
	c.until("session.created")
	c.sendJSON(manual)
	ev := c.until("session.updated")[0].Session.Audio.Input
	if ev.Format.Rate != 16000 || ev.Transcription.Model != "asr.fast" || ev.TurnDetection != nil {
		t.Errorf("session %+v", ev)
	}
	if f.engine.holds() != 1 {
		t.Error("the model is not held")
	}
	pcm := sound(16000, time.Second, 0.3)
	c.audio(pcm[:len(pcm)/2])
	early := c.until("conversation.item.input_audio_transcription.delta") // before the rest is sent
	c.audio(pcm[len(pcm)/2:])
	c.sendJSON(`{"type":"input_audio_buffer.commit"}`)
	rest := append(early, c.until("conversation.item.input_audio_transcription.completed")...)
	deltas, finals := "", 0
	for _, ev := range rest {
		deltas += ev.Delta
		if ev.Type == "transcription.segment" && ev.Final {
			finals++
		}
	}
	last := rest[len(rest)-1]
	if deltas != last.Transcript || !strings.HasSuffix(deltas, "end") || finals != 1 {
		t.Errorf("deltas %q, transcript %q, %d final segments", deltas, last.Transcript, finals)
	}
	if got := f.engine.streams[0]; got.Lang != "en" || got.Prompt != "names" {
		t.Errorf("stream %+v", got)
	}
	c.sendJSON(`{"type":"transcription.done"}`)
	if done := c.until("transcription.completed"); done[len(done)-1].Text != last.Transcript {
		t.Errorf("completed %+v", done)
	}
	if code := c.closed(); code != websocket.StatusNormalClosure {
		t.Errorf("closed with %d", code)
	}
	if line := f.log(); strings.Contains(line, "word") || !strings.Contains(line, "asr.fast, 2s of audio") {
		t.Errorf("log %q", line)
	}
}

// TestRealtimeTurns: without a commit, each stretch of speech is an
// utterance, at OpenAI's rate.
func TestRealtimeTurns(t *testing.T) {
	f := serve(t, Limits{})
	c := f.dial("")
	for range 2 {
		c.audio(append(sound(24000, time.Second, 0.3), sound(24000, 0, 0)...))
		got := c.until("conversation.item.input_audio_transcription.completed")
		var order []string
		for _, ev := range got {
			if strings.HasPrefix(ev.Type, "input_audio_buffer.") {
				order = append(order, strings.TrimPrefix(ev.Type, "input_audio_buffer."))
				if ev.ItemID != got[len(got)-1].ItemID {
					t.Errorf("%s is for %s", ev.Type, ev.ItemID)
				}
			}
		}
		if s := strings.Join(order, " "); s != "speech_started speech_stopped committed" {
			t.Errorf("turn %q", s)
		}
	}
	for _, st := range f.engine.live {
		if d := time.Duration(st.bytes/32) * time.Millisecond; d < 1300*time.Millisecond || d > 2*time.Second {
			t.Errorf("an utterance of %v", d) // the second, with what is around it
		}
	}
}

// TestRealtimeMistakes: a wrong message gets an error and the session
// goes on.
func TestRealtimeMistakes(t *testing.T) {
	f := serve(t, Limits{})
	c := f.dial("")
	for _, tc := range []struct{ msg, code string }{
		{`nonsense`, "invalid_message"},
		{`{"type":"response.create"}`, "unknown_message"},
		{`{"type":"input_audio_buffer.append","audio":"%"}`, "invalid_audio"},
		{`{"type":"session.update","session":{"type":"realtime"}}`, "invalid_session"},
		{`{"type":"session.update","session":{"input_audio_format":"g711_ulaw"}}`, "invalid_format"},
		{`{"type":"session.update","session":{"language":"klingonish"}}`, "invalid_language"},
		{`{"type":"session.update","session":{"input_audio_transcription":{"model":"none"}}}`, "model_not_found"},
		{`{"type":"session.update","session":{"turn_detection":{"type":"magic"}}}`, "invalid_turn_detection"},
	} {
		c.sendJSON(tc.msg)
		got := c.until("error")
		if e := got[len(got)-1].Error.Code; e != tc.code {
			t.Errorf("%s: %s", tc.msg, e)
		}
	}
	// The shapes of OpenAI's earlier API and of the native servers.
	c.sendJSON(`{"type":"transcription_session.update","session":{"input_audio_format":"pcm16","input_audio_transcription":{"model":"gpt-4o-transcribe","language":"zh"},"turn_detection":null}}`)
	c.until("transcription_session.updated")
	c.sendJSON(`{"type":"session.update","session":{"language":"en","turn_detection":null}}`)
	c.until("session.updated")
	c.sendJSON(`{"type":"input_audio_buffer.commit"}`)
	if got := c.until("error"); got[0].Error.Code != "input_audio_buffer_commit_empty" {
		t.Errorf("an empty commit: %+v", got)
	}
	c.audio(sound(24000, time.Second, 0.3))
	c.sendJSON(`{"type":"input_audio_buffer.clear"}`)
	c.until("input_audio_buffer.cleared")
	c.sendJSON(`{"type":"transcription.done"}`)
	if got := c.until("transcription.completed"); got[len(got)-1].Text != "" {
		t.Errorf("cleared audio came back: %+v", got)
	}
}

// TestRealtimePreempted: the user starts a dictation: the model is free
// at once, and the client hears why its session ends.
func TestRealtimePreempted(t *testing.T) {
	f := serve(t, Limits{})
	c := f.dial("")
	c.sendJSON(manual)
	c.until("session.updated")
	c.audio(sound(16000, time.Second, 0.3))
	c.until("conversation.item.input_audio_transcription.delta")
	defer f.engine.prio.StartUser()()
	if got := c.until("error"); got[len(got)-1].Error.Code != "busy" {
		t.Errorf("got %+v", got[len(got)-1])
	}
	if code := c.closed(); code != websocket.StatusTryAgainLater {
		t.Errorf("closed with %d", code)
	}
	waitFor(t, "the release", func() bool { return f.engine.holds() == 0 })
}

// TestRealtimeEnds: the model is let go when a client leaves, goes quiet,
// or Voxt quits.
func TestRealtimeEnds(t *testing.T) {
	open := func(t *testing.T, limits Limits) (*fixture, *client) {
		f := serve(t, limits)
		c := f.dial("")
		c.sendJSON(manual)
		c.until("session.updated")
		c.audio(sound(16000, time.Second, 0.3))
		c.until("conversation.item.input_audio_transcription.delta")
		return f, c
	}
	released := func(t *testing.T, f *fixture) {
		t.Helper()
		waitFor(t, "the release", func() bool { return f.engine.holds() == 0 })
		<-f.engine.live[0].closed
	}
	t.Run("leaves", func(t *testing.T) {
		f, c := open(t, Limits{})
		c.conn.CloseNow()
		released(t, f)
	})
	t.Run("quiet", func(t *testing.T) {
		f, c := open(t, Limits{Idle: 50 * time.Millisecond})
		if got := c.until("error"); got[len(got)-1].Error.Code != "idle_timeout" {
			t.Errorf("got %+v", got[len(got)-1])
		}
		released(t, f)
	})
	t.Run("quits", func(t *testing.T) {
		f, _ := open(t, Limits{})
		f.stop()
		released(t, f)
	})
}

// TestRealtimeLongUtterance: audio nobody commits does not grow forever.
func TestRealtimeLongUtterance(t *testing.T) {
	f := serve(t, Limits{Utterance: time.Second})
	c := f.dial("")
	c.sendJSON(manual)
	c.audio(sound(16000, 500*time.Millisecond, 0.3))
	c.until("conversation.item.input_audio_transcription.completed")
}

func TestDeltas(t *testing.T) {
	var d deltas
	got := ""
	for _, s := range []string{"今天", "今天天", "今天天气", "今日天气", "今日天气好"} {
		got += d.partial(s) + "|"
	}
	if got != "|今天|天|||" {
		t.Errorf("deltas %q", got)
	}
	if rest := d.final("今日天气好"); rest != "" { // not what was sent: the completed event says it
		t.Errorf("rest %q", rest)
	}
	if rest := d.final("今天天气好"); rest != "气好" {
		t.Errorf("rest %q", rest)
	}
}
