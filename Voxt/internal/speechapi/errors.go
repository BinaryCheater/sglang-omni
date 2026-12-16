package speechapi

import (
	"context"
	"encoding/json"
	"errors"
	"net/http"

	"github.com/sgl-project/sglang-omni/Voxt/internal/asr"
)

// The types of OpenAI's error objects.
const (
	kindRequest = "invalid_request_error"
	kindServer  = "server_error"
)

// apiError is an error as a client gets it.
type apiError struct {
	status                     int
	kind, code, param, message string
}

func (e *apiError) Error() string { return e.message }

// object is OpenAI's error object.
func (e *apiError) object() map[string]any {
	var param any
	if e.param != "" {
		param = e.param
	}
	return map[string]any{"message": e.message, "type": e.kind, "code": e.code, "param": param}
}

func badRequest(code, param, message string) *apiError {
	return &apiError{status: http.StatusBadRequest, kind: kindRequest, code: code, param: param, message: message}
}

// toAPIError is err as a client gets it. The speech model's own detail
// stays in Voxt's log: it may name folders.
func toAPIError(err error) *apiError {
	var e *apiError
	if errors.As(err, &e) {
		return e
	}
	if errors.Is(err, asr.ErrBusy) {
		return &apiError{status: http.StatusServiceUnavailable, kind: kindServer, code: "busy", message: "Voxt is recording or recognising for the user. Try again later."}
	}
	if asr.KindOf(err) == asr.KindAudio {
		return badRequest("invalid_audio", "file", "The speech model does not take this audio.")
	}
	return &apiError{status: http.StatusInternalServerError, kind: kindServer, code: "recognition_failed", message: "Speech recognition failed. Voxt's log says why."}
}

// cause is err, or why ctx ended when that is the user's own use of the
// models.
func cause(ctx context.Context, err error) error {
	if err != nil && errors.Is(context.Cause(ctx), asr.ErrBusy) {
		return asr.ErrBusy
	}
	return err
}

func writeJSON(w http.ResponseWriter, status int, v any) {
	w.Header().Set("Content-Type", "application/json; charset=utf-8")
	w.WriteHeader(status)
	enc := json.NewEncoder(w)
	enc.SetEscapeHTML(false)
	_ = enc.Encode(v) // the client left: nobody to tell
}

func writeError(w http.ResponseWriter, err error) {
	e := toAPIError(err)
	if e.status == http.StatusServiceUnavailable || e.status == http.StatusTooManyRequests {
		w.Header().Set("Retry-After", "5")
	}
	writeJSON(w, e.status, map[string]any{"error": e.object()})
}
