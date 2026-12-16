package speechapi

import (
	"encoding/json"
	"fmt"
	"time"

	"github.com/sgl-project/sglang-omni/Voxt/internal/asr"
	"github.com/sgl-project/sglang-omni/Voxt/internal/dsp"
	"github.com/sgl-project/sglang-omni/Voxt/internal/vad"
)

// The rates of a client's PCM. OpenAI's pcm16 is 24 kHz, so that is what
// a session that names none has.
const (
	defaultRate = 24000
	minRate     = 8000
	maxRate     = 192000
)

// liveSettings are what session.update sets.
type liveSettings struct {
	model, language, prompt string
	rate                    int
	turns                   *turns // nil: the client commits
}

// turns is the turn detection: an utterance ends after silence, and
// starts prefix before its first speech.
type turns struct{ prefix, silence time.Duration }

func defaultTurns() *turns {
	return &turns{prefix: 300 * time.Millisecond, silence: 500 * time.Millisecond}
}

type transcriptionFields struct {
	Model    *string `json:"model"`
	Language *string `json:"language"`
	Prompt   *string `json:"prompt"`
}

// update applies a session.update, all of it or nothing, and opens the
// model: "updated" says that the session is ready. It reads OpenAI's
// shape (audio.input), its earlier one (input_audio_*) and the native
// servers' (language and prompt of the session itself).
func (l *live) update(raw json.RawMessage) error {
	var in struct {
		Type          string          `json:"type"`
		Format        *string         `json:"input_audio_format"`
		Transcription json.RawMessage `json:"input_audio_transcription"`
		Turns         json.RawMessage `json:"turn_detection"`
		transcriptionFields
		Audio struct {
			Input struct {
				Format *struct {
					Type string `json:"type"`
					Rate int    `json:"rate"`
				} `json:"format"`
				Transcription json.RawMessage `json:"transcription"`
				Turns         json.RawMessage `json:"turn_detection"`
			} `json:"input"`
		} `json:"audio"`
	}
	if len(raw) == 0 || json.Unmarshal(raw, &in) != nil {
		return badRequest("invalid_session", "session", "session is not an object Voxt understands.")
	}
	if l.cur != nil {
		return badRequest("session_busy", "session", "Change the session before its audio, or after a commit.")
	}
	if in.Type != "" && in.Type != "transcription" {
		return badRequest("invalid_session", "session.type", "Voxt only has sessions of the type transcription.")
	}
	set := l.set
	if in.Format != nil {
		if *in.Format != "pcm16" {
			return badRequest("invalid_format", "session.input_audio_format", "input_audio_format is pcm16.")
		}
		set.rate = defaultRate
	}
	if f := in.Audio.Input.Format; f != nil {
		if f.Type != "audio/pcm" {
			return badRequest("invalid_format", "session.audio.input.format.type", "The audio format is audio/pcm.")
		}
		if f.Rate == 0 {
			f.Rate = defaultRate
		}
		if f.Rate < minRate || f.Rate > maxRate {
			return badRequest("invalid_format", "session.audio.input.format.rate", fmt.Sprintf("The rate is %d to %d Hz.", minRate, maxRate))
		}
		set.rate = f.Rate
	}
	fields := []transcriptionFields{in.transcriptionFields}
	for _, part := range []json.RawMessage{in.Transcription, in.Audio.Input.Transcription} {
		var f transcriptionFields
		if len(part) > 0 && json.Unmarshal(part, &f) != nil {
			return badRequest("invalid_session", "session", "The transcription settings are not an object Voxt understands.")
		}
		fields = append(fields, f)
	}
	for _, f := range fields {
		for _, v := range []struct{ from, to *string }{{f.Model, &set.model}, {f.Language, &set.language}, {f.Prompt, &set.prompt}} {
			if v.from != nil {
				*v.to = *v.from
			}
		}
	}
	for _, part := range []json.RawMessage{in.Turns, in.Audio.Input.Turns} {
		if err := set.setTurns(part); err != nil {
			return err
		}
	}
	if err := checkLanguage(set.language); err != nil {
		return err
	}
	m, err := l.s.pick(set.model)
	if err != nil {
		return err
	}
	if l.base != nil && m.ID != l.model.ID {
		return badRequest("session_model_fixed", "model", "A session keeps its model: open another session for another model.")
	}
	l.set, l.sound = set, nil
	return l.load()
}

// setTurns reads a turn_detection: absent leaves it, null turns it off.
func (set *liveSettings) setTurns(raw json.RawMessage) error {
	if len(raw) == 0 {
		return nil
	}
	if string(raw) == "null" {
		set.turns = nil
		return nil
	}
	var in struct {
		Type    string `json:"type"`
		Prefix  *int   `json:"prefix_padding_ms"`
		Silence *int   `json:"silence_duration_ms"`
	}
	if json.Unmarshal(raw, &in) != nil || in.Type != "server_vad" && in.Type != "semantic_vad" {
		return badRequest("invalid_turn_detection", "session.turn_detection", "turn_detection is null or of the type server_vad.")
	}
	t := defaultTurns()
	for _, v := range []struct {
		from *int
		to   *time.Duration
	}{{in.Prefix, &t.prefix}, {in.Silence, &t.silence}} {
		if v.from == nil {
			continue
		}
		if *v.from < 0 || *v.from > 10_000 {
			return badRequest("invalid_turn_detection", "session.turn_detection", "The times of turn_detection are 0 to 10000 ms.")
		}
		*v.to = time.Duration(*v.from) * time.Millisecond
	}
	set.turns = t
	return nil
}

// pipeline brings a client's audio to what the speech model gets
// (dictation's sound processing) and finds its turns.
type pipeline struct {
	resample *dsp.Resampler
	highPass *dsp.HighPass
	level    *dsp.Leveler
	turns    *turns
	detector *vad.Detector
	speaking bool
	before   []byte // what came just before the speech, turns.prefix of it
	rest     []byte // less than a frame
	bytes    int    // seen by the detector
}

// piece is audio for the utterance; started and stopped say that it is
// the first or the last of one, at that time of the session.
type piece struct {
	pcm              []byte
	started, stopped bool
	at               time.Duration
}

func newPipeline(set liveSettings, sp *Speech) *pipeline {
	p := &pipeline{resample: dsp.NewResampler(set.rate, asr.SampleRate), turns: set.turns}
	if sp.Sound != nil {
		params := sp.Sound.Resolved()
		if !params.HighPassOff {
			p.highPass = dsp.NewHighPass(asr.SampleRate, params.HighPassHz)
		}
		if !params.LevelOff {
			p.level = dsp.NewLeveler(asr.SampleRate, params, sp.VAD)
		}
	}
	if p.turns != nil {
		params := sp.VAD
		params.HangoverMS = max(int(p.turns.silence.Milliseconds()), 1)
		p.detector = vad.NewDetector(asr.SampleRate, params)
	}
	return p
}

const pipelineFrame = asr.BytesPerSecond / 50 // 20 ms

func (p *pipeline) process(pcm []byte) []piece {
	pcm = p.resample.Process(pcm)
	if len(pcm) == 0 {
		return nil
	}
	if p.highPass != nil {
		pcm = p.highPass.Process(pcm)
	}
	if p.detector == nil {
		return []piece{{pcm: p.leveled(pcm)}}
	}
	var out []piece
	p.rest = append(p.rest, pcm...)
	for len(p.rest) >= pipelineFrame {
		frame := p.rest[:pipelineFrame:pipelineFrame]
		p.rest = p.rest[pipelineFrame:]
		p.bytes += len(frame)
		p.detector.Write(frame)
		was := p.speaking
		p.speaking = p.detector.Speaking()
		frame = p.leveled(frame)
		now := time.Duration(p.bytes) * time.Second / asr.BytesPerSecond
		switch {
		case p.speaking && !was:
			frame = append(p.before, frame...)
			p.before = nil
			out = append(out, piece{pcm: frame, started: true, at: max(0, now-asr.Duration(frame, asr.SampleRate))})
		case p.speaking:
			out = append(out, piece{pcm: frame})
		case was:
			out = append(out, piece{pcm: frame, stopped: true, at: now})
		default:
			p.before = append(p.before, frame...)
			if most := int(p.turns.prefix.Milliseconds()) * asr.BytesPerSecond / 1000; len(p.before) > most {
				p.before = append([]byte(nil), p.before[len(p.before)-most:]...)
			}
		}
	}
	return out
}

func (p *pipeline) leveled(pcm []byte) []byte {
	if p.level == nil {
		return pcm
	}
	return p.level.Process(pcm)
}
