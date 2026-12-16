# Speech API: Voxt's speech recognition for other apps

Other apps on this Mac can send Voxt audio and get text back, through the two endpoints most speech clients already know from OpenAI: a file upload, and a WebSocket that returns text while the audio still arrives. Voxt keeps managing the models: it loads one when it is needed, keeps one in memory at a time, and unloads it when nobody has used it for a while.

It is off by default.

## Design

### Endpoints

| Endpoint | What it does |
|---|---|
| `GET /v1/models` | The speech models installed on this Mac, the one Transcribe uses first |
| `POST /v1/audio/transcriptions` | One recording as a multipart upload; `json`, `text`, `verbose_json`, `srt`, `vtt`, or server-sent events with `stream=true` |
| `GET /v1/realtime?intent=transcription` | A WebSocket: audio in, partial and final text out |

The server is `internal/speechapi`. It knows the runtime only through its `Engine` interface, which the app implements with the same `local.Services` that dictation opens its models with, so the model library, the holds and the idle unload are the same ones. A model server's own port is never given out.

Audio goes through dictation's sound processing (Settings → Audio → Optimize sound), the recognition gets the main language, the speech context and the dictionary's terms, and Chinese comes out in the script dictation writes. The language model's clean-up does not run: the API returns what was said.

Only models that run on this Mac are offered. When Transcribe uses a remote speech service or System dictation, the API uses the first installed local model instead, so an API client never spends the user's quota or sends audio off the Mac.

### Who goes first

The user's own dictation and meetings always do. `asr.Priority` is the one place that decides it:

- **Voxt is recording or recognising** (a dictation until its text is delivered; a meeting from its start to the end of its final pass, pauses included; Retry; `Voxt transcribe`): a new API request gets HTTP 503 with the code `busy` and a `Retry-After`. It does not matter which model it asks for: the same model shares the GPU, and another one would push the user's model out of memory.
- **Voxt starts while an API request runs**: the request is cancelled at once. An upload answers 503 `busy`; a WebSocket gets an `error` event with the code `busy` and closes with status 1013 (try again later). The client sends the audio again later; Voxt does not queue it.
- **Two API clients want different models**: the second gets `busy` until the first ends. With the same model they run side by side.

The runtime enforces this (`omni.Runtime.acquire`), under the sessions and meetings, so a use that the app's state has not caught up with yet still counts. One cost stays: after an API client used another model than dictation's, that model is the one in memory, and the next dictation loads its own again. Clients that leave `model` out avoid it.

### Idle unload

A request or a session holds its model. The idle time (Settings → Speech models) starts when the last one ends. A WebSocket that sends nothing for 5 minutes is closed, so a forgotten connection does not keep a model in memory.

### Security

- It listens on 127.0.0.1 only. There is no setting for another interface.
- Every request needs `Authorization: Bearer <key>`. Voxt makes the key (256 random bits) when the API is first turned on and keeps it in the login Keychain (account `api.speech`). As with Voxt's other keys, a program that runs under the user's account can read it there. A new key disconnects every client.
- A web page cannot use it: a request with an `Origin` header is refused, so is one whose `Host` is not this Mac's loopback name with the right port (DNS rebinding), and there are no CORS headers.
- Nothing of a request is kept: no history entry, no recording, no audio or text in the logs. The log has the model, the length of the audio and the error. An upload is decoded from a temporary file that is deleted before recognition starts.

### Limits

| | |
|---|---|
| Upload | 100 MB, at most 2 hours of audio |
| Requests and sessions at the same time | 4 (then HTTP 429) |
| WebSocket message | 8 MB |
| WebSocket without a message | closed after 5 minutes |
| One utterance without a commit | committed after 10 minutes |
