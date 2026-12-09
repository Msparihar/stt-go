r"""Local Whisper sidecar for STT-Go.

Two engines, picked automatically:
  - mlx    — Apple Silicon (mlx-whisper, Metal GPU). Default on macOS.
  - faster — faster-whisper on CUDA (Windows/Linux with NVIDIA GPU).
Override with WHISPER_ENGINE=mlx|faster.

The process is lightweight at rest: the model is NOT loaded on startup. It loads
only when STT-Go switches to the whisper_local backend (POST /load, or lazily on
the first /transcribe) and is freed when STT-Go switches away (POST /unload). So
the ~1.5GB of GPU memory is occupied only while the local backend is selected.

On macOS the sidecar can also serve IBM Granite Speech 4.1 (mlx-audio) instead of
Whisper: send ?model=granite to /load or the X-Model: granite header to
/transcribe. Only one model is kept loaded at a time.

Parakeet (?model=parakeet or X-Model: parakeet) runs through the installed Hex app:
the sidecar starts `hex service` and forwards the audio to it. Hex keeps the model
file; nothing extra is downloaded while it is already installed.

POST /load            load the model (idempotent); ?model=granite or ?model=parakeet
POST /unload          free whichever model is loaded (idempotent)
POST /transcribe      WAV body, headers X-Language / X-Prompt / X-Model / X-Keywords; auto-loads if idle
GET  /health          { loaded: bool, model, compute }

Run:  <venv python> sidecar/server.py
Env:  WHISPER_MODEL (default large-v3-turbo), WHISPER_COMPUTE (float16),
      WHISPER_PORT (5111), WHISPER_MODEL_DIR (default: sidecar/models/),
      WHISPER_ENGINE (mlx|faster, default auto),
      GRANITE_MODEL (default ~/models/granite-speech-4.1-2b-mlx-6bit)
"""
import io
import os
import sys
import gc
import json
import subprocess
import time
import threading
import urllib.request
from http.server import BaseHTTPRequestHandler, ThreadingHTTPServer

# Model cache: standard HF cache on macOS (shared with other tools);
# next to this script on Windows so the exe dir stays clean.
_here = os.path.dirname(os.path.abspath(__file__))
if sys.platform == "darwin":
    _default_model_dir = os.path.expanduser("~/.cache/huggingface")
    os.environ.setdefault("HF_HUB_ENABLE_HF_TRANSFER", "1")
else:
    _default_model_dir = os.path.join(_here, "models")
os.environ.setdefault("HF_HOME", os.environ.get("WHISPER_MODEL_DIR", _default_model_dir))

# Engine selection: mlx on Apple Silicon, faster-whisper (CUDA) elsewhere.
ENGINE = os.environ.get("WHISPER_ENGINE", "")
if not ENGINE:
    if sys.platform == "darwin":
        ENGINE = "mlx"
    else:
        ENGINE = "faster"

if ENGINE == "faster":
    # cuBLAS via add_dll_directory; cuDNN sub-DLLs are LoadLibrary'd at runtime and
    # only honor PATH, so prepend both bin dirs there too.
    _site = os.path.join(os.path.dirname(sys.executable), "..", "Lib", "site-packages", "nvidia")
    for _sub in ("cublas", "cudnn"):
        _dir = os.path.abspath(os.path.join(_site, _sub, "bin"))
        if os.path.isdir(_dir):
            os.add_dll_directory(_dir)
            os.environ["PATH"] = _dir + os.pathsep + os.environ.get("PATH", "")
    from faster_whisper import WhisperModel

MODEL_SIZE = os.environ.get("WHISPER_MODEL", "large-v3-turbo")  # proven default; large-v3 still under eval
COMPUTE = os.environ.get("WHISPER_COMPUTE", "float16")
PORT = int(os.environ.get("WHISPER_PORT", "5111"))
MODEL_DIR = os.environ.get("WHISPER_MODEL_DIR", _default_model_dir)

# MLX pulls converted weights from the mlx-community HF repos.
MLX_MODEL = os.environ.get("WHISPER_MLX_MODEL", f"mlx-community/whisper-{MODEL_SIZE}")

# Granite Speech 4.1 via mlx-audio. It ignores X-Prompt and takes an optional
# short X-Keywords list instead. On 50 of Manish's clips, 19 keywords got his
# terms right in 46/47 clips (35/47 without) but cut punctuation from 45 to 14
# clips; he prefers the right words.
GRANITE_MODEL = os.environ.get("GRANITE_MODEL", os.path.expanduser("~/models/granite-speech-4.1-2b-mlx-6bit"))
GRANITE_PROMPT = "transcribe the speech with proper punctuation and capitalization."

HEX_BIN = os.environ.get("HEX_BIN", "/Applications/Hex.app/Contents/MacOS/hex")
HEX_DISCOVERY = os.path.expanduser("~/Library/Application Support/hex/local-api.json")
HEX_MODEL = os.environ.get("HEX_MODEL", "parakeet_unified_en")

# Guarded by _lock; None means "not loaded".
_model = None
_granite = None
_hex_proc = None  # the `hex service` we started; None if not ours
_hex_api = None   # {"port", "token"} of the running Hex service
_lock = threading.Lock()


def _wav_to_float32(wav_bytes):
    """Decode a 16-bit PCM WAV into a mono float32 numpy array for MLX."""
    import wave
    import numpy as np

    with wave.open(io.BytesIO(wav_bytes)) as w:
        frames = w.readframes(w.getnframes())
        audio = np.frombuffer(frames, dtype=np.int16).astype(np.float32) / 32768.0
        if w.getnchannels() > 1:
            audio = audio.reshape(-1, w.getnchannels()).mean(axis=1)
        return audio


def _hex_reachable(api):
    try:
        req = urllib.request.Request(f"http://127.0.0.1:{api['port']}/health",
                                     headers={"Authorization": f"Bearer {api['token']}"})
        with urllib.request.urlopen(req, timeout=2) as r:
            return r.status == 200
    except (OSError, KeyError):
        return False


def _read_hex_api():
    try:
        with open(HEX_DISCOVERY) as f:
            api = json.load(f)
    except (OSError, ValueError):
        return None
    return api if _hex_reachable(api) else None


def ensure_parakeet():
    """Bring up Hex's local service, freeing Whisper and Granite first."""
    global _hex_proc, _hex_api
    if _model is not None or _granite is not None:
        unload()
    with _lock:
        if _hex_api is not None and _hex_reachable(_hex_api):
            return _hex_api
        t0 = time.time()
        # Reuse a Hex that is already running, such as the app itself.
        api = _read_hex_api()
        if api is None:
            print(f"[server] starting {HEX_BIN} service for Parakeet...", flush=True)
            _hex_proc = subprocess.Popen([HEX_BIN, "service"], stdin=subprocess.DEVNULL,
                                         stdout=subprocess.DEVNULL, stderr=subprocess.DEVNULL)
            deadline = time.time() + 15
            while api is None and time.time() < deadline:
                if _hex_proc.poll() is not None:
                    raise RuntimeError(f"hex service exited with code {_hex_proc.returncode}")
                time.sleep(0.1)
                api = _read_hex_api()
            if api is None:
                raise RuntimeError("hex service did not become ready")
        # Prepare loads the model into memory, and downloads it only if it is missing.
        req = urllib.request.Request(f"http://127.0.0.1:{api['port']}/models/{HEX_MODEL}/prepare",
                                     data=b"", method="POST",
                                     headers={"Authorization": f"Bearer {api['token']}"})
        with urllib.request.urlopen(req, timeout=600) as r:
            r.read()
        _hex_api = api
        print(f"[server] Parakeet ready in {time.time() - t0:.1f}s", flush=True)
        return api


def transcribe_parakeet(wav):
    """Run Parakeet on WAV bytes through Hex; returns (text, audio_duration_sec)."""
    import wave

    api = ensure_parakeet()
    with wave.open(io.BytesIO(wav)) as w:
        duration = w.getnframes() / float(w.getframerate())
    req = urllib.request.Request(
        f"http://127.0.0.1:{api['port']}/transcriptions?model={HEX_MODEL}&language=en",
        data=wav, method="POST",
        headers={"Authorization": f"Bearer {api['token']}", "Content-Type": "audio/wav"})
    with urllib.request.urlopen(req, timeout=60) as r:
        return json.loads(r.read()).get("transcript", "").strip(), duration


def ensure_loaded():
    global _model
    if _hex_api is not None:
        unload()
    with _lock:
        if _model is None:
            t0 = time.time()
            if ENGINE == "mlx":
                print(f"[server] loading {MLX_MODEL} via MLX (Metal)...", flush=True)
                import mlx_whisper  # noqa: F401 — model weights fetched on first transcribe
                import numpy as np
                import mlx.core as mx
                # Keep the weights in RAM between dictations. Without this macOS can
                # page them out while idle, and the next dictation pays to bring them back.
                mx.set_wired_limit(mx.metal.device_info()["max_recommended_working_set_size"])
                # Warm up: transcribing silence forces the weight download + compile.
                mlx_whisper.transcribe(np.zeros(16000, dtype=np.float32), path_or_hf_repo=MLX_MODEL)
                _model = "mlx"
            else:
                print(f"[server] loading {MODEL_SIZE} (compute={COMPUTE}) on GPU...", flush=True)
                _model = WhisperModel(MODEL_SIZE, device="cuda", compute_type=COMPUTE,
                                      download_root=MODEL_DIR)
                warm = os.path.join(_here, "test.wav")
                if os.path.isfile(warm):
                    list(_model.transcribe(warm, beam_size=1)[0])
            print(f"[server] model ready in {time.time() - t0:.1f}s", flush=True)
        return _model


def ensure_granite():
    """Load Granite, freeing Whisper first so only one model holds GPU memory."""
    global _granite
    if _model is not None or _hex_api is not None:
        unload()
    with _lock:
        if _granite is None:
            t0 = time.time()
            print(f"[server] loading Granite from {GRANITE_MODEL} via mlx-audio...", flush=True)
            import tempfile
            import wave
            from mlx_audio.stt.utils import load_model
            _granite = load_model(GRANITE_MODEL)
            # Warm up on a second of silence: the first generate compiles the
            # graph (~5s), which would otherwise land on the first dictation.
            with tempfile.NamedTemporaryFile(suffix=".wav") as f:
                with wave.open(f.name, "wb") as w:
                    w.setnchannels(1)
                    w.setsampwidth(2)
                    w.setframerate(16000)
                    w.writeframes(b"\x00\x00" * 16000)
                _granite.generate(f.name, prompt=GRANITE_PROMPT, temperature=0.0)
            print(f"[server] Granite ready in {time.time() - t0:.1f}s", flush=True)
        return _granite


def transcribe_granite(wav, keywords=None):
    """Run Granite on WAV bytes; returns (text, audio_duration_sec)."""
    import tempfile
    import wave

    model = ensure_granite()
    with wave.open(io.BytesIO(wav)) as w:
        duration = w.getnframes() / float(w.getframerate())
    # mlx-audio's generate takes a file path, so hand it a temp WAV.
    with tempfile.NamedTemporaryFile(suffix=".wav") as f:
        f.write(wav)
        f.flush()
        prompt = GRANITE_PROMPT + (" Keywords: " + keywords if keywords else "")
        result = model.generate(f.name, prompt=prompt, temperature=0.0)
    return result.text.strip(), duration


def transcribe_wav(wav, lang, prompt):
    """Run the active engine on WAV bytes; returns (text, audio_duration_sec)."""
    if ENGINE == "mlx":
        import mlx_whisper
        audio = _wav_to_float32(wav)
        # Disabling condition_on_previous_text prevents Whisper from spiraling
        # into repetition loops when residual background audio is present.
        result = mlx_whisper.transcribe(
            audio, path_or_hf_repo=MLX_MODEL, language=lang, initial_prompt=prompt,
            condition_on_previous_text=False,
        )
        return result["text"].strip(), len(audio) / 16000.0
    model = ensure_loaded()
    segments, info = model.transcribe(
        io.BytesIO(wav), beam_size=5, language=lang, initial_prompt=prompt,
        vad_filter=True, condition_on_previous_text=False,
    )
    return "".join(s.text for s in segments).strip(), info.duration


def unload():
    global _model, _granite, _hex_proc, _hex_api
    with _lock:
        _hex_api = None
        if _hex_proc is not None:
            # Only stop the Hex we started, never the user's own Hex app.
            _hex_proc.terminate()
            try:
                _hex_proc.wait(timeout=5)
            except subprocess.TimeoutExpired:
                _hex_proc.kill()
                _hex_proc.wait()
            _hex_proc = None
            print("[server] Parakeet stopped, memory freed", flush=True)
        if _granite is not None:
            _granite = None
            gc.collect()
            print("[server] Granite unloaded, GPU memory freed", flush=True)
        if _model is not None:
            if ENGINE == "mlx":
                # mlx_whisper caches the model in ModelHolder; drop it there too.
                try:
                    from mlx_whisper.transcribe import ModelHolder
                    ModelHolder.model = None
                    ModelHolder.model_path = None
                except Exception:
                    pass
            _model = None
            gc.collect()
            # CTranslate2/MLX release their GPU allocations when the model is
            # GC'd; gc.collect() forces that promptly so memory frees right away.
            print("[server] model unloaded, GPU memory freed", flush=True)


class Handler(BaseHTTPRequestHandler):
    def _json(self, code, obj):
        body = json.dumps(obj).encode()
        self.send_response(code)
        self.send_header("Content-Type", "application/json")
        self.send_header("Content-Length", str(len(body)))
        self.end_headers()
        self.wfile.write(body)

    def do_GET(self):
        if self.path == "/health":
            model = "granite" if _granite is not None else "parakeet" if _hex_api is not None else MODEL_SIZE
            loaded = _model is not None or _granite is not None or _hex_api is not None
            self._json(200, {"loaded": loaded, "model": model, "compute": COMPUTE})
        else:
            self._json(404, {"error": "not found"})

    def do_POST(self):
        if self.path == "/load?model=granite":
            ensure_granite()
            self._json(200, {"loaded": True, "model": "granite"})
            return
        if self.path == "/load?model=parakeet":
            try:
                ensure_parakeet()
            except Exception as exc:  # noqa: BLE001 — Hex may be missing; tell the client
                self._json(500, {"error": str(exc)})
                return
            self._json(200, {"loaded": True, "model": "parakeet"})
            return
        if self.path == "/load":
            if _granite is not None:
                unload()
            ensure_loaded()
            self._json(200, {"loaded": True, "model": MODEL_SIZE})
            return
        if self.path == "/unload":
            unload()
            self._json(200, {"loaded": False})
            return
        if self.path != "/transcribe":
            self._json(404, {"error": "not found"})
            return

        length = int(self.headers.get("Content-Length", "0"))
        if length <= 0:
            self._json(400, {"error": "empty body"})
            return
        wav = self.rfile.read(length)
        lang = self.headers.get("X-Language", "en") or None
        prompt = self.headers.get("X-Prompt", "") or None
        requested = self.headers.get("X-Model", "")
        use_granite = requested == "granite"
        use_parakeet = requested == "parakeet"
        try:
            if use_granite:
                ensure_granite()  # lazy-load if STT-Go didn't pre-warm
            elif use_parakeet:
                ensure_parakeet()
            else:
                if _granite is not None:
                    unload()
                ensure_loaded()  # lazy-load if STT-Go didn't pre-warm
            t0 = time.time()
            if use_granite:
                text, duration = transcribe_granite(wav, self.headers.get("X-Keywords", ""))
            elif use_parakeet:
                text, duration = transcribe_parakeet(wav)
            else:
                text, duration = transcribe_wav(wav, lang, prompt)
            infer = time.time() - t0
        except Exception as exc:  # noqa: BLE001 — report any decode/inference failure to the client
            self._json(500, {"error": str(exc)})
            return
        print(f"[server] {duration:.1f}s audio -> {infer:.2f}s "
              f"({duration / infer:.1f}x) : {text[:60]}", flush=True)
        self._json(200, {"text": text, "duration": duration, "infer_sec": infer})

    def log_message(self, *args):
        pass  # silence default per-request stderr logging; we print our own


if __name__ == "__main__":
    srv = ThreadingHTTPServer(("127.0.0.1", PORT), Handler)
    print(f"[server] listening on http://127.0.0.1:{PORT} (model idle until /load)", flush=True)
    srv.serve_forever()
