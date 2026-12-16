package speechapi

import (
	"bytes"
	"context"
	"encoding/binary"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"math"
	"mime/multipart"
	"net/http"
	"os"
	"path/filepath"
	"regexp"
	"strconv"
	"strings"
	"time"

	"github.com/sgl-project/sglang-omni/Voxt/internal/asr"
	"github.com/sgl-project/sglang-omni/Voxt/internal/dsp"
	"github.com/sgl-project/sglang-omni/Voxt/internal/fileasr"
	"github.com/sgl-project/sglang-omni/Voxt/internal/vad"
)

// maxField bounds a form field that is not the file.
const maxField = 64 << 10

// upload is a transcription request's form.
type upload struct {
	model, language, prompt, format string
	stream                          bool
	pcm                             []byte // at asr.SampleRate
}

func (s *Server) transcriptions(w http.ResponseWriter, r *http.Request) {
	leave, err := s.enter()
	if err != nil {
		writeError(w, err)
		return
	}
	defer leave()
	up, err := s.readUpload(w, r)
	if err != nil {
		writeError(w, err)
		return
	}
	ctx, cancel := asr.Yielding(r.Context())
	defer cancel()
	sp, m, err := s.open(ctx, up.model)
	if err != nil {
		writeError(w, cause(ctx, err))
		return
	}
	defer sp.Release()
	sp = sp.with(up.language, up.prompt)
	audio := asr.Duration(up.pcm, asr.SampleRate)
	if up.stream {
		err = cause(ctx, s.streamUpload(ctx, w, sp, up))
	} else if err = cause(ctx, s.answerUpload(ctx, w, sp, m, up)); err != nil && r.Context().Err() == nil {
		writeError(w, err)
	}
	s.log("transcribed an upload", m, audio, err)
}

// readUpload reads the form and decodes its file, which is on the disk
// only meanwhile.
func (s *Server) readUpload(w http.ResponseWriter, r *http.Request) (*upload, error) {
	limit := s.cfg.Limits.UploadBytes
	tooLarge := &apiError{status: http.StatusRequestEntityTooLarge, kind: kindRequest, code: "file_too_large", param: "file",
		message: fmt.Sprintf("An upload has at most %d MB.", limit>>20)}
	if r.ContentLength > limit {
		return nil, tooLarge
	}
	body := &patientBody{ReadCloser: http.MaxBytesReader(w, r.Body, limit), control: http.NewResponseController(w), idle: s.cfg.Limits.Idle}
	r.Body = body
	form, err := r.MultipartReader()
	if err != nil {
		return nil, badRequest("invalid_form", "", "Send the audio as multipart/form-data with a file field.")
	}
	dir, err := os.MkdirTemp("", "voxt-speech-api-")
	if err != nil {
		return nil, err
	}
	defer os.RemoveAll(dir)
	up := &upload{format: "json"}
	path := ""
	for {
		part, err := form.NextPart()
		if err == io.EOF {
			break
		}
		if err == nil && part.FormName() == "file" {
			if path != "" {
				return nil, badRequest("invalid_form", "file", "Send one file per request.")
			}
			path, err = saveFile(dir, part)
		} else if err == nil {
			err = up.set(part)
		}
		var large *http.MaxBytesError
		var known *apiError
		switch {
		case errors.As(err, &large):
			return nil, tooLarge
		case errors.As(err, &known):
			return nil, known
		case err != nil:
			return nil, badRequest("invalid_form", "", "The form ended early or is damaged.")
		}
	}
	body.done()
	if path == "" {
		return nil, badRequest("missing_file", "file", "The form has no file field.")
	}
	if up.stream && up.format != "json" && up.format != "text" {
		return nil, badRequest("invalid_response_format", "response_format", "stream=true goes with the response_format json or text.")
	}
	if err := checkLanguage(up.language); err != nil {
		return nil, err
	}
	up.pcm, err = s.decode(r.Context(), path)
	return up, err
}

// set takes a form field; fields the API does not have are ignored, as
// clients send them for other servers.
func (up *upload) set(part *multipart.Part) error {
	data, err := io.ReadAll(io.LimitReader(part, maxField+1))
	if err != nil {
		return err
	}
	name, value := part.FormName(), strings.TrimSpace(string(data))
	if len(data) > maxField {
		return badRequest("invalid_form", name, "A form field is too long.")
	}
	switch name {
	case "model":
		up.model = value
	case "language":
		up.language = value
	case "prompt":
		up.prompt = value
	case "response_format":
		switch value {
		case "json", "text", "verbose_json", "srt", "vtt":
			up.format = value
		default:
			return badRequest("invalid_response_format", name, "response_format is json, text, verbose_json, srt or vtt.")
		}
	case "stream":
		if up.stream, err = strconv.ParseBool(value); err != nil {
			return badRequest("invalid_stream", name, "stream is true or false.")
		}
	}
	return nil
}

var fileExt = regexp.MustCompile(`^\.[A-Za-z0-9]{1,8}$`)

// saveFile writes the uploaded file to dir. macOS tells some formats by
// the extension, so a plain one is kept.
func saveFile(dir string, part *multipart.Part) (string, error) {
	ext := filepath.Ext(part.FileName())
	if !fileExt.MatchString(ext) {
		ext = ".wav"
	}
	f, err := os.OpenFile(filepath.Join(dir, "audio"+ext), os.O_CREATE|os.O_EXCL|os.O_WRONLY, 0o600)
	if err != nil {
		return "", err
	}
	_, err = io.Copy(f, part)
	return f.Name(), errors.Join(err, f.Close())
}

// decode reads the audio file at path as PCM at asr.SampleRate.
func (s *Server) decode(ctx context.Context, path string) ([]byte, error) {
	bad := badRequest("invalid_audio", "file", "macOS cannot read this audio file. WAV, MP3, M4A, FLAC, AIFF and CAF work; WebM and Ogg do not.")
	f, err := s.cfg.Decode(path)
	if err != nil {
		return nil, bad
	}
	defer f.Close()
	rate := f.SampleRate()
	if rate < minRate || rate > maxRate {
		return nil, bad
	}
	most := int(s.cfg.Limits.Audio.Seconds()) * asr.BytesPerSecond
	rs := dsp.NewResampler(rate, asr.SampleRate)
	samples := make([]float32, 64<<10)
	raw := make([]byte, 0, 2*len(samples))
	var pcm []byte
	for {
		n, err := f.Read(samples)
		raw = raw[:0]
		for _, v := range samples[:n] {
			v = max(-1, min(v, 32767.0/32768))
			raw = binary.LittleEndian.AppendUint16(raw, uint16(int16(math.Round(float64(v)*32768))))
		}
		pcm = append(pcm, rs.Process(raw)...)
		if len(pcm) > most {
			return nil, badRequest("audio_too_long", "file", fmt.Sprintf("A recording has at most %d minutes.", int(s.cfg.Limits.Audio.Minutes())))
		}
		if err == io.EOF {
			return append(pcm, rs.Flush()...), nil
		}
		if err != nil {
			return nil, bad
		}
		if ctx.Err() != nil {
			return nil, ctx.Err()
		}
	}
}

// prepare is pcm with dictation's sound processing, and false when there
// is no speech in it: a speech model may make words up for silence.
func (sp *Speech) prepare(ctx context.Context, pcm []byte) ([]byte, bool) {
	var an vad.Analysis
	switch {
	case sp.Sound != nil:
		f := dsp.ProcessFile(pcm, asr.SampleRate, *sp.Sound, sp.VAD)
		pcm, an = f.PCM, f.Analysis
	case sp.SkipSilence:
		an = vad.Analyze(pcm, asr.SampleRate, sp.VAD)
	}
	if !sp.SkipSilence || an.Speech {
		return pcm, true
	}
	if sp.Speech == nil {
		return pcm, false
	}
	segments, err := sp.Speech.Speech(ctx, pcm, asr.SampleRate)
	return pcm, err != nil || len(segments) > 0
}

// answerUpload recognises the recording and answers once it is done.
// Formats with times are recognised one utterance at a time, as
// `Voxt transcribe` does.
func (s *Server) answerUpload(ctx context.Context, w http.ResponseWriter, sp *Speech, m Model, up *upload) error {
	if up.format == "json" || up.format == "text" {
		text := ""
		if pcm, speech := sp.prepare(ctx, up.pcm); speech {
			req := sp.File
			req.Audio, req.Format, req.SampleRate = pcm, "pcm", asr.SampleRate
			res, err := sp.ASR.Transcribe(ctx, req)
			if err != nil {
				return err
			}
			text = sp.text(res.Text)
		}
		if up.format == "text" {
			writeText(w, "text/plain", text+"\n")
			return nil
		}
		writeJSON(w, http.StatusOK, map[string]any{"text": text})
		return nil
	}
	segs := []fileasr.Segment{}
	if err := sp.utterances(ctx, up.pcm, func(seg fileasr.Segment) error {
		segs = append(segs, seg)
		return nil
	}); err != nil {
		return err
	}
	var b strings.Builder
	switch up.format {
	case "srt":
		if err := fileasr.Write(&b, segs, fileasr.FormatSRT); err != nil {
			return err
		}
		writeText(w, "application/x-subrip", b.String())
	case "vtt":
		b.WriteString("WEBVTT\n")
		for _, seg := range segs {
			fmt.Fprintf(&b, "\n%s --> %s\n%s\n", vttTime(seg.Start), vttTime(seg.End), seg.Text)
		}
		writeText(w, "text/vtt", b.String())
	default:
		writeVerbose(w, sp, m, up, segs)
	}
	return nil
}

// utterances recognises pcm one utterance at a time.
func (sp *Speech) utterances(ctx context.Context, pcm []byte, each func(fileasr.Segment) error) error {
	pcm, speech := sp.prepare(ctx, pcm)
	if !speech {
		return nil
	}
	return fileasr.Run(ctx, bytes.NewReader(pcm), func(ctx context.Context, pcm []byte) (string, error) {
		req := sp.File
		req.Audio, req.Format, req.SampleRate = pcm, "pcm", asr.SampleRate
		res, err := sp.ASR.Transcribe(ctx, req)
		return sp.text(res.Text), err
	}, each)
}

func writeVerbose(w http.ResponseWriter, sp *Speech, m Model, up *upload, segs []fileasr.Segment) {
	type segment struct {
		ID    int     `json:"id"`
		Start float64 `json:"start"`
		End   float64 `json:"end"`
		Text  string  `json:"text"`
	}
	list := []segment{}
	var texts []string
	for i, seg := range segs {
		list = append(list, segment{i, seg.Start.Seconds(), seg.End.Seconds(), seg.Text})
		texts = append(texts, seg.Text)
	}
	writeJSON(w, http.StatusOK, map[string]any{
		"task": "transcribe", "model": m.ID, "language": sp.File.Lang, "duration": asr.Duration(up.pcm, asr.SampleRate).Seconds(),
		"text": asr.JoinText(texts), "segments": list,
	})
}

// streamUpload answers with server-sent events: a delta per utterance,
// then the whole text. An error after the first one is an event too.
func (s *Server) streamUpload(ctx context.Context, w http.ResponseWriter, sp *Speech, up *upload) error {
	control := http.NewResponseController(w)
	w.Header().Set("Content-Type", "text/event-stream")
	w.WriteHeader(http.StatusOK)
	send := func(event map[string]any) error {
		data, err := json.Marshal(event)
		if err != nil {
			return err
		}
		if _, err := fmt.Fprintf(w, "data: %s\n\n", data); err != nil {
			return err
		}
		return control.Flush()
	}
	var texts []string
	whole := ""
	err := sp.utterances(ctx, up.pcm, func(seg fileasr.Segment) error {
		texts = append(texts, seg.Text)
		joined := asr.JoinText(texts)
		delta := joined[len(whole):]
		whole = joined
		return send(map[string]any{"type": "transcript.text.delta", "delta": delta})
	})
	if err != nil {
		// The client may be gone; the log has the error either way.
		_ = send(map[string]any{"type": "error", "error": toAPIError(cause(ctx, err)).object()})
		return err
	}
	return send(map[string]any{"type": "transcript.text.done", "text": whole})
}

func writeText(w http.ResponseWriter, kind, text string) {
	w.Header().Set("Content-Type", kind+"; charset=utf-8")
	_, _ = io.WriteString(w, text) // the client left: nobody to tell
}

// vttTime is d as WebVTT writes it: HH:MM:SS.mmm.
func vttTime(d time.Duration) string {
	ms := max(d.Milliseconds(), 0)
	return fmt.Sprintf("%02d:%02d:%02d.%03d", ms/3_600_000, ms/60_000%60, ms/1000%60, ms%1000)
}

// patientBody is a request's body whose client may take its time, but not
// stop for longer than idle.
type patientBody struct {
	io.ReadCloser
	control *http.ResponseController
	idle    time.Duration
}

func (b *patientBody) Read(p []byte) (int, error) {
	_ = b.control.SetReadDeadline(time.Now().Add(b.idle)) // a connection without deadlines has none to set
	return b.ReadCloser.Read(p)
}

// done takes the deadline off: the recognition may be longer.
func (b *patientBody) done() { _ = b.control.SetReadDeadline(time.Time{}) }
