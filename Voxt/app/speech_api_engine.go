package main

// The speech recognition the speech API (internal/speechapi) gets: the
// on-device models through local.Services, with dictation's settings.

import (
	"context"
	"fmt"
	"slices"
	"strings"

	"github.com/sgl-project/sglang-omni/Voxt/internal/asr"
	"github.com/sgl-project/sglang-omni/Voxt/internal/i18n"
	"github.com/sgl-project/sglang-omni/Voxt/internal/local"
	"github.com/sgl-project/sglang-omni/Voxt/internal/macx"
	"github.com/sgl-project/sglang-omni/Voxt/internal/models"
	"github.com/sgl-project/sglang-omni/Voxt/internal/session"
	"github.com/sgl-project/sglang-omni/Voxt/internal/settings"
	"github.com/sgl-project/sglang-omni/Voxt/internal/speechapi"
	"github.com/sgl-project/sglang-omni/Voxt/internal/store"
)

// speechEngine is the speechapi.Engine of the app. Goroutine-safe.
type speechEngine struct {
	local    local.Services
	settings settings.Service
	terms    store.Dictionary
	priority *asr.Priority
}

// Models lists the models of the Omni runtime: a remote service would
// send another app's audio off the Mac, and System dictation has no
// priority to give way by. The first is Transcribe's when it is one.
func (e *speechEngine) Models() []speechapi.Model {
	s := e.settings.Get()
	installed := slices.DeleteFunc(slices.Clone(e.local.Installed(local.ASR)), func(m local.Model) bool {
		c, ok := models.Lookup(m.ID)
		return !ok || c.Runtime != models.Omni
	})
	want := strings.TrimSpace(s.Features.Transcribe.ASR)
	if want == "" {
		if m, ok := local.Choose(automaticSpeech(s, installed), ""); ok {
			want = m.ID
		}
	}
	var out []speechapi.Model
	for _, m := range installed {
		if m.ID == want {
			out = slices.Insert(out, 0, speechapi.Model{ID: m.ID, Name: m.Name})
		} else {
			out = append(out, speechapi.Model{ID: m.ID, Name: m.Name})
		}
	}
	return out
}

func (e *speechEngine) Busy() bool { return e.priority.Taken() }

func (e *speechEngine) Open(ctx context.Context, id string) (*speechapi.Speech, error) {
	p, m, err := e.local.ASR(ctx, id)
	if err != nil {
		return nil, err
	}
	rec, ok := p.(speechapi.Recognizer)
	if !ok || m.ID != id {
		return nil, fmt.Errorf("%w: %s", local.ErrNotInstalled, id)
	}
	holder, ok := p.(interface {
		Hold(context.Context) (func(), error)
	})
	if !ok {
		return nil, fmt.Errorf("speech API: %s cannot be held", id)
	}
	s := e.settings.Get()
	var hints []string
	if s.Dictionary.Enabled {
		// A dictionary that does not read leaves the audio without terms.
		if terms, err := e.terms.List(ctx, ""); err == nil {
			hints = session.SpeechHints(s, terms)
		}
	}
	release, err := holder.Hold(ctx)
	if err != nil {
		return nil, err
	}
	locale := i18n.Locale()
	lang, prompt := session.SpeechLang(s, locale), strings.TrimSpace(s.Dictionary.SpeechContext)
	sp := &speechapi.Speech{
		ASR: rec, Release: release, Script: session.SpeechScript(s, locale, readingLanguages()),
		File:   asr.FileRequest{Lang: lang, Hints: hints, Prompt: prompt, KeepSilence: s.Audio.VAD.Off},
		Stream: asr.StreamRequest{Lang: lang, Hints: hints, Prompt: prompt, KeepSilence: s.Audio.VAD.Off, LiveResult: s.Audio.LiveResult, PieceTuning: session.PieceTuning(s.Tuning.ASR)},
	}
	if sound, on := session.SoundParams(s.Audio); on {
		sp.Sound = &sound
	}
	sp.VAD, sp.SkipSilence = session.VADParams(s.Audio)
	if v, ok := p.(local.VoiceActivity); ok {
		sp.Speech = v.VAD()
	}
	return sp, nil
}

// openUploadedAudio is speechapi.Config.Decode.
func openUploadedAudio(path string) (speechapi.Audio, error) {
	f, err := macx.OpenAudioFile(path)
	if err != nil {
		return nil, err
	}
	return f, nil
}
