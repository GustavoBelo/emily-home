"""Desktop audio and speech adapter for cmd/emily-voice.

Set EMILY_VOICE_DEVICE to pin both routes to a named headset. With no name,
PortAudio uses the system default microphone and speaker (e.g. PipeWire).
Set EMILY_VOICE_MCP_URL to the HTTPS endpoint and run this file with "login"
followed by the path to the binary. Requires sounddevice, faster-whisper with
a cached model (EMILY_VOICE_WHISPER_MODEL defaults to large-v3), mcp 2.x,
edge-tts, and ffmpeg on PATH. On Linux, EMILY_VOICE_REMEMBER=1 uses Secret
Service (secret-tool) to remember authorization. Set EMILY_VOICE_SPEAKER_GUARD=1
on open speakers that echo into the microphone to pause listening until a reply finishes.
"""

import asyncio
from io import BytesIO
from collections import deque
from contextlib import asynccontextmanager, closing
import json
import os
from pathlib import Path
from queue import Empty, Full, Queue
import secrets
import select
import subprocess
import sys
from threading import Event, Thread
import time
from urllib.parse import parse_qs, urlsplit
import wave

RATE = 16_000
SAMPLES = 320
FRAME_BYTES = SAMPLES * 2


def audio():
    import sounddevice as sd

    name = os.getenv("EMILY_VOICE_DEVICE")

    def find_devices():
        devices = sd.query_devices()
        return tuple(
            next((i for i, device in enumerate(devices)
                  if device["name"] == name and device[f"max_{direction}_channels"]), None)
            for direction in ("input", "output")
        )

    devices = find_devices() if name else sd.default.device
    if name and None in devices:
        sys.exit(f"Connect the configured headset: {name}")
    capture_failed = Event()
    closing_capture = Event()
    captured = Queue(maxsize=8)
    pending = deque()
    silence = bytes(FRAME_BYTES)
    latency = 0.06 if name == "pulse" else "low"
    guard_playback = os.getenv("EMILY_VOICE_SPEAKER_GUARD") == "1"
    listen_after = 0.0

    def record(input_frames, _frames, _time, status):
        suppress = status.input_overflow or (guard_playback and
                                             (pending or time.monotonic() < listen_after))
        try:
            captured.put_nowait(silence if suppress else bytes(input_frames))
        except Full:
            pass

    def render(output, frames, _time, _status):
        nonlocal listen_after
        if not pending:
            output[:] = silence
            return
        if guard_playback:
            # Allow the Bluetooth buffer and room echo to decay before listening again.
            listen_after = time.monotonic() + 0.55
        output[:] = pending.popleft()

    with sd.RawInputStream(device=devices[0], samplerate=RATE, channels=1,
                           dtype="int16", blocksize=SAMPLES, latency=latency,
                           callback=record) as mic:
        speaker = sd.RawOutputStream(device=devices[1], samplerate=RATE, channels=1,
                                     dtype="int16", blocksize=SAMPLES, latency=latency,
                                     callback=render)
        with closing(speaker):
            def capture():
                try:
                    while not closing_capture.is_set():
                        try:
                            chunk = captured.get(timeout=0.1)
                        except Empty:
                            continue
                        sys.stdout.buffer.write(chunk)
                        sys.stdout.buffer.flush()
                except OSError:
                    capture_failed.set()

            worker = Thread(target=capture, daemon=True)
            worker.start()
            print("Microphone active. Speak naturally. Ctrl+C to exit.", file=sys.stderr)
            commands = sys.stdin.buffer.raw
            try:
                while not capture_failed.is_set():
                    if not select.select([commands], [], [], 0.2)[0]:
                        if not mic.active:
                            raise OSError("Headset disconnected")
                        continue
                    command = commands.read(1)
                    if not command:
                        return
                    if command == b"S":
                        if speaker.active:
                            speaker.abort()
                        pending.clear()
                        continue
                    if command != b"P":
                        raise ValueError("Unknown audio command")
                    frame = read_frame(commands)
                    if len(pending) >= 1000:
                        raise OSError("Playback queue is full")
                    pending.append(frame)
                    if not speaker.active:
                        speaker.start()
                raise OSError("Microphone capture ended")
            finally:
                closing_capture.set()
                worker.join(timeout=1)


def read_frame(source):
    frame = bytearray()
    while len(frame) < FRAME_BYTES:
        chunk = source.read(FRAME_BYTES - len(frame))
        if not chunk:
            raise EOFError("Incomplete playback frame")
        frame.extend(chunk)
    return bytes(frame)


def transcribe():
    import numpy as np
    from faster_whisper import WhisperModel

    model_name = os.getenv("EMILY_VOICE_WHISPER_MODEL", "large-v3")
    model = WhisperModel(model_name, device="cpu", compute_type="int8",
                         cpu_threads=4, local_files_only=True)
    print("Whisper ready.", file=sys.stderr)
    while header := sys.stdin.buffer.read(4):
        size = int.from_bytes(header, "little")
        if len(header) != 4 or size == 0 or size > 30 * RATE * 2 or size % 2:
            raise ValueError("Invalid utterance size")
        pcm = sys.stdin.buffer.read(size)
        if len(pcm) != size:
            raise EOFError("Incomplete utterance")
        samples = np.frombuffer(pcm, dtype="<i2").astype(np.float32) / 32768
        segments, _ = model.transcribe(samples, language="pt", beam_size=1,
                                       condition_on_previous_text=False)
        print(json.dumps(" ".join(part.text for part in segments).strip()), flush=True)


def synthesize():
    from agenda import PRIVATE_PREFIX

    text = sys.stdin.read()
    if text.startswith(PRIVATE_PREFIX):
        model = os.getenv("EMILY_VOICE_PRIVATE_TTS_MODEL")
        if not model:
            # Keep private text out of Edge TTS when the local voice is unavailable.
            text = "A voz local para consultas privadas ainda precisa ser configurada."
        else:
            from piper_tts import PiperVoice

            output = BytesIO()
            with wave.open(output, "wb") as wav:
                PiperVoice.load(model).synthesize_wav(text.removeprefix(PRIVATE_PREFIX), wav)
            media = output.getvalue()
    if not text.startswith(PRIVATE_PREFIX):
        edge = os.getenv("EMILY_VOICE_EDGE_TTS", "edge-tts")
        media = subprocess.run(
            [edge, "--voice", "pt-BR-FranciscaNeural", "--file", "-", "--write-media", "-"],
            input=text.encode(), capture_output=True, timeout=15, check=True,
        ).stdout
    if not media:
        raise ValueError("Speech synthesizer returned no audio")
    subprocess.run(
        ["ffmpeg", "-nostdin", "-v", "error", "-i", "pipe:0", "-f", "s16le",
         "-ac", "1", "-ar", str(RATE), "pipe:1"],
        input=media, check=True, stderr=subprocess.DEVNULL,
    )


def endpoint():
    url = os.environ["EMILY_VOICE_MCP_URL"]
    parts = urlsplit(url)
    if (parts.scheme != "https" or not parts.hostname or parts.username
            or parts.password or parts.query or parts.fragment):
        raise ValueError("Set an HTTPS MCP URL without credentials or query parameters")
    return url


@asynccontextmanager
async def mcp_session(**http_options):
    import httpx2
    from mcp import ClientSession
    from mcp.client.streamable_http import streamable_http_client

    rejected = False

    async def observe(response):
        nonlocal rejected
        if response.request.method == "POST" and response.status_code == 401:
            rejected = True

    try:
        async with httpx2.AsyncClient(follow_redirects=False, timeout=40,
                                     event_hooks={"response": [observe]}, **http_options) as http:
            async with streamable_http_client(endpoint(), http_client=http) as streams:
                async with ClientSession(streams[0], streams[1]) as session:
                    await session.initialize()
                    yield session
    except Exception as error:
        if rejected and "auth" not in http_options:
            raise RejectedAccessToken from error
        raise


class RejectedAccessToken(Exception):
    """The MCP transport received a 401 for a stored bearer token."""


async def ask():
    from agenda import PRIVATE_PREFIX, read_sources, route

    remember = os.getenv("EMILY_VOICE_REMEMBER") == "1"
    question = sys.stdin.read()
    try:
        personal = route(question)
    except ValueError:
        print(PRIVATE_PREFIX + "Diga uma data válida para eu consultar.")
        return

    if personal and not remember:
        print(PRIVATE_PREFIX + "Este cliente ainda precisa de autorização para consultar seus dados.")
        return
    token = await desktop_token(interactive=False, agenda=bool(personal)) if remember else os.environ["EMILY_VOICE_TOKEN"]
    if personal and not token:
        print(PRIVATE_PREFIX + "A autorização de leitura da agenda e das tarefas ainda está pendente.")
        return

    async def call(access_token):
        async with mcp_session(headers={"Authorization": f"Bearer {access_token}"}) as session:
            if personal:
                return await read_sources(session, personal)
            return await session.call_tool("ask_emily", {"question": question})

    try:
        result = await call(token)
    except RejectedAccessToken:
        if not remember:
            raise
        replacement = await desktop_token(interactive=False, rejected_token=token, agenda=bool(personal))
        if personal and not replacement:
            print(PRIVATE_PREFIX + "Não consegui renovar a autorização de leitura dos seus dados.")
            return
        result = await call(replacement)
    if personal:
        print(PRIVATE_PREFIX + result)
        return
    if result.is_error:
        raise ValueError("Hermes declined the public voice request")
    answer = "\n".join(part.text for part in result.content if part.type == "text").strip()
    if not answer or len(answer) > 1200:
        raise ValueError("Unexpected Hermes voice response")
    print(answer)


async def authorize():
    if os.getenv("EMILY_VOICE_REMEMBER") == "1":
        return await desktop_token(interactive=True)
    tokens, _ = await browser_authorize()
    return tokens.access_token


async def desktop_token(interactive, rejected_token=None, agenda=False):
    from session_keyring import Grant, Keyring, refresh, refresh_endpoint

    url = endpoint()
    keyring = Keyring(url)
    with keyring.lock():
        grant = keyring.load()
        if interactive and grant and "agenda.read" in grant.scope.split():
            agenda = True
        usable = grant and (not agenda or "agenda.read" in grant.scope.split())
        if usable and grant.expires_at > time.time() and grant.access_token != rejected_token:
            if not interactive:
                return grant.access_token
            try:
                async with mcp_session(headers={"Authorization": f"Bearer {grant.access_token}"}) as session:
                    await session.list_tools()
                return grant.access_token
            except RejectedAccessToken:
                pass
        if usable and (token := await refresh(keyring, grant)):
            return token
        if not interactive:
            if agenda:
                return None
            sys.exit("Emily Voice authorization expired. Relaunch to authorize in the browser.")
        token_endpoint = await refresh_endpoint(url, required_scope="agenda.read" if agenda else None)
        if agenda and not token_endpoint:
            sys.exit("Hermes ainda não oferece a autorização de leitura da agenda.")
        tokens, client = await browser_authorize(offline=token_endpoint is not None, agenda=agenda)
        if agenda and "agenda.read" not in (tokens.scope or "").split():
            sys.exit("A sessão de leitura da agenda não foi concedida.")
        keyring.save(Grant(tokens.access_token, time.time() + (tokens.expires_in or 0),
                           tokens.refresh_token, client.client_id, token_endpoint, tokens.scope or ""))
        return tokens.access_token


async def browser_authorize(offline=False, agenda=False):
    from http.server import BaseHTTPRequestHandler, ThreadingHTTPServer
    import webbrowser

    from mcp.client.auth import AuthorizationCodeResult, OAuthClientProvider
    from mcp.shared.auth import OAuthClientMetadata
    from pydantic import AnyUrl

    class Storage:
        tokens = client = None

        async def get_tokens(self):
            return self.tokens

        async def set_tokens(self, tokens):
            self.tokens = tokens

        async def get_client_info(self):
            return self.client

        async def set_client_info(self, client):
            self.client = client

    storage = Storage()
    grants = ["authorization_code"]
    scope = "diagnostics voice"
    if offline:
        grants.append("refresh_token")
        scope += " offline_access"
    loop = asyncio.get_running_loop()
    callback = loop.create_future()
    path = "/callback/" + secrets.token_urlsafe(9)

    def finish(params):
        if not callback.done():
            callback.set_result(params)

    class Handler(BaseHTTPRequestHandler):
        def do_GET(self):
            target = urlsplit(self.path)
            params = parse_qs(target.query)
            if target.path != path or not params.get("code") or not params.get("state"):
                self.send_error(400)
                return
            loop.call_soon_threadsafe(finish, params)
            self.send_response(200)
            self.send_header("Content-Type", "text/plain; charset=utf-8")
            self.end_headers()
            self.wfile.write(b"Return to Emily Voice to finish connecting.")

        def log_message(self, *_args):
            pass  # The callback contains a single-use authorization code.

    async def redirect(url):
        print("Authorize Emily Voice in your browser.", file=sys.stderr)
        if not await asyncio.to_thread(webbrowser.open, url):
            raise OSError("Could not open the browser")

    async def receive():
        params = await asyncio.wait_for(callback, timeout=180)
        return AuthorizationCodeResult(code=params["code"][0], state=params["state"][0],
                                       iss=params.get("iss", [None])[0])

    with ThreadingHTTPServer(("127.0.0.1", 0), Handler) as server:
        browser_callback = AnyUrl(f"http://127.0.0.1:{server.server_port}{path}")
        worker = Thread(target=server.serve_forever, daemon=True)
        worker.start()
        try:
            if agenda:
                # The SDK derives the default scope from PRM. Request this
                # optional scope explicitly after the user chooses to enroll.
                from session_keyring import authorize_agenda

                return await authorize_agenda(endpoint(), str(browser_callback), redirect, receive)
            auth = OAuthClientProvider(
                server_url=endpoint(),
                client_metadata=OAuthClientMetadata(
                    client_name="Emily Voice", redirect_uris=[browser_callback],
                    grant_types=grants, response_types=["code"],
                    token_endpoint_auth_method="none", scope=scope,
                ),
                storage=storage, redirect_handler=redirect, callback_handler=receive,
            )
            async with asyncio.timeout(195):
                async with mcp_session(auth=auth) as session:
                    tools = await session.list_tools()
                    if not any(tool.name == "ask_emily" for tool in tools.tools):
                        raise ValueError("The endpoint does not offer ask_emily")
        finally:
            server.shutdown()
            worker.join()
    if storage.tokens is None or storage.client is None:
        raise ValueError("No OAuth access token was issued")
    return storage.tokens, storage.client


def main():
    mode = sys.argv[1]
    if mode == "login":
        binary = sys.argv[2]
        token = asyncio.run(authorize())
        env = dict(os.environ)
        if os.getenv("EMILY_VOICE_REMEMBER") == "1":
            env.pop("EMILY_VOICE_TOKEN", None)
        else:
            env["EMILY_VOICE_TOKEN"] = token
        os.execve(binary, [binary, "-python", sys.executable, "-adapter",
                          str(Path(__file__).resolve()), *sys.argv[3:]], env)
    elif mode == "audio":
        audio()
    elif mode == "transcribe":
        transcribe()
    elif mode == "ask":
        asyncio.run(ask())
    elif mode == "authorize-agenda":
        asyncio.run(desktop_token(interactive=True, agenda=True))
        print("Autorização de leitura salva no chaveiro.")
    elif mode == "synthesize":
        synthesize()
    else:
        sys.exit("Use login with the path to the emily-voice binary")


if __name__ == "__main__":
    try:
        main()
    except KeyboardInterrupt:
        sys.exit(130)
    except Exception as error:
        print(f"Emily Voice {sys.argv[1]}: {type(error).__name__}", file=sys.stderr)
        sys.exit(1)
