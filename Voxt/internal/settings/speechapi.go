package settings

// SpeechAPI: Voxt's speech recognition for other apps on this Mac
// (docs/speech-api.md). Its key is in the Keychain. The zero value is off,
// so older documents need no migration.
type SpeechAPI struct {
	On bool `json:"on,omitempty"`
	// Port is the port on 127.0.0.1; 0, or one out of range, is
	// DefaultSpeechAPIPort.
	Port int `json:"port,omitempty"`
}

// The ports the API may have: not those below 1024, which need root.
const (
	DefaultSpeechAPIPort = 18650
	MinSpeechAPIPort     = 1024
	MaxSpeechAPIPort     = 65535
)

// PortOrDefault is the port the API listens on.
func (s SpeechAPI) PortOrDefault() int {
	if s.Port < MinSpeechAPIPort || s.Port > MaxSpeechAPIPort {
		return DefaultSpeechAPIPort
	}
	return s.Port
}
