package meeting

import (
	"cmp"
	"context"
	"errors"
	"fmt"
	"slices"
	"strings"
	"time"

	"github.com/sgl-project/sglang-omni/Voxt/internal/asr"
)

const (
	voiceClipMax = 8 * time.Second  // of one voice's sample
	voiceClipMin = time.Second      // of the first sample of someone who said little
	voiceClipGap = time.Second      // of silence after it
	voiceClips   = 16               // the most voices a request starts with
	voiceLead    = 72 * time.Second // of samples in one request: many voices get shorter ones
)

// voiceClip is a sample of a voice MOSS numbered, from the meeting itself.
type voiceClip struct {
	id  string // S01, S02…
	pcm []byte
}

// sampledDiarizer keeps a voice's number from one request to the next: each
// request starts with a few seconds of every voice heard so far, and the
// numbers MOSS gives those name the rest. Giving it the last labelled lines
// as text instead (diarizeTrack's carry) often makes it leave out every
// speaker mark.
type sampledDiarizer struct {
	asr.Diarizer
	clips []voiceClip
	seen  int // the highest number given
}

func (d *sampledDiarizer) Diarize(ctx context.Context, req asr.FileRequest) (asr.Result, error) {
	req.Prompt, _, _ = strings.Cut(req.Prompt, mossCarry)
	audio := req.Audio
	lead, spans := joinClips(fitClips(d.clips))
	req.Audio = append(lead, audio...)
	res, err := d.Diarizer.Diarize(ctx, req)
	if err == nil && len(lead) > 0 && len(res.Segments) == 0 {
		// Its text has the samples' words in it, and nothing to cut them by.
		lead, spans, req.Audio = nil, nil, audio
		res, err = d.Diarizer.Diarize(ctx, req)
	}
	// An answer cut at the token limit is still read: diarizeTrack keeps it
	// for a piece too short to halve, and it must not have the samples.
	var limit *asr.Error
	if err != nil && (!errors.As(err, &limit) || limit.Code != asr.CodeTokenLimit) {
		return res, err
	}
	ids := map[string]string{}
	for i, id := range labelsIn(res.Segments, spans) {
		if _, taken := ids[id]; id != "" && !taken {
			ids[id] = d.clips[i].id
		}
	}
	offset := asr.Duration(lead, asr.SampleRate)
	var parts []asr.SpeakerSegment
	for _, part := range res.Segments {
		if part.End <= offset {
			continue // a sample
		}
		part.Start, part.End = max(part.Start-offset, 0), part.End-offset
		if mtdSpeaker(part.Speaker) != "" {
			if ids[part.Speaker] == "" {
				d.seen++
				ids[part.Speaker] = fmt.Sprintf("S%02d", d.seen)
			}
			part.Speaker = ids[part.Speaker]
			d.sample(part, audio)
		}
		parts = append(parts, part)
	}
	res.Segments = parts
	if len(lead) > 0 {
		res.Text = "" // it has the samples' words
	}
	return res, err
}

// sample keeps part as its voice's sample: the first long enough, and until
// then the longest.
func (d *sampledDiarizer) sample(part asr.SpeakerSegment, audio []byte) {
	i := slices.IndexFunc(d.clips, func(c voiceClip) bool { return c.id == part.Speaker })
	length := part.End - part.Start
	if length < voiceClipMin || i < 0 && len(d.clips) == voiceClips {
		return
	}
	clip := voiceClip{part.Speaker, clipPCM(audio, part.Start, part.End)}
	if i < 0 {
		d.clips = append(d.clips, clip)
	} else if had := asr.Duration(d.clips[i].pcm, asr.SampleRate); had < sharedVoiceMin && length > had {
		d.clips[i] = clip
	}
}

// clipPCM is a copy of audio from start to end, at most voiceClipMax.
func clipPCM(audio []byte, start, end time.Duration) []byte {
	from := min(samplesAt(start)*2, len(audio))
	to := min(samplesAt(min(end, start+voiceClipMax))*2, len(audio))
	return slices.Clone(audio[from:max(from, to)])
}

// fitClips shortens the samples to what voiceLead leaves each of them.
func fitClips(clips []voiceClip) []voiceClip {
	out := slices.Clone(clips)
	for i, c := range out {
		out[i].pcm = clipPCM(c.pcm, 0, voiceLead/time.Duration(len(clips))-voiceClipGap)
	}
	return out
}

// joinClips is the clips one after another with silence between, and where
// each one is.
func joinClips(clips []voiceClip) (pcm []byte, spans []mtdWindow) {
	for _, c := range clips {
		start := asr.Duration(pcm, asr.SampleRate)
		pcm = append(pcm, c.pcm...)
		spans = append(spans, mtdWindow{start, asr.Duration(pcm, asr.SampleRate)})
		pcm = append(pcm, asr.Silence(voiceClipGap)...)
	}
	return pcm, spans
}

// labelsIn is the speaker heard longest in each span, "" for none.
func labelsIn(parts []asr.SpeakerSegment, spans []mtdWindow) []string {
	labels := make([]string, len(spans))
	for i, span := range spans {
		heard := map[string]time.Duration{}
		for _, part := range parts {
			if both := min(part.End, span.end) - max(part.Start, span.start); both > 0 && mtdSpeaker(part.Speaker) != "" {
				heard[part.Speaker] += both
				if best := labels[i]; best == "" || heard[part.Speaker] > heard[best] {
					labels[i] = part.Speaker
				}
			}
		}
	}
	return labels
}

// voicesApart says whether a second voice is really another person. MOSS
// follows the words too, and gives one person reading a dialogue two
// numbers. So it hears the voice that spoke most with each other one again,
// out of context, in two orders that are not simply taking turns, which is
// what it guesses from words. Two people must come back exactly as they are
// in the first; in the second one of them may come back as two.
func voicesApart(ctx context.Context, d asr.Diarizer, req asr.FileRequest, pcm []byte, lines []Segment) (bool, error) {
	spoke := map[string]time.Duration{}
	turns := map[string][]Segment{}
	for _, l := range lines {
		if speakerNumber(l.Speaker) != 0 {
			spoke[l.Speaker] += l.End - l.Start
			turns[l.Speaker] = append(turns[l.Speaker], l)
		}
	}
	var ids []string
	for id := range turns {
		if spoke[id] < sharedVoiceMin {
			continue
		}
		ids = append(ids, id)
		slices.SortStableFunc(turns[id], func(a, b Segment) int { return cmp.Compare(b.End-b.Start, a.End-a.Start) })
	}
	slices.SortFunc(ids, func(a, b string) int {
		return cmp.Or(cmp.Compare(spoke[b], spoke[a]), cmp.Compare(speakerNumber(a), speakerNumber(b)))
	})
	for _, other := range ids[min(1, len(ids)):] {
		apart := true
		for round, order := range [][]string{{ids[0], other, other, ids[0]}, {ids[0], ids[0], other, other}} {
			next := map[string]int{ids[0]: 2 * round, other: 2 * round} // other sentences each time
			var clips []voiceClip
			for _, id := range order {
				l := turns[id][next[id]%len(turns[id])]
				next[id]++
				clips = append(clips, voiceClip{id, clipPCM(pcm, l.Start, l.End)})
			}
			var spans []mtdWindow
			req.Audio, spans = joinClips(clips)
			res, err := d.Diarize(ctx, req)
			if err != nil {
				return false, err
			}
			labels := labelsIn(res.Segments, spans)
			if apart = sameVoices(order, labels) || round == 1 && onePersonTwice(labels); !apart {
				break
			}
		}
		if apart {
			return true, nil
		}
	}
	return false, nil
}

// onePersonTwice says whether labels, of a voice's two clips and then
// another's, tell the voices apart and only split one of them.
func onePersonTwice(labels []string) bool {
	a, b, c, d := labels[0], labels[1], labels[2], labels[3]
	return !slices.Contains(labels, "") && a != c && a != d && b != c && b != d && (a == b || c == d)
}

// sameVoices says whether labels tell the clips apart exactly as ids do.
func sameVoices(ids, labels []string) bool {
	for i, label := range labels {
		for j := range i {
			if label == "" || (label == labels[j]) != (ids[i] == ids[j]) {
				return false
			}
		}
	}
	return true
}
