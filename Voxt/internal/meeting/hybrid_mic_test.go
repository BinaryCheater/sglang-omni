package meeting

import (
	"bytes"
	"context"
	"strings"
	"testing"
	"time"

	"github.com/sgl-project/sglang-omni/Voxt/internal/asr"
	"github.com/sgl-project/sglang-omni/Voxt/internal/store"
)

// TestFinalizeLabelsTheRoomOfACall: the call speaks for the first four of
// ten seconds; the microphone hears the room, and the call from the speakers.
func TestFinalizeLabelsTheRoomOfACall(t *testing.T) {
	call := append(levelPCM(4*time.Second, voiceLevel), levelPCM(6*time.Second, 0)...)
	remote := heard(said("S01", 0, 4, "remote words here"))
	abba, aabb := inTurn(3, "S01", "S02", "S02", "S01"), inTurn(3, "S01", "S01", "S02", "S02")
	three := heard(said("S01", 0, 2, "remote words here"), said("S01", 2, 4, "garbled echo"), said("S02", 4, 7, "first person"), said("S03", 7, 10, "second person"))
	for _, tc := range []struct {
		name string
		moss []asr.Result
		want string
	}{
		{"two people and the call's echo", []asr.Result{remote, three, abba, aabb}, "s1: remote words here\ns2: first person\ns3: second person"},
		{"one of them split when heard again", []asr.Result{remote, three, abba, inTurn(3, "S01", "S02", "S03", "S03")}, "s1: remote words here\ns2: first person\ns3: second person"},
		{"one person and the call's echo", []asr.Result{remote, heard(said("S01", 0, 2, "remote words here"), said("S01", 2, 4, "garbled echo"), said("S02", 4, 10, "my own words"))}, "s1: remote words here\nme: my own words"},
		{"one person with headphones", []asr.Result{remote, heard(said("S01", 4, 10, "my own words"))}, "s1: remote words here\nme: ordinary words"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			_, cfg, mt, d := roomMeeting(t, call, tc.moss...)
			if err := FinalizePass(context.Background(), cfg, mt, nil); err != nil {
				t.Fatal(err)
			}
			got := strings.Split(spokenRows(t, cfg, mt.ID), "\n")
			want := strings.Split(tc.want, "\n")
			if len(got) != len(want) || !sameLines(got, want) || len(d.requests) != len(tc.moss) {
				t.Errorf("MOSS asked %d times, saved %q, want %q", len(d.requests), got, want)
			}
		})
	}
}

func sameLines(a, b []string) bool {
	seen := map[string]int{}
	for i := range a {
		seen[a[i]]++
		seen[b[i]]--
	}
	for _, n := range seen {
		if n != 0 {
			return false
		}
	}
	return true
}

// TestRoomNumbersStayApartFromTheCalls: a room voice new in a later pass gets
// no number the save may give a new voice of the call.
func TestRoomNumbersStayApartFromTheCalls(t *testing.T) {
	s := &sharedMic{remote: 2}
	previous := []store.MeetingSegment{
		{Source: store.SegmentSystem, Speaker: "s1", EndMS: 4000},
		{Source: store.SegmentMic, Speaker: "s3", StartMS: 4000, EndMS: 7000},
	}
	lines := []Segment{
		{Source: SourceMic, Speaker: "s1", Start: 4 * time.Second, End: 7 * time.Second},
		{Source: SourceMic, Speaker: "s2", Start: 7 * time.Second, End: 10 * time.Second},
	}
	s.number(lines, previous, nil)
	if lines[0].Speaker != "s3" || speakerNumber(lines[1].Speaker) <= 3+s.remote {
		t.Errorf("speakers %q and %q", lines[0].Speaker, lines[1].Speaker)
	}
}

// TestManyVoicesShareTheLead: more voices make each sample shorter, so a
// request does not grow with them.
func TestManyVoicesShareTheLead(t *testing.T) {
	var clips []voiceClip
	for range voiceClips {
		clips = append(clips, voiceClip{pcm: levelPCM(voiceClipMax, voiceLevel)})
	}
	pcm, spans := joinClips(fitClips(clips))
	if got := asr.Duration(pcm, asr.SampleRate); got != voiceLead || spans[0].end < sharedVoiceMin {
		t.Errorf("%v of samples, the first ends at %v", got, spans[0].end)
	}
}

// diarizeCallOnly makes d MOSS for the system track alone, for tests of its
// numbers: the microphone keeps its ordinary lines.
func diarizeCallOnly(cfg *Config, d asr.Diarizer) {
	cfg.Diarizer = func(context.Context) (asr.Diarizer, error) { return &hearsSamples{Diarizer: d}, nil }
	onlyCall(cfg)
}

// hearsSamples answers as MOSS does a request that starts with the voices'
// samples: the inner answers' labels name the same voices in every request.
type hearsSamples struct {
	asr.Diarizer
	d sampledDiarizer // what the caller's has by now
}

func (h *hearsSamples) Diarize(ctx context.Context, req asr.FileRequest) (asr.Result, error) {
	lead, spans := joinClips(fitClips(h.d.clips))
	res, err := h.Diarizer.Diarize(ctx, req)
	if err != nil {
		return res, err
	}
	sampled := len(lead) > 0 && bytes.HasPrefix(req.Audio, lead)
	audio := req.Audio
	var parts []asr.SpeakerSegment
	if sampled {
		audio = audio[len(lead):]
		for i, c := range h.d.clips {
			parts = append(parts, asr.SpeakerSegment{Speaker: c.id, Start: spans[i].start, End: spans[i].end, Text: "sample"})
		}
	}
	for _, part := range res.Segments {
		if part.Speaker != "" {
			h.d.sample(part, audio)
		}
		if sampled {
			offset := asr.Duration(lead, asr.SampleRate)
			part.Start, part.End = part.Start+offset, part.End+offset
		}
		parts = append(parts, part)
	}
	res.Segments = parts
	return res, nil
}

func onlyCall(cfg *Config) {
	open, diarizer, track := cfg.ASR, cfg.Diarizer, SourceMic
	cfg.ASR = func(ctx context.Context, src Source) (TrackASR, error) {
		track = src
		return open(ctx, src)
	}
	cfg.Diarizer = func(ctx context.Context) (asr.Diarizer, error) {
		if track == SourceMic {
			return nil, nil
		}
		return diarizer(ctx)
	}
}
