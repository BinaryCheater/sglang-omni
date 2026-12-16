package main

// The speech API for other apps on this Mac (internal/speechapi,
// docs/speech-api.md): its server follows the setting, its key is in the
// Keychain, and the user's dictations and meetings go before its requests
// (syncSpeechPriority).

import (
	"context"
	"crypto/rand"
	"errors"
	"log"
	"net"
	"time"

	"github.com/egoist/mygo"
	"github.com/sgl-project/sglang-omni/Voxt/internal/i18n"
	"github.com/sgl-project/sglang-omni/Voxt/internal/settings"
	"github.com/sgl-project/sglang-omni/Voxt/internal/speechapi"
)

const (
	speechAPIAccount  = "api.speech" // the key's Keychain account
	speechAPIDocsLink = "https://github.com/BinaryCheater/sglang-omni/blob/personal/Voxt/docs/speech-api.md"
	// speechAPIPortWait is how long a typed port rests before it counts:
	// each digit would restart the server.
	speechAPIPortWait = time.Second
)

// speechAPIState is the server's; main thread only.
type speechAPIState struct {
	speechAPI struct {
		stop context.CancelFunc // nil: off
		done chan struct{}      // closed once the last server ended
		run  int                // numbers the servers: an older one's news is dropped
		port int
		key  string
		// listening: the port is open; err is why not (nil while it
		// starts).
		listening bool
		err       error
		portEdit  int // numbers the typed ports
	}
	speechAPIUI speechAPILocalUI
	// userSpeech ends the user's use of the speech recognition, which a
	// dictation or a meeting has from its start; nil without one.
	userSpeech func()
}

// syncSpeechPriority marks the speech recognition as the user's while
// they dictate or have a meeting, also while nothing is recognised yet.
func (a *app) syncSpeechPriority() {
	using := a.sess.State.Live() || a.meetSnap.State.Active()
	switch {
	case using && a.userSpeech == nil:
		a.userSpeech = a.speechPriority.StartUser()
	case !using && a.userSpeech != nil:
		a.userSpeech()
		a.userSpeech = nil
	}
}

// syncSpeechAPI starts, moves or stops the server as the settings say.
func (a *app) syncSpeechAPI() {
	want := a.prefs.SpeechAPI
	if api := &a.speechAPI; want.On != (api.stop != nil) || want.On && want.PortOrDefault() != api.port {
		a.restartSpeechAPI(false)
	}
}

// restartSpeechAPI ends the server and, with the setting on, starts
// another, with a new key when newKey says so or there is none.
func (a *app) restartSpeechAPI(newKey bool) {
	api := &a.speechAPI
	if api.stop != nil {
		api.stop()
	}
	api.run++
	api.stop, api.listening, api.err, api.key = nil, false, nil, ""
	if !a.prefs.SpeechAPI.On {
		return
	}
	ctx, cancel := context.WithCancel(context.Background())
	run, port, previous, done := api.run, a.prefs.SpeechAPI.PortOrDefault(), api.done, make(chan struct{})
	api.stop, api.done, api.port = cancel, done, port
	cfg := speechapi.Config{
		Engine: &speechEngine{local: a.local, settings: a.settings, terms: a.lib.store.Dictionary(), priority: &a.speechPriority},
		Decode: openUploadedAudio, Log: a.omniLog,
	}
	keys := a.keys
	a.async(func() {
		if previous != nil {
			<-previous // it had the port
		}
		var ln net.Listener
		var err error
		if cfg.Key, err = speechAPIKey(keys, newKey); err == nil && ctx.Err() == nil {
			ln, err = speechapi.Listen(port)
		}
		if ln != nil {
			go func() {
				defer close(done)
				if err := speechapi.New(cfg).Serve(ctx, ln); err != nil {
					log.Printf("speech API: %v", err)
				}
			}()
		} else {
			close(done)
		}
		if err != nil {
			log.Printf("speech API: %v", err)
		}
		a.post(func() {
			if api.run == run {
				api.key, api.listening, api.err = cfg.Key, ln != nil, err
			}
		})
	})
}

var errSpeechAPIKey = errors.New("the key is not in the Keychain")

// speechAPIKey is the saved key, or a new one, saved. It blocks.
func speechAPIKey(keys keyring, fresh bool) (string, error) {
	if !fresh {
		key, err := keys.Get(speechAPIAccount)
		if err != nil {
			return "", errors.Join(errSpeechAPIKey, err)
		}
		if key != "" {
			return key, nil
		}
	}
	key := "voxt-" + rand.Text() + rand.Text()
	if err := keys.Set(speechAPIAccount, "Voxt speech API key", key); err != nil {
		return "", errors.Join(errSpeechAPIKey, err)
	}
	return key, nil
}

// closeSpeechAPI ends the server, its requests with it (quit).
func (a *app) closeSpeechAPI() {
	api := &a.speechAPI
	if api.stop == nil {
		return
	}
	api.stop()
	api.run++
	api.stop = nil
	select {
	case <-api.done:
	case <-time.After(2 * time.Second):
	}
}

func (a *app) speechAPIModel() speechAPIViewState {
	api := &a.speechAPI
	return buildSpeechAPIViewState(i18n.CurrentTranslator(), speechAPIStateInput{
		Settings: a.prefs.SpeechAPI, Listening: api.listening, Key: api.key, Err: api.err,
	})
}

func (a *app) setSpeechAPI(on bool) {
	a.speechAPIUI.on = on
	a.updateSettings(func(s *settings.Settings) { s.SpeechAPI.On = on })
}

func (a *app) setSpeechAPIPort(port float64) {
	api := &a.speechAPI
	api.portEdit++
	edit := api.portEdit
	a.later(speechAPIPortWait, func() {
		if api.portEdit == edit {
			a.updateSettings(func(s *settings.Settings) { s.SpeechAPI.Port = int(port) })
		}
	})
}

func (a *app) copySpeechAPIAddress() { a.copyHistoryText(a.speechAPIModel().Address) }

func (a *app) copySpeechAPIKey() { a.copyHistoryText(a.speechAPI.key) }

func (a *app) renewSpeechAPIKey() { a.restartSpeechAPI(true) }

func (a *app) openSpeechAPIDocs() { go mygo.Shell.OpenExternal(speechAPIDocsLink) }
