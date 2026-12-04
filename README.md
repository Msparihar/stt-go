# STT-Go

**Push-to-talk dictation for Windows and macOS.** Hold a key, speak, and release to type the result into your editor, chat, or browser.

[![Go 1.25.7](https://img.shields.io/badge/Go-1.25.7-00ADD8?logo=go&logoColor=white)](go.mod)
[![Windows and macOS](https://img.shields.io/badge/Platform-Windows%20%7C%20macOS-2978D2)](#quickstart)
[![MIT License](https://img.shields.io/badge/License-MIT-44A06F)](LICENSE)
[![Cloud and local backends](https://img.shields.io/badge/Backends-Cloud%20%7C%20Local-7658B3)](#backends)
[![CI](https://github.com/Msparihar/stt-go/actions/workflows/ci.yml/badge.svg)](https://github.com/Msparihar/stt-go/actions/workflows/ci.yml)

![stt-go Dictation Demo](assets/demo.gif)

[Watch full HD demo video (MP4)](assets/demo.mp4) · 720p Windows workflow simulation

STT-Go runs in the system tray. You can change the microphone and transcription backend while it runs. Use your own API key for cloud transcription, or use a local model through the Python sidecar.

## Quickstart

### Windows

1. Download the Windows x64 ZIP from [GitHub Releases](https://github.com/Msparihar/stt-go/releases).
2. Extract the ZIP to a folder you can write to.
3. Set `DEEPGRAM_API_KEY` in PowerShell before launching the default backend.

   ```powershell
   $env:DEEPGRAM_API_KEY = "your-key"
   .\stt-go.exe
   ```

4. Focus a text field, hold **Right Alt**, and speak.
5. Release **Right Alt** to insert the transcript.

Open **STT-Go → Backend** in the system tray to select another engine. Add its API key first if it uses a cloud service.

To build from source, install Go 1.25.7 or newer and run these commands in PowerShell.

```powershell
git clone https://github.com/Msparihar/stt-go.git
cd stt-go
go build -o stt-go.exe .
.\stt-go.exe --setup
.\stt-go.exe
```

The console build supports the interactive setup wizard. Use `go build -ldflags "-H windowsgui" -o stt-go.exe .` for a tray build without a console window.

### macOS (Apple Silicon)

Install Go 1.25.7 or newer and the Xcode command line tools.

```bash
git clone https://github.com/Msparihar/stt-go.git
cd stt-go
go build -o stt-go .
./stt-go --setup
./stt-go
```

Grant your terminal **Input Monitoring** and **Accessibility** in **System Settings → Privacy & Security**. Grant microphone access when macOS asks. Hold **Control** to dictate, or tap it to start and tap again to stop.

## How it works

1. The [Windows input layer](win32.go) polls `GetAsyncKeyState` for Right Alt and saves the foreground window when you press it.
2. The [recorder](recorder.go) captures 16 kHz mono PCM with WinMM. The [Direct2D overlay](overlay.go) shows the input waveform while you speak.
3. The [dictation service](hotkey.go) sends chunks to WebSocket backends during capture. Batch backends receive buffered audio after release.
4. The service applies replacement rules. On Windows, it restores the target window when needed and injects Unicode keystrokes with `SendInput`.

The [race path](race.go) gives a clean Deepgram or ElevenLabs streaming result priority for two seconds while configured REST candidates run in parallel. If the race finds no usable text, STT-Go saves the audio in `failed-audio/`.

On macOS, STT-Go uses miniaudio for capture and Quartz keyboard events for text insertion.

## Backends

Set `default_backend` to one of these values or choose an engine from the tray.

| Backend | Configuration value | Audio and text | Requirement |
| --- | --- | --- | --- |
| Deepgram Nova-3 | `deepgram` | Streams audio while held. Inserts text after release. | `DEEPGRAM_API_KEY` |
| ElevenLabs Scribe | `elevenlabs`, `elevenlabs_batch` | Streams audio while held or sends it after release in batch mode. | `ELEVENLABS_API_KEY` |
| OpenAI transcription | `api`, `whisper_stream`, `whisper_realtime`, `whisper_live` | REST, SSE, and WebSocket modes. The live mode streams audio while held and inserts text on release. | `OPENAI_API_KEY` |
| Groq Whisper | `groq` | Sends buffered audio after release. | `GROQ_API_KEY` |
| Local Whisper | `whisper_local` | Transcribes on the device after release. | Python sidecar and Apple Silicon or NVIDIA CUDA |
| Local Granite 4.1 | `granite_local` | Transcribes on the device after release. | Python sidecar and Apple Silicon |

For offline dictation, use a local backend with cloud keys unset. With cloud keys configured, retries and background comparisons can send audio to additional providers. The app saves accepted recordings to `debug-audio/` and removes debug files older than seven days.

### Local Whisper

Run these commands from the source checkout. Use PowerShell on Windows with an NVIDIA CUDA setup.

```powershell
cd sidecar
py -3 -m venv .venv
.\.venv\Scripts\python.exe -m pip install -r requirements.txt
```

On Apple Silicon, use these commands.

```bash
cd sidecar
python3 -m venv .venv
.venv/bin/python -m pip install -r requirements.txt
```

Run the binary from the source checkout. Select **Whisper Local (GPU)** in the tray to start the sidecar. The first run downloads the model.

## Configuration

On first run, STT-Go creates `config.json` beside the Windows executable or in `~/Library/Application Support/STT-Go/` on macOS. See [the example configuration](config.example.json).

| Field | Purpose |
| --- | --- |
| `default_backend`, `language` | Select the startup engine and language. Defaults are `deepgram` and `en`. |
| `mic_device` | Choose a microphone by name. An empty value uses the system default. |
| `hotkey`, `tap_toggle` | Configure the macOS modifier and tap-to-toggle behavior. Windows uses Right Alt. |
| `keyterms`, `granite_keyterms` | Provide vocabulary hints. Use a short list for Granite. |
| `replacements` | Map common mishearings to the text you want inserted. |
| `streaming_mode`, `realtime_model` | Set up OpenAI realtime text insertion while you speak. |
| `groq_model` | Choose the Groq model. The default is `whisper-large-v3`. |
| `local_whisper_url`, `local_whisper_python`, `local_whisper_script` | Override the local sidecar endpoint, Python executable, and script. |
| `api_keys` | Store credentials under `deepgram`, `elevenlabs`, `openai`, or `groq`. |

Key lookup starts in `config.json`, then checks the environment and `~/.env.local`. Use `--backend <name>` or `--language <code>` to override a setting for one run. Use `--no-tray` to run without the tray icon.

If dictation fails, open `stt-go.log` next to the configuration file. Look for `[KEY]` for hotkey activity, `[STT]` for transcription, and `[TYPE]` for text insertion.

## Contributing and license

See [CONTRIBUTING.md](CONTRIBUTING.md) for development, [CODE_OF_CONDUCT.md](CODE_OF_CONDUCT.md) for community guidelines, and [SECURITY.md](SECURITY.md) for security reports. STT-Go uses the [MIT license](LICENSE).
