package meeting

import (
	"context"
	"encoding/binary"
	"errors"
	"fmt"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/sgl-project/sglang-omni/Voxt/internal/asr"
	"github.com/sgl-project/sglang-omni/Voxt/internal/settings"
	"github.com/sgl-project/sglang-omni/Voxt/internal/store"
	"github.com/sgl-project/sglang-omni/Voxt/internal/vad"
)

const (
	voiceLevel = 8000 // loudVAD hears speech
	chimeLevel = 500  // it does not, though the track is not silent
)

// loudVAD takes every stretch above voiceLevel/2 for speech.
type loudVAD struct{}

func (loudVAD) Speech(_ context.Context, pcm []byte, _ int) ([]vad.Segment, error) {
	var out []vad.Segment
	for i := 0; i+1 < len(pcm); i += 2 {
		if int16(binary.LittleEndian.Uint16(pcm[i:])) < voiceLevel/2 {
			continue
		}
		if n := len(out); n > 0 && out[n-1].End == i/2 {
			out[n-1].End++
		} else {
			out = append(out, vad.Segment{Start: i / 2, End: i/2 + 1})
		}
	}
	return out, nil
}
func (loudVAD) Open(context.Context) (vad.ModelStream, error) { return nil, nil }

func levelPCM(d time.Duration, level int16) []byte {
	var out []byte
	for range samplesAt(d) {
		out = binary.LittleEndian.AppendUint16(out, uint16(level))
	}
	return out
}

// roomMeeting is a recorded ten-second meeting with speech on the
// microphone, and system on the system track; MOSS answers with results.
func roomMeeting(t *testing.T, system []byte, results ...asr.Result) (*Manager, Config, store.Meeting, *seqDiarizer) {
	t.Helper()
	m, file, _ := liveFixture(t, settings.MeetingTuning{})
	file.texts = []string{"ordinary words"}
	d := &seqDiarizer{results: results}
	m.cfg.Dir, m.cfg.VAD = t.TempDir(), loudVAD{}
	m.cfg.Settings = func() settings.Meeting { return settings.Meeting{Speakers: true} }
	m.cfg.Privacy = func() settings.Privacy { return settings.Privacy{KeepHistory: true, KeepAudio: true} }
	m.cfg.Diarizer = func(context.Context) (asr.Diarizer, error) { return d, nil }
	a := newArchive(filepath.Join(m.cfg.Dir, "room"))
	if err := a.Write(SourceMic, levelPCM(10*time.Second, voiceLevel)); err != nil {
		t.Fatal(err)
	}
	if err := a.Write(SourceSystem, system); err != nil {
		t.Fatal(err)
	}
	if err := a.Close(); err != nil {
		t.Fatal(err)
	}
	mt, err := m.cfg.Store.CreateMeeting(context.Background(), store.Meeting{
		ID: "room", Audio: "room", Status: store.MeetingFinishing, Mode: store.MeetingModeMeeting, DurationMS: 10000,
	})
	if err != nil {
		t.Fatal(err)
	}
	return m, m.cfg, mt, d
}

func said(label string, start, end int, text string) asr.SpeakerSegment {
	return asr.SpeakerSegment{Speaker: label, Start: time.Duration(start) * time.Second, End: time.Duration(end) * time.Second, Text: text}
}

func heard(lines ...asr.SpeakerSegment) asr.Result { return asr.Result{Segments: lines} }

// inTurn is MOSS's answer to voicesApart's clips of the given length.
func inTurn(seconds int, labels ...string) asr.Result {
	var out asr.Result
	for i, label := range labels {
		out.Segments = append(out.Segments, said(label, i*(seconds+1), i*(seconds+1)+seconds, "x"))
	}
	return out
}

// spokenRows is the saved transcript as "speaker: text" lines, in spoken order.
func spokenRows(t *testing.T, cfg Config, id string) string {
	t.Helper()
	_, rows, err := cfg.Store.Meeting(context.Background(), id)
	if err != nil {
		t.Fatal(err)
	}
	slices.SortStableFunc(rows, func(a, b store.MeetingSegment) int { return int(a.StartMS - b.StartMS) })
	var out []string
	for _, row := range rows {
		out = append(out, row.Speaker+": "+row.Text)
	}
	return strings.Join(out, "\n")
}

// TestFinalizeLabelsASharedMicrophone: with nobody on the system track, the
// people around the microphone get numbers; in every other case its lines
// are the ordinary transcript's, "me".
func TestFinalizeLabelsASharedMicrophone(t *testing.T) {
	silent := levelPCM(10*time.Second, 0)
	abba, aabb := inTurn(5, "S01", "S02", "S02", "S01"), inTurn(5, "S01", "S01", "S02", "S02")
	two := heard(said("S01", 0, 5, "first person"), said("S02", 5, 10, "second person"))
	const shared, alone = "s1: first person\ns2: second person", "me: ordinary words"
	for _, tc := range []struct {
		name   string
		system []byte
		moss   []asr.Result // its answers in order
		change func(*Config)
		want   string
		asked  int
	}{
		{name: "two people", system: silent, moss: []asr.Result{two, abba, aabb}, want: shared, asked: 3},
		{name: "no system recording", moss: []asr.Result{two, abba, aabb}, want: shared, asked: 3},
		{name: "a chime on the system track", system: levelPCM(10*time.Second, chimeLevel), moss: []asr.Result{two, abba, aabb}, want: shared, asked: 3},
		{name: "a sound taken for speech on the system track", system: levelPCM(800*time.Millisecond, voiceLevel), moss: []asr.Result{{}, two, abba, aabb}, want: shared, asked: 4},
		{name: "a short remark on the call", system: levelPCM(800*time.Millisecond, voiceLevel), moss: []asr.Result{heard(said("S01", 0, 1, "bye")), heard(said("S01", 0, 10, "ordinary words"))},
			want: "me: ordinary words\ns1: bye", asked: 2},
		{name: "one person", system: silent, moss: []asr.Result{heard(said("S01", 0, 10, "first person"))}, want: alone, asked: 1},
		{name: "one person and a stray line", system: silent,
			moss: []asr.Result{heard(said("S01", 0, 8, "first person"), said("S02", 8, 10, "stray"))}, want: alone, asked: 1},
		{name: "one person MOSS split by the words", system: silent, moss: []asr.Result{two, inTurn(5, "S01", "S02", "S01", "S02")}, want: alone, asked: 2},
		{name: "one person MOSS split by the words twice", system: silent, moss: []asr.Result{two, abba, inTurn(5, "S01", "S01", "S01", "S02")}, want: alone, asked: 3},
		{name: "no speaker marks", system: silent, moss: []asr.Result{{Text: "unlabeled"}}, want: alone, asked: 1},
		{name: "MOSS fails", system: silent, want: alone, change: func(cfg *Config) {
			cfg.Diarizer = func(context.Context) (asr.Diarizer, error) { return nil, errors.New("no memory") }
		}},
		{name: "labels off", system: silent, moss: []asr.Result{two}, want: alone, change: func(cfg *Config) {
			cfg.Settings = func() settings.Meeting { return settings.Meeting{} }
			cfg.DiarizerReady = func() bool { return false }
			cfg.Diarizer = func(context.Context) (asr.Diarizer, error) { return nil, nil }
		}},
		{name: "people on the call", system: levelPCM(10*time.Second, voiceLevel), moss: []asr.Result{two, heard(said("S01", 0, 10, "ordinary words"))},
			want: alone + "\n" + shared, asked: 2},
	} {
		t.Run(tc.name, func(t *testing.T) {
			_, cfg, mt, d := roomMeeting(t, tc.system, tc.moss...)
			if tc.change != nil {
				tc.change(&cfg)
			}
			last := 0.0
			if err := FinalizePass(context.Background(), cfg, mt, func(p float64) {
				if p < last-1e-9 || p > 1+1e-9 {
					t.Errorf("progress went from %v to %v", last, p)
				}
				last = p
			}); err != nil {
				t.Fatal(err)
			}
			if got := spokenRows(t, cfg, mt.ID); got != tc.want || len(d.requests) != tc.asked {
				t.Errorf("MOSS asked %d times, saved\n%s\nwant %d and\n%s", len(d.requests), got, tc.asked, tc.want)
			}
		})
	}
}

// TestSharedMicrophoneKeepsLinesMOSSMissed: with the live pieces MOSS still
// hears the whole track, and a live line it left out stays, with no speaker.
func TestSharedMicrophoneKeepsLinesMOSSMissed(t *testing.T) {
	m, cfg, mt, d := roomMeeting(t, levelPCM(10*time.Second, 0),
		heard(said("S01", 0, 3, "first person"), said("S02", 3, 6, "second person")), inTurn(3, "S01", "S02", "S02", "S01"), inTurn(3, "S01", "S01", "S02", "S02"))
	live := m.startLivePieces(mt.ID, ModeMeeting)
	t.Cleanup(live.discard)
	live.add(Segment{Source: SourceMic, Speaker: "me", End: 6 * time.Second, Text: "live head"})
	live.add(Segment{Source: SourceMic, Speaker: "me", Start: 6 * time.Second, End: 10 * time.Second, Text: "live tail"})
	cfg.livePieces = live
	if err := FinalizePass(context.Background(), cfg, mt, nil); err != nil {
		t.Fatal(err)
	}
	if got, want := spokenRows(t, cfg, mt.ID), "s1: first person\ns2: second person\n: live tail"; got != want {
		t.Errorf("saved\n%s\nwant\n%s", got, want)
	}
	if len(d.requests) != 3 || len(d.requests[0].Audio) != len(levelPCM(10*time.Second, 0)) {
		t.Errorf("MOSS did not get the whole microphone track in one request")
	}
}

// TestSeveralVoicesNeedsOneRequest: MOSS numbers voices afresh per request,
// so a second number in the next one is no second person.
func TestSeveralVoicesNeedsOneRequest(t *testing.T) {
	a := Segment{Speaker: "s1", End: time.Minute}
	b := Segment{Speaker: "s2", Start: time.Minute, End: 2 * time.Minute}
	if !severalVoices([]Segment{a, b}) {
		t.Error("two voices in one request are not two people")
	}
	b.mtdChunk = 1
	if severalVoices([]Segment{a, b}) {
		t.Error("a new number in the next request made one person two")
	}
	strays := []Segment{{Speaker: "s2", End: 2 * time.Second}, {Speaker: "s2", End: 2 * time.Second, mtdChunk: 1}, {Speaker: "s1", End: time.Minute, mtdChunk: 1}}
	if severalVoices(strays) {
		t.Error("stray lines of two requests added up to a person")
	}
}

// TestLiveSystemTextIsNoSharedMicrophone: speaker labels turned on during a
// call leave the system track's live lines, whose audio is not scanned again.
func TestLiveSystemTextIsNoSharedMicrophone(t *testing.T) {
	_, cfg, mt, d := roomMeeting(t, levelPCM(10*time.Second, voiceLevel),
		heard(said("S01", 0, 5, "first person"), said("S02", 5, 10, "second person")))
	live := &livePieces{meeting: mt.ID, tracks: map[Source]*pieceTrack{SourceSystem: {}}}
	live.add(Segment{Source: SourceSystem, End: 10 * time.Second, Text: "remote words"})
	cfg.livePieces = live
	if err := FinalizePass(context.Background(), cfg, mt, nil); err != nil {
		t.Fatal(err)
	}
	if got, want := spokenRows(t, cfg, mt.ID), "me: ordinary words\n: remote words"; got != want || len(d.requests) != 0 {
		t.Errorf("saved\n%s\nwant\n%s", got, want)
	}
}

// TestRetranscribingASharedMicrophoneKeepsNames: numbers can come back in
// another order; a saved name stays with its turns, whatever MOSS does.
func TestRetranscribingASharedMicrophoneKeepsNames(t *testing.T) {
	first := heard(said("S01", 0, 5, "first person"), said("S02", 5, 10, "second person"))
	swapped := heard(said("S02", 0, 5, "first again"), said("S01", 5, 10, "second again"))
	for _, tc := range []struct {
		name   string
		second asr.Result
		change func(*Config)
		want   string
		fails  bool
	}{
		{name: "numbers swapped", second: swapped, want: "s1: first again\ns2: second again"},
		{name: "MOSS fails", fails: true, want: "s1: first person\ns2: second person", change: func(cfg *Config) {
			cfg.Diarizer = func(context.Context) (asr.Diarizer, error) { return nil, errors.New("no memory") }
		}},
		{name: "labels off", want: "s1: a\n: b\n: c\ns2: d\ns2: e", change: func(cfg *Config) {
			cfg.Settings = func() settings.Meeting { return settings.Meeting{} }
			ta, _ := cfg.ASR(context.Background(), SourceMic)
			ta = TrackASR{Caps: ta.Caps, File: &overlapFileASR{texts: []string{"a", "b", "c", "d", "e"}}}
			ta.Caps.MaxDuration = 3 * time.Second
			cfg.ASR = func(context.Context, Source) (TrackASR, error) { return ta, nil }
		}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			ctx := context.Background()
			m, cfg, mt, _ := roomMeeting(t, levelPCM(10*time.Second, 0), first, inTurn(5, "S01", "S02", "S02", "S01"), inTurn(5, "S01", "S01", "S02", "S02"), tc.second)
			if err := FinalizePass(ctx, cfg, mt, nil); err != nil {
				t.Fatal(err)
			}
			if err := m.RenameSpeakers(ctx, mt.ID, map[string]string{"s1": "Pat"}); err != nil {
				t.Fatal(err)
			}
			if tc.change != nil {
				tc.change(&m.cfg)
			}
			if err := m.Reprocess(ctx, mt.ID); (err != nil) != tc.fails {
				t.Fatalf("Reprocess = %v", err)
			}
			if got := spokenRows(t, cfg, mt.ID); got != tc.want {
				t.Errorf("saved\n%s\nwant\n%s", got, tc.want)
			}
		})
	}
}

// TestPowerSavingLabelsASharedMicrophone: a merged stream tells the voices
// apart but calls them all "me". When nobody spoke on the system track, its
// numbers reach the saved lines, with a final pass or without.
func TestPowerSavingLabelsASharedMicrophone(t *testing.T) {
	line := func(src Source, speaker, voice string, start, end int) Segment {
		return Segment{Source: src, Speaker: speaker, voice: voice, Start: time.Duration(start) * time.Second,
			End: time.Duration(end) * time.Second, Text: fmt.Sprintf("from %d", start), Final: true}
	}
	me := func(voice string, start, end int) Segment { return line(SourceMic, "me", voice, start, end) }
	const alone = "me: from 0\nme: from 5"
	for _, tc := range []struct {
		name  string
		lines []Segment
		off   bool
		want  string
	}{
		{name: "two people", lines: []Segment{me("s1", 0, 5), me("s2", 5, 10)}, want: "s1: from 0\ns2: from 5"},
		{name: "one person", lines: []Segment{me("s1", 0, 5), me("s1", 5, 10)}, want: alone},
		{name: "one person and a stray line", lines: []Segment{me("s1", 0, 5), me("s1", 5, 8), me("s2", 8, 10)}, want: alone + "\nme: from 8"},
		{name: "labels off", lines: []Segment{me("s1", 0, 5), me("s2", 5, 10)}, off: true, want: alone},
		{name: "someone on the call", lines: []Segment{me("s1", 0, 4), line(SourceSystem, "s3", "", 4, 5), me("s2", 5, 10)},
			want: "me: from 0\ns3: from 4\nme: from 5"},
	} {
		for _, keep := range []bool{false, true} {
			t.Run(fmt.Sprintf("%s, live kept %t", tc.name, keep), func(t *testing.T) {
				_, cfg, mt, d := roomMeeting(t, levelPCM(10*time.Second, 0))
				cfg.DiarizerReady = func() bool { return false } // as on the Neural Engine
				cfg.keepLive, cfg.preserveLiveSpeakers = keep, true
				cfg.Settings = func() settings.Meeting { return settings.Meeting{Speakers: !tc.off} }
				live := &livePieces{meeting: mt.ID, merged: true, tracks: map[Source]*pieceTrack{SourceSystem: {}}}
				cfg.livePieces = live
				var rows []store.MeetingSegment
				for i, seg := range tc.lines {
					live.add(seg)
					row := segmentToStore(seg, seg.Source)
					row.Idx = i
					rows = append(rows, row)
				}
				if err := cfg.Store.AppendSegments(context.Background(), mt.Seq, rows); err != nil {
					t.Fatal(err)
				}
				if err := FinalizePass(context.Background(), cfg, mt, nil); err != nil {
					t.Fatal(err)
				}
				if got := spokenRows(t, cfg, mt.ID); got != tc.want || len(d.requests) != 0 {
					t.Errorf("saved\n%s\nwant\n%s", got, tc.want)
				}
			})
		}
	}
}

// TestMergedPieceCarriesItsVoice: the stream's number behind "me" reaches
// the meeting's pieces, and the line shown live stays "me".
func TestMergedPieceCarriesItsVoice(t *testing.T) {
	var got Segment
	l := &Live{Source: SourceSystem, OnPiece: func(s Segment) { got = s }}
	l.piece("hello", time.Second, []asr.SpeakerSegment{{Speaker: "me", Voice: "s2"}})
	if got.Source != SourceMic || got.Speaker != "me" || got.voice != "s2" {
		t.Errorf("piece %+v", got)
	}
}

// TestSampledDiarizerKeepsNumbers: a later request starts with a sample of
// each voice, whose new numbers name the rest; the samples leave no line.
func TestSampledDiarizerKeepsNumbers(t *testing.T) {
	ctx := context.Background()
	inner := &seqDiarizer{results: []asr.Result{
		heard(said("S01", 0, 4, "first"), said("S02", 4, 14, "second")),
		// 4 s of S01, a gap, 8 s of S02, a gap: the request itself starts at 14 s.
		{Text: "everything", Segments: []asr.SpeakerSegment{said("S02", 0, 4, "first"), said("S01", 5, 13, "second"),
			said("S01", 14, 18, "second again"), said("S03", 18, 22, "a third"), said("S02", 22, 24, "first again")}},
		{Text: "samples and words"}, {Text: "words"},
	}}
	d := &sampledDiarizer{Diarizer: inner}
	audio := levelPCM(14*time.Second, voiceLevel)
	for i, want := range []asr.Result{
		heard(said("S01", 0, 4, "first"), said("S02", 4, 14, "second")),
		heard(said("S02", 0, 4, "second again"), said("S03", 4, 8, "a third"), said("S01", 8, 10, "first again")),
		{Text: "words"}, // no marks: asked again without the samples
	} {
		got, err := d.Diarize(ctx, asr.FileRequest{Audio: audio})
		if err != nil || got.Text != want.Text || !slices.Equal(got.Segments, want.Segments) {
			t.Errorf("request %d: %+v, %v; want %+v", i, got, err, want)
		}
	}
	for i, want := range []time.Duration{14 * time.Second, 28 * time.Second, 33 * time.Second, 14 * time.Second} {
		if got := asr.Duration(inner.requests[i].Audio, asr.SampleRate); got != want {
			t.Errorf("request %d has %v of audio, want %v", i, got, want)
		}
	}
}

// TestMicrophoneRequestsCarryNoText: the last lines as text make MOSS leave
// out its speaker marks, so the microphone's later requests have none.
func TestMicrophoneRequestsCarryNoText(t *testing.T) {
	inner := &seqDiarizer{results: []asr.Result{heard(said("S01", 0, 1, "hello team")), heard(said("S01", 2, 3, "more"))}}
	d := &sampledDiarizer{Diarizer: inner}
	pcm := make([]byte, 200*asr.BytesPerSecond)
	if _, err := diarizeTrack(context.Background(), SourceMic, d, asr.FileRequest{}, asr.SampleRate, pcm, []vad.Segment{{End: len(pcm) / 2}}, false, nil); err != nil {
		t.Fatal(err)
	}
	if len(inner.requests) != 2 || inner.requests[1].Prompt != mossPrompt {
		t.Errorf("the later requests %d, the last prompt %q", len(inner.requests), inner.requests[len(inner.requests)-1].Prompt)
	}
}

// cutDiarizer cuts every answer at the token limit.
type cutDiarizer struct{ *seqDiarizer }

func (d cutDiarizer) Diarize(ctx context.Context, req asr.FileRequest) (asr.Result, error) {
	res, _ := d.seqDiarizer.Diarize(ctx, req)
	return res, &asr.Error{Kind: asr.KindServer, Code: asr.CodeTokenLimit}
}

// TestSampledDiarizerReadsACutAnswer: diarizeTrack keeps a short piece's cut
// answer, which must not have the voices' samples in it.
func TestSampledDiarizerReadsACutAnswer(t *testing.T) {
	d := &sampledDiarizer{
		Diarizer: cutDiarizer{&seqDiarizer{results: []asr.Result{heard(said("S02", 0, 4, "the sample"), said("S02", 5, 9, "the piece"))}}},
		clips:    []voiceClip{{"S01", levelPCM(4*time.Second, voiceLevel)}}, seen: 1,
	}
	got, err := d.Diarize(context.Background(), asr.FileRequest{Audio: levelPCM(10*time.Second, voiceLevel)})
	var limit *asr.Error
	if !errors.As(err, &limit) || limit.Code != asr.CodeTokenLimit {
		t.Errorf("error %v", err)
	}
	if want := []asr.SpeakerSegment{said("S01", 0, 4, "the piece")}; !slices.Equal(got.Segments, want) {
		t.Errorf("segments %+v, want %+v", got.Segments, want)
	}
}
