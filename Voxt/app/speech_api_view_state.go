package main

import (
	"errors"
	"net"
	"strconv"
	"syscall"

	"github.com/sgl-project/sglang-omni/Voxt/internal/i18n"
	"github.com/sgl-project/sglang-omni/Voxt/internal/secrets"
	"github.com/sgl-project/sglang-omni/Voxt/internal/settings"
)

// speechAPIViewState is Settings → Privacy's Speech API section.
type speechAPIViewState struct {
	On   bool `json:"on"`
	Port int  `json:"port"`
	// Address and Key (masked) are there while the server listens;
	// Problem says why it does not.
	Address string `json:"address"`
	Key     string `json:"key"`
	Problem string `json:"problem"`
}

type speechAPIStateInput struct {
	Settings  settings.SpeechAPI
	Listening bool
	Key       string
	Err       error // why it does not listen
}

func buildSpeechAPIViewState(translator *i18n.Translator, input speechAPIStateInput) speechAPIViewState {
	port := input.Settings.PortOrDefault()
	state := speechAPIViewState{On: input.Settings.On, Port: port}
	if !input.Settings.On {
		return state
	}
	if input.Listening {
		state.Address = "http://" + net.JoinHostPort("127.0.0.1", strconv.Itoa(port)) + "/v1"
		state.Key = secrets.Mask(input.Key)
	}
	switch {
	case input.Err == nil:
	case errors.Is(input.Err, errSpeechAPIKey):
		state.Problem = translator.T("Could not keep the key in the Keychain.")
	case errors.Is(input.Err, syscall.EADDRINUSE):
		state.Problem = translator.T("Another app uses port %s. Choose another one.", strconv.Itoa(port))
	default:
		state.Problem = translator.T("Could not open port %s: %v", strconv.Itoa(port), input.Err)
	}
	return state
}
