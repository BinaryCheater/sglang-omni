package meeting

// People in one room on a call: the microphone hears them, and the call too
// when it plays from the speakers. MOSS tells all these voices apart; the
// ones that speak only while the call does, and say its words, are the call's.

import (
	"slices"
	"strconv"

	"github.com/sgl-project/sglang-omni/Voxt/internal/store"
	"github.com/sgl-project/sglang-omni/Voxt/internal/vad"
)

const (
	// callVoice is the share of a microphone voice's speech that falls into
	// the call's from which on the voice is the call's.
	callVoice = 0.7
	// callWords is the share of that voice's speech whose words must be the
	// call's too: someone with headphones may speak only while others do.
	callWords = 0.3
	// callOnly is that share for a stretch of the microphone whose words are
	// the call's too: MOSS need not hear it.
	callOnly = 0.9
)

// onCall prepares the labelling of the microphone's plain lines in a call
// that said system, while speech was found on its track. nil when only the
// call is on the microphone, or voice matching is on, which numbers the
// system track again when it is saved.
func (s *sharedMic) onCall(plain, system []Segment, call *trackSpeech, voices voicePass) *sharedMic {
	if s == nil || call == nil || voices.model != nil {
		return nil
	}
	room := &sharedMic{samples: s.samples, call: call.speech, system: system}
	for _, l := range system {
		room.remote = max(room.remote, speakerNumber(l.Speaker))
	}
	own := dropEchoes(plain, system)
	for _, sp := range s.speech {
		inCall := float64(covered(sp, call.speech)) >= callOnly*float64(sp.End-sp.Start)
		if !inCall || slices.ContainsFunc(own, func(l Segment) bool { return samplesAt(l.Start) < sp.End && sp.Start < samplesAt(l.End) }) {
			room.speech = append(room.speech, sp)
		} else {
			room.muted = append(room.muted, sp)
		}
	}
	if len(room.speech) == 0 {
		return nil
	}
	return room
}

// split is the lines of the people in the room and those of the call's
// voices. A voice of the call that speaks when the call does not is someone
// in the room MOSS mistook: that line stays, with no speaker.
func (s *sharedMic) split(lines []Segment) (room, call []Segment) {
	if len(s.call) == 0 {
		return lines, nil
	}
	spoke, during, same := map[string]int{}, map[string]int{}, map[string]int{}
	inCall := make([]int, len(lines))
	for i, l := range lines {
		sp := vad.Segment{Start: samplesAt(l.Start), End: samplesAt(l.End)}
		inCall[i] = covered(sp, s.call)
		spoke[l.Speaker] += sp.End - sp.Start
		during[l.Speaker] += inCall[i]
		if isEcho(l.Text, systemTextNear(s.system, l.Start, l.End)) {
			same[l.Speaker] += sp.End - sp.Start
		}
	}
	for i, l := range lines {
		all := float64(spoke[l.Speaker])
		if l.Speaker != "" && float64(during[l.Speaker]) >= callVoice*all && float64(same[l.Speaker]) >= callWords*all {
			if 2*inCall[i] >= samplesAt(l.End)-samplesAt(l.Start) {
				call = append(call, l)
				continue
			}
			l.Speaker = ""
		}
		room = append(room, l)
	}
	return room, call
}

// number gives the room's voices their numbers in the meeting: after the
// call's, also once the save matches those to an earlier pass's.
func (s *sharedMic) number(lines []Segment, previous []store.MeetingSegment, names map[string]string) {
	next, ids := s.remote, map[string]string{}
	for i, l := range lines {
		if speakerNumber(l.Speaker) == 0 || s.remote == 0 {
			continue
		}
		if ids[l.Speaker] == "" {
			next++
			ids[l.Speaker] = "s" + strconv.Itoa(next)
		}
		lines[i].Speaker = ids[l.Speaker]
	}
	keepLiveSpeakers(lines, SourceMic, previous, names)
	highest := 0
	for _, row := range previous {
		highest = max(highest, speakerNumber(row.Speaker))
	}
	for i, l := range lines {
		if n := speakerNumber(l.Speaker); highest > 0 && n > highest && names[l.Speaker] == "" {
			lines[i].Speaker = "s" + strconv.Itoa(n+s.remote)
		}
	}
}

// mute silences what is only the call in the microphone's audio.
func (s *sharedMic) mute(pcm []byte) {
	for _, sp := range s.muted {
		clear(pcm[min(sp.Start*2, len(pcm)):min(sp.End*2, len(pcm))])
	}
}

// covered is how many samples of sp the speech, in order, covers.
func covered(sp vad.Segment, speech []vad.Segment) int {
	n, at := 0, sp.Start
	for _, o := range speech {
		if from, to := max(at, o.Start), min(sp.End, o.End); from < to {
			n += to - from
			at = to
		}
	}
	return n
}
