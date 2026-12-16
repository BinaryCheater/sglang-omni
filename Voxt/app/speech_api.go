package main

// Settings → Privacy's Speech API section.

import (
	"github.com/egoist/mygo/ui"
	"github.com/sgl-project/sglang-omni/Voxt/internal/i18n"
	"github.com/sgl-project/sglang-omni/Voxt/internal/icons"
)

type speechAPILocalUI struct {
	on   bool
	port float64
}

func speechAPISection(c *ui.Context, state *speechAPIViewState, actions speechAPIActions, local *speechAPILocalUI) {
	sectionTitle(c, i18n.T("Speech API"))
	settingRow(c, "speech-api", i18n.T("Let other apps use Voxt's speech recognition"), i18n.T("Apps on this Mac that have the key can send Voxt audio and get its text. They use the speech models on this Mac, and they wait while you dictate or have a meeting. Voxt keeps neither their audio nor their text."), func() {
		if ui.Switch(c.Key("speech-api"), &local.on).Label(i18n.T("Turn on the speech API")).Changed() {
			actions.setSpeechAPI(local.on)
		}
	})
	if !state.On {
		return
	}
	settingRow(c, "speech-api-port", i18n.T("Port"), i18n.T("Only apps on this Mac can connect to it. If another app uses the port, choose another one."), func() {
		if numberInput(c.Key("speech-api-port"), &local.port, 1024, 65535, 1, numOpts{Label: i18n.T("Port of the speech API")}) {
			actions.setSpeechAPIPort(local.port)
		}
	})
	if state.Problem != "" {
		statusMark(c, icons.DangerTriangle, tok(c.Theme()).Warning, state.Problem)
	}
	if state.Address == "" {
		return
	}
	settingRowNote(c, "speech-api-address", i18n.T("Address"), state.Address, func() {
		if ui.Button(c.Key("speech-api-copy-address"), i18n.T("Copy")).Label(i18n.T("Copy the address")).Clicked() {
			actions.copySpeechAPIAddress()
		}
		if ghostButton(c.Key("speech-api-docs"), i18n.T("How to use it")).Label(i18n.T("How to use the speech API")).Clicked() {
			actions.openSpeechAPIDocs()
		}
	})
	settingRowNoteTip(c, "speech-api-key", i18n.T("Key"), i18n.T("Give it only to apps you trust. New key disconnects every app that uses the old one."), state.Key, func() {
		if ui.Button(c.Key("speech-api-copy-key"), i18n.T("Copy")).Label(i18n.T("Copy the key")).Clicked() {
			actions.copySpeechAPIKey()
		}
		if ghostButton(c.Key("speech-api-new-key"), i18n.T("New key")).Clicked() {
			actions.renewSpeechAPIKey()
		}
	})
}
