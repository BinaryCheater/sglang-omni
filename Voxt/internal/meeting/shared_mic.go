package meeting

// People around one Mac share its microphone. The final pass tells them
// apart on the microphone's own track (in a call: hybrid_mic.go).

import (
	"context"
	"fmt"
	"slices"
	"time"

	"github.com/sgl-project/sglang-omni/Voxt/internal/asr"
	"github.com/sgl-project/sglang-omni/Voxt/internal/store"
	"github.com/sgl-project/sglang-omni/Voxt/internal/vad"
)

// sharedVoiceMin is how long a second voice must speak before the
// microphone counts as shared: one person split in two by a stray line
// stays "Me". Live numbers need the same three seconds.
const sharedVoiceMin = 3 * time.Second

// sharedMic is a microphone track MOSS labels after its ordinary pass.
type sharedMic struct {
	speech  []vad.Segment // of the whole track, live pieces included
	samples int           // of speech: the labelling's weight in the progress
	// Set by onCall for the microphone of a call:
	call   []vad.Segment // where the call speaks
	muted  []vad.Segment // stretches of the microphone that are only the call
	system []Segment     // what it says
	remote int           // the highest number of the call's voices
}

// findSharedMic says whether the microphone may hold several people: it has
// speech, and the system track no live text, whose voices are not known.
func findSharedMic(ctx context.Context, cfg Config, dir string, live *livePieces, found map[Source]*trackSpeech) (*sharedMic, error) {
	mic := found[SourceMic]
	if mic == nil {
		return nil, nil
	}
	if spoken, _ := live.take(SourceSystem, nil); len(spoken) > 0 {
		return nil, nil
	}
	if live.has(SourceMic) {
		// The pieces' part was not scanned: MOSS needs all of it.
		whole, err := findTrackSpeech(ctx, cfg, dir, SourceMic, nil)
		if err != nil || whole == nil {
			return nil, err
		}
		mic = whole
	}
	if len(mic.speech) == 0 {
		return nil, nil
	}
	return &sharedMic{speech: mic.speech, samples: mic.samples}, nil
}

// finish decides who speaks on the microphone's ordinary lines. With s nil
// they are all "me", unless an earlier pass numbered the microphone: a line
// within one of its turns then keeps that number, and the others have none.
func (s *sharedMic) finish(ctx context.Context, cfg Config, dir string, mic []Segment, previous []store.MeetingSegment, names map[string]string, onProgress func(float64)) ([]Segment, error) {
	if s != nil {
		lines, shared, err := s.label(ctx, cfg, dir, mic, previous, names, onProgress)
		if err != nil || shared {
			return lines, err
		}
	} else if hasNumberedMic(previous) {
		for i := range mic {
			mic[i].Speaker = ""
		}
		keepLiveSpeakers(mic, SourceMic, previous, names)
		return mic, nil
	}
	for i := range mic {
		mic[i].Speaker = "me"
	}
	return mic, nil
}

// label is the microphone as MOSS heard it, with a number per person, and
// plain's lines it missed; false when it heard one person or failed. A
// transcript that already has numbers is not replaced by one without
// after a failure: the pass fails and keeps what is saved.
func (s *sharedMic) label(ctx context.Context, cfg Config, dir string, plain []Segment, previous []store.MeetingSegment, names map[string]string, onProgress func(float64)) (lines []Segment, shared bool, err error) {
	named := slices.ContainsFunc(previous, func(row store.MeetingSegment) bool {
		return row.Source == store.SegmentMic && names[row.Speaker] != ""
	})
	lines, shared, err = s.diarize(ctx, cfg, dir, named, onProgress)
	if err != nil {
		if hasNumberedMic(previous) || ctx.Err() != nil {
			return nil, false, err
		}
		if cfg.Log != nil {
			cfg.Log(fmt.Sprintf("microphone speaker labels failed, kept the ordinary transcript: %v", err))
		}
		return nil, false, nil
	}
	room, call := s.split(lines)
	if !shared && len(call) == 0 {
		return nil, false, nil
	}
	lost := s.missing(plain, lines)
	lines = room
	slices.SortStableFunc(lines, bySegmentStart)
	if !shared {
		// One person, on speakers: MOSS cuts at every change of voice, where
		// an ordinary line has the call's words and theirs in one.
		lines = append(lines, lost...)
		for i := range lines {
			lines[i].Speaker = "me"
		}
		slices.SortStableFunc(lines, bySegmentStart)
		return lines, true, nil
	}
	s.number(lines, previous, names)
	for i := range lost {
		lost[i].Speaker = "" // someone in the room
	}
	lines = append(lines, lost...)
	slices.SortStableFunc(lines, bySegmentStart)
	return lines, true, nil
}

// diarize is the whole microphone track as MOSS hears it; shared says it
// holds two people, which the user's own names (named) settle already.
func (s *sharedMic) diarize(ctx context.Context, cfg Config, dir string, named bool, onProgress func(float64)) (lines []Segment, shared bool, err error) {
	pcm, rate, err := readTrackPCM(cfg, trackPath(dir, SourceMic))
	if err != nil {
		return nil, false, err
	}
	ta, err := cfg.ASR(ctx, SourceMic)
	if err != nil {
		return nil, false, err
	}
	d, err := cfg.Diarizer(ctx)
	if err != nil || d == nil {
		return nil, false, err
	}
	if rate != asr.SampleRate {
		return nil, false, fmt.Errorf("meeting: microphone recorded at %d Hz", rate)
	}
	s.mute(pcm)
	_, req := finalRequest(ta, rate)
	lines, err = diarizeTrack(ctx, SourceMic, scriptedDiarizer{&sampledDiarizer{Diarizer: d}, ta.Script, ta.Spoken}, req, rate, pcm, s.speech, false, onProgress)
	if err != nil || named {
		return lines, len(lines) > 0, err
	}
	people, _ := s.split(lines)
	if !severalVoices(people) {
		return lines, false, nil
	}
	req.Prompt = mossPrompt
	shared, err = voicesApart(ctx, d, req, pcm, people)
	return lines, shared, err
}

// missing is the ordinary lines MOSS left out: less than half of their
// speech is in its lines.
func (s *sharedMic) missing(plain, labeled []Segment) []Segment {
	var out []Segment
	for _, line := range plain {
		start, end := samplesAt(line.Start), samplesAt(line.End)
		spoken, covered := 0, 0
		for _, sp := range s.speech {
			a, b := max(start, sp.Start), min(end, sp.End)
			if a >= b {
				continue
			}
			spoken += b - a
			at := a // MOSS lines can overlap: count each sample once
			for _, l := range labeled {
				from, to := max(at, samplesAt(l.Start)), min(b, samplesAt(l.End))
				if from < to {
					covered += to - from
					at = to
				}
			}
		}
		if covered*2 < spoken {
			out = append(out, line)
		}
	}
	return out
}

// severalVoices says whether MOSS heard two people within one request.
// It numbers voices afresh in every request, so a new number in a later
// one alone can be the same person.
func severalVoices(lines []Segment) bool {
	type voice struct {
		chunk int
		id    string
	}
	spoke := map[voice]time.Duration{}
	heard := map[int]int{}
	for _, l := range lines {
		if speakerNumber(l.Speaker) == 0 {
			continue
		}
		v := voice{l.mtdChunk, l.Speaker}
		before := spoke[v]
		spoke[v] += l.End - l.Start
		if before < sharedVoiceMin && spoke[v] >= sharedVoiceMin {
			heard[l.mtdChunk]++
		}
	}
	for _, n := range heard {
		if n > 1 {
			return true
		}
	}
	return false
}

func hasNumberedMic(rows []store.MeetingSegment) bool {
	return slices.ContainsFunc(rows, func(row store.MeetingSegment) bool {
		return row.Source == store.SegmentMic && speakerNumber(row.Speaker) != 0
	})
}

// labelStreamVoices numbers a merged meeting's microphone lines (mic, in
// place) with the voices its stream told apart (Segment.voice), when no
// remote voice spoke and two people did; false: they stay "Me".
func labelStreamVoices(mic []Segment, live *livePieces, previous []store.MeetingSegment) bool {
	if !live.isMerged() || slices.ContainsFunc(previous, func(row store.MeetingSegment) bool {
		return row.Source == store.SegmentSystem && speakerNumber(row.Speaker) != 0
	}) {
		return false
	}
	pieces, _ := live.take(SourceMic, nil)
	spoke := map[string]time.Duration{}
	several := 0
	for _, p := range pieces {
		if p.voice == "" {
			continue
		}
		before := spoke[p.voice]
		spoke[p.voice] += p.End - p.Start
		if before < sharedVoiceMin && spoke[p.voice] >= sharedVoiceMin {
			several++
		}
	}
	if several < 2 {
		return false
	}
	for i := range mic {
		var most time.Duration
		mic[i].Speaker = "" // a line no piece covers: someone in the room
		for _, p := range pieces {
			if both := min(mic[i].End, p.End) - max(mic[i].Start, p.Start); both > most {
				most, mic[i].Speaker = both, p.voice
			}
		}
	}
	return true
}

// keptStreamVoices is the microphone's live lines with the voices of
// labelStreamVoices, for a meeting that keeps its live transcript; nil
// leaves the saved lines as they are.
func keptStreamVoices(live *livePieces, previous []store.MeetingSegment) map[Source][]Segment {
	var mic []Segment
	for _, row := range previous {
		if row.Source == store.SegmentMic {
			mic = append(mic, storeSegmentToMeeting(row))
		}
	}
	if !labelStreamVoices(mic, live, previous) {
		return nil
	}
	return map[Source][]Segment{SourceMic: mic}
}
