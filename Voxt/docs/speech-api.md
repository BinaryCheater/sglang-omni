# Speech API: Voxt's speech recognition for other apps

Other apps on this Mac can send Voxt audio and get text back, through the two endpoints most speech clients already know from OpenAI: a file upload, and a WebSocket that returns text while the audio still arrives. Voxt keeps managing the models: it loads one when it is needed, keeps one in memory at a time, and unloads it when nobody has used it for a while.

It is off by default.

## Turn it on

Settings → Privacy → Speech API → **Let other apps use Voxt's speech recognition**. Copy the address and the key from there. Voxt must be running. If another app uses the port (18650 by default), the section says so: choose another one.

The examples below take both from the environment:

```sh
export VOXT_API=http://127.0.0.1:18650/v1
export VOXT_API_KEY=voxt-…
```

In an app that has a field for an OpenAI-compatible speech service, enter the address as the base URL, the key as the API key, and any of the model names below.

## Models

```sh
curl -s "$VOXT_API/models" -H "Authorization: Bearer $VOXT_API_KEY"
```

`model` is an id from that list, such as `asr.accurate`. Leave it out, or send `default` or one of OpenAI's names (`whisper-1`, `gpt-4o-transcribe`, `gpt-4o-mini-transcribe`, `gpt-realtime-whisper`), for the model Transcribe uses. Another unknown name is an error.

## Transcribe a file

```sh
curl -s "$VOXT_API/audio/transcriptions" -H "Authorization: Bearer $VOXT_API_KEY" -F file=@meeting.m4a
# {"text":"…"}
```

| Field | |
|---|---|
| `file` | WAV, MP3, M4A, FLAC, AIFF, CAF and what else macOS reads. Not WebM or Ogg: convert those first |
| `model` | See above |
| `language` | A code such as `zh` or `en`. Without it, dictation's main language |
| `prompt` | What the speech is about, in place of Settings' speech context |
| `response_format` | `json` (default), `text`, `verbose_json`, `srt`, `vtt` |
| `stream` | `true` sends the text as it is recognised, as server-sent events (`json` and `text` only) |

`srt`, `vtt`, `verbose_json` and `stream=true` recognise the recording one utterance at a time (at most about 7 seconds), `json` and `text` as a whole, which gives the model more context.

```sh
curl -sN "$VOXT_API/audio/transcriptions" -H "Authorization: Bearer $VOXT_API_KEY" -F file=@meeting.m4a -F stream=true
# data: {"delta":"…","type":"transcript.text.delta"}
# data: {"text":"…","type":"transcript.text.done"}
```

With Python's `openai` package:

```python
import os
from openai import OpenAI

client = OpenAI(base_url=os.environ["VOXT_API"], api_key=os.environ["VOXT_API_KEY"])
with open("meeting.m4a", "rb") as f:
    print(client.audio.transcriptions.create(model="default", file=f).text)

with open("meeting.m4a", "rb") as f:
    for event in client.audio.transcriptions.create(model="default", file=f, stream=True):
        if event.type == "transcript.text.delta":
            print(event.delta, end="", flush=True)
```

## Transcribe while the audio comes

Connect a WebSocket to `/v1/realtime?intent=transcription` with the same `Authorization` header. Messages are JSON. The client sends:

| Message | |
|---|---|
| `session.update` | The settings, before the audio: see the example. The answer is `session.updated`, once the model is loaded |
| `input_audio_buffer.append` | `audio`: base64 of 16-bit little-endian mono PCM. The rate is **24000 Hz** unless `audio.input.format.rate` says another |
| `input_audio_buffer.commit` | Ends the utterance. Needed with `turn_detection: null`; by default Voxt ends one after 500 ms of silence |
| `input_audio_buffer.clear` | Drops the utterance |
| `transcription.done` | No more audio: Voxt sends the last texts, then `transcription.completed`, and closes |

Voxt sends:

| Event | |
|---|---|
| `transcription.segment` | The utterance's whole text so far (`text`), replacing the one before with the same `segment_id`; `is_final` on the last |
| `conversation.item.input_audio_transcription.delta` | Text to add (`delta`). It only grows: it holds back words that may still change |
| `conversation.item.input_audio_transcription.completed` | The utterance's final text (`transcript`). Use it in place of the deltas: the final recognition can correct them |
| `conversation.item.input_audio_transcription.failed` | The utterance failed (`error`) |
| `input_audio_buffer.speech_started`, `speech_stopped`, `committed`, `cleared` | Where the utterances are |
| `transcription.completed` | The session's whole text (`text`), after `transcription.done` |
| `error` | `error.code` and `error.message`. After `busy`, `idle_timeout` and `recognition_failed` the session closes |

Show `transcription.segment` to replace text in place, or the deltas to append it. Send audio about as fast as it is spoken: partial texts stop when more than 30 seconds wait. For a finished recording, use the upload.

```python
import asyncio, base64, json, os, wave
import websockets  # pip install websockets

async def main(path):
    url = os.environ["VOXT_API"].replace("http", "ws", 1) + "/realtime?intent=transcription"
    headers = {"Authorization": "Bearer " + os.environ["VOXT_API_KEY"]}
    async with websockets.connect(url, additional_headers=headers) as ws:
        with wave.open(path, "rb") as f:  # 16-bit mono WAV
            rate, pcm = f.getframerate(), f.readframes(f.getnframes())
        await ws.send(json.dumps({"type": "session.update", "session": {"type": "transcription", "audio": {"input": {
            "format": {"type": "audio/pcm", "rate": rate},
            "transcription": {"model": "default", "language": "zh"}}}}}))

        async def speak():
            step = rate // 10 * 2  # 100 ms
            for i in range(0, len(pcm), step):
                await ws.send(json.dumps({"type": "input_audio_buffer.append", "audio": base64.b64encode(pcm[i:i + step]).decode()}))
                await asyncio.sleep(0.1)
            await ws.send(json.dumps({"type": "transcription.done"}))

        speaking = asyncio.create_task(speak())
        async for message in ws:
            event = json.loads(message)
            if event["type"] in ("transcription.segment", "transcription.completed"):
                print(event["type"], event["text"])
            elif event["type"] == "error":
                print(event["error"])
        await speaking

asyncio.run(main("speech.wav"))
```

The earlier OpenAI shape (`transcription_session.update` with `input_audio_format`, `input_audio_transcription` and `turn_detection`) and the fields of sglang-omni's own servers (`language`, `prompt` and `turn_detection` of the session itself) work too.

## Errors

Errors have OpenAI's shape: `{"error": {"message", "type", "code", "param"}}`.

| Status | `code` | |
|---|---|---|
| 401 | `invalid_api_key` | The key is missing, wrong or replaced |
| 403 | `origin_refused`, `host_refused` | A web page, or an address other than 127.0.0.1 or localhost |
| 404 | `model_not_found` | |
| 429 | `too_many_requests` | Four requests run already |
| 503 | `busy` | You are dictating or in a meeting, or another app uses another model. Try again after `Retry-After` seconds |
| 503 | `no_model` | No speech model is installed |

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

## Development

`internal/speechapi` is tested with a fake engine, the app's wiring (`TestSpeechAPI…`) over the fake Omni runtime. `TestSpeechAPIReal` runs the same wiring on the real models, by hand, on a Mac that has them and a runtime. It needs no helper, window or key, and keeps its data in a temporary folder:

```sh
VOXTNEW_SPEECH_API=1 VOXTNEW_OMNI_RUNTIME=/Applications/Voxt.app/Contents/Resources/omni \
  go test -count=1 -run '^TestSpeechAPIReal$' -v ./app
```

`VOXTNEW_SPEECH_API_SERVE=5m` then keeps the server for that long and prints its address and key, for curl and other clients.
