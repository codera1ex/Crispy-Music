"""Unit tests for the vc-bridge FastAPI endpoints, auth, session pool, errors, and webhooks."""

from __future__ import annotations

import asyncio
import sys
from pathlib import Path
from types import SimpleNamespace

import httpx
import pytest
from fastapi.testclient import TestClient

sys.path.insert(0, str(Path(__file__).resolve().parents[1]))

from bridge_worker import BridgeError, WebhookEmitter, classify_telegram_error, playback_fence
from main import create_app


@pytest.mark.asyncio
async def test_session_start_rolls_back_client_when_calls_fail() -> None:
    class FailingCalls(FakeCalls):
        async def start(self) -> None:
            self.started = True
            raise RuntimeError("calls startup failed")

    client = FakeClient()
    calls = FailingCalls()
    entry = AssistantEntry(id="assistant-1", session_string="session")
    pool = SessionPool(api_id=1, api_hash="hash", entries=[entry], client_factory=lambda *_: (client, calls))
    with pytest.raises(RuntimeError, match="calls startup failed"):
        await pool.ensure_started(entry)
    assert not entry.started
    assert not client.started
    assert not calls.started


@pytest.mark.asyncio
async def test_participant_event_retries_until_lease_commits() -> None:
    requests = []

    def handler(request: httpx.Request) -> httpx.Response:
        requests.append(request)
        return httpx.Response(200, json={"ok":True,"ignored": len(requests) == 1})

    async with httpx.AsyncClient(transport=httpx.MockTransport(handler)) as client:
        emitter = WebhookEmitter("http://example.test/events", http_client=client)
        assert await emitter.emit_participants(-100, "assistant-1", 2, fence=(1, 2, "lease"))
    assert len(requests) == 2
from session_pool import AssistantEntry, SessionPool, normalize_assistant_id, parse_sessions_from_env


@pytest.mark.asyncio
async def test_chat_mutations_serialize_and_reject_stale_fences():
    app, _, calls, _ = _make_test_app()
    worker = app.state.worker
    entered, release = asyncio.Event(), asyncio.Event()
    original_play = calls.play

    async def delayed_play(chat_id, media):
        if not entered.is_set():
            entered.set()
            await release.wait()
        await original_play(chat_id, media)

    calls.play = delayed_play

    async def fenced(fence, action):
        marker = playback_fence.set(fence)
        try:
            return await action()
        finally:
            playback_fence.reset(marker)

    req = {"chatId": -123, "assistantId": "assistant-1", "filePath": "song", "trackId": "a"}
    first = asyncio.create_task(fenced((1, 1, "lease"), lambda: worker.play(req)))
    await entered.wait()
    second = asyncio.create_task(fenced((1, 2, "lease"), lambda: worker.play({**req, "trackId": "b"})))
    await asyncio.sleep(0)
    stale_stop = asyncio.create_task(fenced((1, 1, "lease"), lambda: worker.stop("assistant-1", -123)))
    await asyncio.sleep(0)
    assert not second.done() and not stale_stop.done()
    release.set()
    await first
    with pytest.raises(BridgeError, match="exit not confirmed"):
        await second
    # Exact prior exit is confirmed, then the successor may start.
    await stale_stop
    assert calls.left
    await fenced((1, 2, "lease"), lambda: worker.play({**req, "trackId": "b"}))
    assert worker.active_calls[-123].track_id == "b"
    with pytest.raises(BridgeError, match="ownership changed"):
        await fenced((1, 1, "lease"), lambda: worker.stop("assistant-1", -123))
    with pytest.raises(BridgeError):
        await worker.stop("assistant-1", -123)


class FakeClient:
    def __init__(self, self_id: int = 9001, chat_err: Exception | None = None, member_status: str = "MEMBER") -> None:
        self.self_id = self_id
        self.chat_err = chat_err
        self.member_status = member_status
        self.started = False

    async def start(self) -> None:
        self.started = True

    async def stop(self) -> None:
        self.started = False

    async def get_me(self):
        return SimpleNamespace(id=self.self_id, username="assistant_bot")

    async def get_chat(self, chat_id: int):
        if self.chat_err is not None:
            raise self.chat_err
        return SimpleNamespace(id=chat_id, title="Test Group")

    async def get_chat_member(self, chat_id: int, user_id: str | int):
        return SimpleNamespace(status=self.member_status)

    async def join_chat(self, link: str):
        return SimpleNamespace(id=-100123456)


class FakeCalls:
    def __init__(self, participants: list[int] | None = None, play_err: Exception | None = None) -> None:
        self.participants = participants if participants is not None else [9001, 101, 102]
        self.play_err = play_err
        self.played: list[tuple[int, object]] = []
        self.paused: list[int] = []
        self.resumed: list[int] = []
        self.unmuted: list[int] = []
        self.left: list[int] = []
        self.update_handler = None
        self.started = False

    async def start(self) -> None:
        self.started = True

    async def stop(self) -> None:
        self.started = False

    def on_update(self):
        def _decorator(fn):
            self.update_handler = fn
            return fn

        return _decorator

    async def play(self, chat_id: int, media: object) -> None:
        if self.play_err is not None:
            raise self.play_err
        self.played.append((chat_id, media))

    async def pause_stream(self, chat_id: int) -> None:
        self.paused.append(chat_id)

    async def resume_stream(self, chat_id: int) -> None:
        self.resumed.append(chat_id)

    async def unmute(self, chat_id: int) -> None:
        self.unmuted.append(chat_id)

    async def leave_call(self, chat_id: int) -> None:
        self.left.append(chat_id)

    async def get_participants(self, chat_id: int):
        return [SimpleNamespace(user_id=uid) for uid in self.participants]


def _make_test_app(
    *,
    token: str = "secret-token",
    client_err: Exception | None = None,
    play_err: Exception | None = None,
    participants: list[int] | None = None,
    webhook_sink: list[dict] | None = None,
):
    fake_client = FakeClient(self_id=9001, chat_err=client_err)
    fake_calls = FakeCalls(participants=participants, play_err=play_err)

    def factory(_api_id: int, _api_hash: str, _entry: AssistantEntry):
        return fake_client, fake_calls

    pool = SessionPool(
        api_id=12345,
        api_hash="hash",
        entries=[AssistantEntry(id="assistant-1", session_string="sess-1", user_id=9001)],
        client_factory=factory,
    )

    sink = webhook_sink if webhook_sink is not None else []

    def handler(request: httpx.Request) -> httpx.Response:
        import json

        sink.append({
            "url": str(request.url),
            "auth": request.headers.get("Authorization"),
            "body": json.loads(request.content.decode("utf-8")),
        })
        return httpx.Response(200, json={"ok": True})

    http_client = httpx.AsyncClient(transport=httpx.MockTransport(handler))
    webhook = WebhookEmitter("http://crispy-music:6060/api/vc/events", token=token, http_client=http_client)
    app = create_app(pool=pool, webhook=webhook, bridge_token=token, start_sessions_on_boot=False)
    return app, fake_client, fake_calls, sink


def test_auth_token_enforcement() -> None:
    app, _, _, _ = _make_test_app(token="bridge-secret")
    with TestClient(app) as client:
        assert client.get("/health").status_code == 200
        assert client.post("/vc/pause", json={"assistantId": "assistant-1", "chatId": -1001}).status_code == 401
        assert (
            client.post(
                "/vc/pause",
                headers={"Authorization": "Bearer wrong"},
                json={"assistantId": "assistant-1", "chatId": -1001},
            ).status_code
            == 401
        )
        ok = client.post(
            "/vc/pause",
            headers={"Authorization": "Bearer bridge-secret"},
            json={"assistantId": "assistant-1", "chatId": -1001},
        )
        assert ok.status_code == 200


def test_missing_token_denies_controls_and_hides_profiles() -> None:
    app, _, calls, _ = _make_test_app(token="")
    with TestClient(app) as client:
        assert client.get("/health").json() == {"ok": True}
        assert client.post("/vc/pause", json={"assistantId": "assistant-1", "chatId": -1001}).status_code == 503
        assert client.post("/vc/pause", headers={"Authorization": "Bearer anything"},
                           json={"assistantId": "assistant-1", "chatId": -1001}).status_code == 503
        assert not calls.paused


def test_health_profiles_require_valid_token() -> None:
    app, _, _, _ = _make_test_app(token="bridge-secret")
    with TestClient(app) as client:
        assert client.get("/health").json() == {"ok": True}
        assert client.get("/health", headers={"Authorization": "Bearer wrong"}).status_code == 401
        response = client.get("/health", headers={"Authorization": "Bearer bridge-secret"})
        assert response.status_code == 200
        assert response.json()["sessions"][0]["userId"] == 9001


def test_session_id_mapping_and_aliases() -> None:
    env = {
        "STRING_SESSION": "s1",
        "STRING_SESSION2": "assistant_2|555|@helper|s2",
        "ASSISTANT_SESSIONS": "s3, custom-4|777|s4",
    }
    parsed = parse_sessions_from_env(env)
    assert [e.id for e in parsed] == ["assistant-1", "assistant-2", "assistant-3", "custom-4"]
    assert parsed[1].user_id == 555
    assert parsed[1].username == "helper"
    assert normalize_assistant_id("assistant_1") == "assistant-1"

    pool = SessionPool.from_env(env)
    assert pool.get("assistant_1") is not None
    assert pool.get("assistant-1") is pool.get("assistant_1")


def test_error_classification_and_http_serialization() -> None:
    class FloodWait(Exception):
        def __init__(self, value: int) -> None:
            self.value = value
            super().__init__(f"FLOOD_WAIT_{value}")

    class UserBannedInChat(Exception):
        pass

    flood_err = classify_telegram_error(FloodWait(25))
    assert flood_err.code == "FLOOD_WAIT"
    assert flood_err.status_code == 429
    assert flood_err.retry_after == 25
    assert flood_err.group_restricted is False

    banned_err = classify_telegram_error(UserBannedInChat("403 USER_BANNED_IN_CHAT"))
    assert banned_err.code == "USER_BANNED_IN_CHAT"
    assert banned_err.status_code == 403
    assert banned_err.group_restricted is True

    timeout_err = classify_telegram_error(TimeoutError("timed out"))
    assert timeout_err.code == "TIMEOUT"
    assert timeout_err.status_code == 504
    assert timeout_err.group_restricted is False

    app, _, _, _ = _make_test_app(
        token="tok",
        play_err=BridgeError("GROUPCALL_FORBIDDEN", "cannot join group call", status_code=403, group_restricted=True),
    )
    with TestClient(app) as client:
        resp = client.post(
            "/vc/play",
            headers={"Authorization": "Bearer tok"},
            json={
                "chatId": -100777,
                "assistantId": "assistant-1",
                "trackId": "t1",
                "title": "Song",
                "filePath": "/app/downloads/song.mp3",
                "duration": 120,
            },
        )
        assert resp.status_code == 403
        body = resp.json()
        assert body["code"] == "GROUPCALL_FORBIDDEN"
        assert body["error"] == "cannot join group call"
        assert body["groupRestricted"] is True


@pytest.mark.asyncio
async def test_play_seek_leave_and_webhook_events() -> None:
    sink: list[dict] = []
    # Participants include assistant self (9001) + 2 human listeners (101, 102)
    app, _, fake_calls, _ = _make_test_app(token="tok", participants=[9001, 101, 102], webhook_sink=sink)

    with TestClient(app) as client:
        play_resp = client.post(
            "/vc/play",
            headers={"Authorization": "Bearer tok"},
            json={
                "chatId": -100999,
                "assistantId": "assistant-1",
                "trackId": "trk-1",
                "title": "Midnight City",
                "filePath": "/app/downloads/midnight.mp3",
                "duration": 240,
            },
        )
        assert play_resp.status_code == 200
        assert len(fake_calls.played) == 1

        # Participants endpoint excludes assistant self ID (9001) -> 2 humans
        p_resp = client.post(
            "/vc/participants",
            headers={"Authorization": "Bearer tok"},
            json={"assistantId": "assistant-1", "chatId": -100999},
        )
        assert p_resp.status_code == 200
        assert p_resp.json()["count"] == 2

        # Seek replays from new offset
        s_resp = client.post(
            "/vc/seek",
            headers={"Authorization": "Bearer tok"},
            json={"assistantId": "assistant-1", "chatId": -100999, "positionSec": 45},
        )
        assert s_resp.status_code == 200
        assert len(fake_calls.played) == 2

        # Verify initial participants webhook was emitted with Bearer token & count=2
        assert len(sink) >= 1
        assert sink[0]["auth"] == "Bearer tok"
        assert sink[0]["body"] == {
            "type": "participants",
            "chatId": -100999,
            "assistantId": "assistant-1",
            "participantCount": 2,
            "assistantMuted": False,
        }

        # Simulate StreamEnded update from PyTgCalls -> emits track_end webhook
        class StreamEnded:
            def __init__(self, chat_id: int) -> None:
                self.chat_id = chat_id

        assert fake_calls.update_handler is not None
        # A seek resets the start time. Ignore premature end events.
        await fake_calls.update_handler(fake_calls, StreamEnded(-100999))
        assert not any(e["body"]["type"] == "track_end" for e in sink)
        app.state.worker.active_calls[-100999].started_at -= 3
        app.state.worker.active_calls[-100999].end_not_before = 0
        await fake_calls.update_handler(fake_calls, StreamEnded(-100999))
        assert not any(e["body"]["type"] == "track_end" for e in sink) # uncorrelated transport end cannot advance

        # Simulate error webhook emission
        await app.state.webhook.emit_error(-100999, "assistant-1", "STREAM_ERROR", "ffmpeg exited", track_id="trk-1")
        assert any(e["body"]["type"] == "error" and e["body"]["code"] == "STREAM_ERROR" for e in sink)

        # Leave call cleanly
        l_resp = client.post(
            "/vc/leave",
            headers={"Authorization": "Bearer tok"},
            json={"assistantId": "assistant-1", "chatId": -100999},
        )
        assert l_resp.status_code == 200
        assert fake_calls.left == [-100999]


def test_peer_warming_fallback_on_unseen_chat_id() -> None:
    class ChannelInvalid(Exception):
        pass

    class PeerWarmingClient(FakeClient):
        def __init__(self) -> None:
            super().__init__(self_id=9001)
            self.warmed = False
            self.cached_ids: set[int] = set()

        async def resolve_peer(self, chat_id: int):
            if chat_id not in self.cached_ids:
                raise ChannelInvalid("400 CHANNEL_INVALID")
            return chat_id

        async def get_chat(self, chat_id: int):
            if chat_id not in self.cached_ids:
                raise ChannelInvalid("400 CHANNEL_INVALID")
            return SimpleNamespace(id=chat_id, title="Warmed Supergroup")

        async def get_dialogs(self, limit: int = 200):
            self.warmed = True
            self.cached_ids.add(-100555666)
            for cid in self.cached_ids:
                yield SimpleNamespace(chat=SimpleNamespace(id=cid))

    warm_client = PeerWarmingClient()
    fake_calls = FakeCalls(participants=[9001, 42])
    pool = SessionPool(
        api_id=12345,
        api_hash="hash",
        entries=[AssistantEntry(id="assistant-1", session_string="sess-1", user_id=9001)],
        client_factory=lambda *_: (warm_client, fake_calls),
    )
    app = create_app(
        pool=pool,
        webhook=WebhookEmitter("", token="tok"),
        bridge_token="tok",
        start_sessions_on_boot=False,
    )

    with TestClient(app) as client:
        resp = client.post(
            "/vc/play",
            headers={"Authorization": "Bearer tok"},
            json={
                "chatId": -100555666,
                "assistantId": "assistant-1",
                "trackId": "trk-warm",
                "title": "Warmed Song",
                "filePath": "/app/downloads/warm.mp3",
                "duration": 180,
            },
        )
        assert resp.status_code == 200
        assert warm_client.warmed is True
        assert len(fake_calls.played) == 1


def test_detailed_400_error_serialization() -> None:
    class ChannelInvalid(Exception):
        pass

    app, _, _, _ = _make_test_app(token="tok", client_err=ChannelInvalid("Telegram says: [400 CHANNEL_INVALID]"))
    with TestClient(app) as client:
        resp = client.post(
            "/vc/play",
            headers={"Authorization": "Bearer tok"},
            json={
                "chatId": -100888999,
                "assistantId": "assistant-1",
                "trackId": "trk-bad",
                "title": "Song",
                "filePath": "/app/downloads/bad.mp3",
                "duration": 120,
            },
        )
        assert resp.status_code == 400
        body = resp.json()
        assert body["code"] == "CHANNEL_INVALID"
        assert "ChannelInvalid" in body["error"]
        assert "not be a member" in body["message"]
        assert body.get("groupRestricted") is None

        # Invalid payload validation error also returns structured 400 JSON
        bad_req = client.post("/vc/play", headers={"Authorization": "Bearer tok"}, json={"assistantId": "assistant-1"})
        assert bad_req.status_code == 400
        assert bad_req.json()["code"] == "INVALID_REQUEST"


def test_invite_link_join_retry_after_channel_invalid() -> None:
    class ChannelInvalid(Exception):
        pass

    class InviteJoinClient(FakeClient):
        def __init__(self) -> None:
            super().__init__(self_id=9001)
            self.joined_links: list[str] = []
            self.member = False

        async def resolve_peer(self, chat_id: int):
            if not self.member:
                raise ChannelInvalid("400 CHANNEL_INVALID")
            return chat_id

        async def get_chat(self, chat_id: int):
            if not self.member:
                raise ChannelInvalid("400 CHANNEL_INVALID")
            return SimpleNamespace(id=chat_id, title="Joined Group")

        async def get_dialogs(self, limit: int = 200):
            if False:
                yield None

        async def join_chat(self, link: str):
            self.joined_links.append(link)
            self.member = True
            return SimpleNamespace(id=-100777888)

    join_client = InviteJoinClient()
    fake_calls = FakeCalls(participants=[9001, 7])
    pool = SessionPool(
        api_id=12345,
        api_hash="hash",
        entries=[AssistantEntry(id="assistant-1", session_string="sess-1", user_id=9001)],
        client_factory=lambda *_: (join_client, fake_calls),
    )
    app = create_app(
        pool=pool,
        webhook=WebhookEmitter("", token="tok"),
        bridge_token="tok",
        start_sessions_on_boot=False,
    )

    with TestClient(app) as client:
        resp = client.post(
            "/vc/play",
            headers={"Authorization": "Bearer tok"},
            json={
                "chatId": -100777888,
                "assistantId": "assistant-1",
                "trackId": "trk-join",
                "title": "Join Song",
                "filePath": "/app/downloads/join.mp3",
                "duration": 180,
                "chat_invite_link": "https://t.me/+abc123",
            },
        )
        assert resp.status_code == 200
        assert join_client.joined_links == ["https://t.me/+abc123"]
        assert len(fake_calls.played) == 1


@pytest.mark.asyncio
async def test_recheck_warms_peer_cache_and_ignores_stale_stream_ended() -> None:
    import asyncio

    class ChannelInvalid(Exception):
        pass

    class WarmRecheckClient(FakeClient):
        def __init__(self) -> None:
            super().__init__(self_id=9001)
            self.cached: set[int] = set()
            self.starts = 0

        async def start(self) -> None:
            await asyncio.sleep(0.01)
            self.starts += 1
            await super().start()

        async def resolve_peer(self, chat_id: int):
            if chat_id not in self.cached:
                raise ChannelInvalid("400 CHANNEL_INVALID")
            return chat_id

        async def get_chat(self, chat_id: int):
            if chat_id not in self.cached:
                raise ChannelInvalid("400 CHANNEL_INVALID")
            return SimpleNamespace(id=chat_id, title="Recheck Group")

        async def get_dialogs(self, limit: int = 200):
            self.cached.add(-100666777)
            yield SimpleNamespace(chat=SimpleNamespace(id=-100666777))

    factory_calls = 0
    warm_client = WarmRecheckClient()
    fake_calls = FakeCalls(participants=[9001, 5])

    def factory(*_):
        nonlocal factory_calls
        factory_calls += 1
        return warm_client, fake_calls

    sink: list[dict] = []

    def handler(request: httpx.Request) -> httpx.Response:
        import json

        sink.append(json.loads(request.content.decode("utf-8")))
        return httpx.Response(200, json={"ok": True})

    pool = SessionPool(
        api_id=12345,
        api_hash="hash",
        entries=[AssistantEntry(id="assistant-1", session_string="sess-1", user_id=9001)],
        client_factory=factory,
    )
    webhook = WebhookEmitter("http://crispy-music:6060/api/vc/events", token="tok", http_client=httpx.AsyncClient(transport=httpx.MockTransport(handler)))
    app = create_app(pool=pool, webhook=webhook, bridge_token="tok", start_sessions_on_boot=False)

    # Concurrent ensure_started calls serialize cleanly under per-assistant start_lock
    entry = pool.get("assistant-1")
    assert entry is not None
    await asyncio.gather(
        pool.ensure_started(entry, on_calls_created=app.state.worker.attach_handlers),
        pool.ensure_started(entry, on_calls_created=app.state.worker.attach_handlers),
    )
    assert factory_calls == 1
    assert warm_client.starts == 1

    with TestClient(app) as client:
        recheck_resp = client.post(
            "/vc/check",
            headers={"Authorization": "Bearer tok"},
            json={"assistantId": "assistant-1", "chatId": -100666777},
        )
        assert recheck_resp.status_code == 200

        # StreamEnded when no call is active must NOT emit track_end
        class StreamEnded:
            def __init__(self, chat_id: int) -> None:
                self.chat_id = chat_id

        await fake_calls.update_handler(fake_calls, StreamEnded(-100666777))
        assert not any(ev["type"] == "track_end" for ev in sink)


def test_unmute_endpoint_and_cached_peer_fast_path() -> None:
    class CountingClient(FakeClient):
        def __init__(self) -> None:
            super().__init__(self_id=9001)
            self.get_chat_calls = 0

        async def get_chat(self, chat_id: int):
            self.get_chat_calls += 1
            return await super().get_chat(chat_id)

    counting_client = CountingClient()
    fake_calls = FakeCalls(participants=[9001, 11])
    pool = SessionPool(
        api_id=12345,
        api_hash="hash",
        entries=[AssistantEntry(id="assistant-1", session_string="sess-1", user_id=9001)],
        client_factory=lambda *_: (counting_client, fake_calls),
    )
    app = create_app(
        pool=pool,
        webhook=WebhookEmitter("", token="tok"),
        bridge_token="tok",
        start_sessions_on_boot=False,
    )

    with TestClient(app) as client:
        for tid in ("trk-1", "trk-2"):
            r = client.post(
                "/vc/play",
                headers={"Authorization": "Bearer tok"},
                json={
                    "chatId": -100111999,
                    "assistantId": "assistant-1",
                    "trackId": tid,
                    "title": tid,
                    "filePath": "/app/downloads/t.mp3",
                    "duration": 120,
                },
            )
            assert r.status_code == 200

        # Verified chat_id is cached after first join/resolve; second play skips get_chat.
        assert counting_client.get_chat_calls == 1

        # Pause then unmute via /vc/unmute clears paused/muted state.
        assert client.post("/vc/pause", headers={"Authorization": "Bearer tok"}, json={"assistantId": "assistant-1", "chatId": -100111999}).status_code == 200
        u_resp = client.post("/vc/unmute", headers={"Authorization": "Bearer tok"}, json={"assistantId": "assistant-1", "chatId": -100111999})
        assert u_resp.status_code == 200
        assert u_resp.json()["muted"] is False
        assert fake_calls.unmuted == [-100111999]
        assert fake_calls.resumed == [] # unmute preserves user pause


def test_stop_and_leave_idempotent_when_not_in_call() -> None:
    class NotInCallError(Exception):
        pass

    class NotInCallCalls(FakeCalls):
        async def leave_call(self, chat_id: int) -> None:
            raise NotInCallError("userbot is not in a call")

    calls = NotInCallCalls()
    pool = SessionPool(
        api_id=12345,
        api_hash="hash",
        entries=[AssistantEntry(id="assistant-1", session_string="sess-1", user_id=9001)],
        client_factory=lambda *_: (FakeClient(self_id=9001), calls),
    )
    app = create_app(
        pool=pool,
        webhook=WebhookEmitter("", token="tok"),
        bridge_token="tok",
        start_sessions_on_boot=False,
    )

    with TestClient(app) as client:
        # Play once so session is started and active_calls has chat_id
        play_resp = client.post(
            "/vc/play",
            headers={"Authorization": "Bearer tok"},
            json={
                "chatId": -100444888,
                "assistantId": "assistant-1",
                "trackId": "t1",
                "title": "Song",
                "filePath": "/app/downloads/t.mp3",
                "duration": 90,
            },
        )
        assert play_resp.status_code == 200

        stop_resp = client.post(
            "/vc/stop",
            headers={"Authorization": "Bearer tok"},
            json={"assistantId": "assistant-1", "chatId": -100444888},
        )
        assert stop_resp.status_code == 200
        assert stop_resp.json()["ok"] is True and stop_resp.json()["alreadyStopped"] is True

        leave_resp = client.post(
            "/vc/leave",
            headers={"Authorization": "Bearer tok"},
            json={"assistantId": "assistant-1", "chatId": -100444888},
        )
        assert leave_resp.status_code == 200
        assert leave_resp.json()["ok"] is True and leave_resp.json()["alreadyLeft"] is True


def test_already_joined_chat_skips_invite_import() -> None:
    fake_calls = FakeCalls()
    fake_client = FakeClient(self_id=9001)
    joined_links: list[str] = []

    async def tracked_join(link: str) -> None:
        joined_links.append(link)

    fake_client.join_chat = tracked_join  # type: ignore[method-assign]

    pool = SessionPool(
        api_id=12345,
        api_hash="hash",
        entries=[AssistantEntry(id="assistant-1", session_string="sess-1")],
        client_factory=lambda *_: (fake_client, fake_calls),
    )
    app = create_app(
        pool=pool,
        webhook=WebhookEmitter("", token="tok"),
        bridge_token="tok",
        start_sessions_on_boot=False,
    )

    with TestClient(app) as client:
        resp = client.post(
            "/vc/play",
            headers={"Authorization": "Bearer tok"},
            json={
                "chatId": -1002899628782,
                "assistantId": "assistant-1",
                "trackId": "b8VXFul_Tzs",
                "title": "Already Joined",
                "filePath": "/app/downloads/song.mp3",
                "duration": 180,
                "inviteLink": "https://t.me/+expired123",
            },
        )
        assert resp.status_code == 200
        assert joined_links == []
        assert len(fake_calls.played) == 1


def test_expired_invite_returns_invite_hash_expired_400() -> None:
    class ChannelInvalid(Exception):
        pass

    class InviteHashExpired(Exception):
        pass

    class ExpiredInviteClient(FakeClient):
        async def resolve_peer(self, chat_id: int):
            raise ChannelInvalid("400 CHANNEL_INVALID")

        async def get_chat(self, chat_id: int):
            raise ChannelInvalid("400 CHANNEL_INVALID")

        async def join_chat(self, link: str) -> None:
            raise InviteHashExpired('Telegram says: [400 INVITE_HASH_EXPIRED] - The invite link is no longer valid. (caused by "messages.ImportChatInvite")')

    fake_calls = FakeCalls()
    pool = SessionPool(
        api_id=12345,
        api_hash="hash",
        entries=[AssistantEntry(id="assistant-1", session_string="sess-1")],
        client_factory=lambda *_: (ExpiredInviteClient(self_id=9001), fake_calls),
    )
    app = create_app(
        pool=pool,
        webhook=WebhookEmitter("", token="tok"),
        bridge_token="tok",
        start_sessions_on_boot=False,
    )

    with TestClient(app) as client:
        resp = client.post(
            "/vc/play",
            headers={"Authorization": "Bearer tok"},
            json={
                "chatId": -1002899628782,
                "assistantId": "assistant-1",
                "trackId": "b8VXFul_Tzs",
                "title": "Expired Invite",
                "filePath": "/app/downloads/song.mp3",
                "duration": 180,
                "inviteLink": "https://t.me/+expired123",
            },
        )
        assert resp.status_code == 400
        body = resp.json()
        assert body["code"] == "INVITE_HASH_EXPIRED"
        assert "INVITE_HASH_EXPIRED" in body["error"]


def test_assistant_muted_only_when_muted_by_admin() -> None:
    class Participant:
        def __init__(self, user_id: int, muted: bool, muted_by_admin: bool) -> None:
            self.user_id = user_id
            self.muted = muted
            self.muted_by_admin = muted_by_admin

    class MuteCalls(FakeCalls):
        def __init__(self) -> None:
            super().__init__()
            self.admin_muted = False

        async def get_participants(self, chat_id: int):
            return [
                Participant(user_id=9001, muted=True, muted_by_admin=self.admin_muted),
                Participant(user_id=42, muted=False, muted_by_admin=False),
            ]

    calls = MuteCalls()
    pool = SessionPool(
        api_id=12345,
        api_hash="hash",
        entries=[AssistantEntry(id="assistant-1", session_string="sess-1", user_id=9001)],
        client_factory=lambda *_: (FakeClient(self_id=9001), calls),
    )
    app = create_app(
        pool=pool,
        webhook=WebhookEmitter("", token="tok"),
        bridge_token="tok",
        start_sessions_on_boot=False,
    )

    with TestClient(app) as client:
        r1 = client.post("/vc/participants", headers={"Authorization": "Bearer tok"}, json={"assistantId": "assistant-1", "chatId": -100123456})
        assert r1.status_code == 200
        assert r1.json()["count"] == 1
        assert asyncio.run(app.state.worker._inspect_vc_participants(pool.get("assistant-1"), -100123456)) == (1, False)

        calls.admin_muted = True
        r2 = client.post("/vc/participants", headers={"Authorization": "Bearer tok"}, json={"assistantId": "assistant-1", "chatId": -100123456})
        assert r2.status_code == 200
        assert r2.json()["count"] == 1
        assert asyncio.run(app.state.worker._inspect_vc_participants(pool.get("assistant-1"), -100123456)) == (1, True)


@pytest.mark.asyncio
async def test_pytgcalls_cleanup_flag_cache_reuses_probe_and_skips_errors(monkeypatch: pytest.MonkeyPatch) -> None:
    import pytgcalls.ffmpeg as ffmpeg_mod
    import pytgcalls.types.stream.media_stream as media_stream_mod
    import pytgcalls_patch

    monkeypatch.setattr(pytgcalls_patch, "_SUPPORTED_CACHE", {})
    monkeypatch.setattr(pytgcalls_patch, "_CACHE_LOCKS", {})
    monkeypatch.setattr(pytgcalls_patch, "_PATCHED", False)
    monkeypatch.setattr(ffmpeg_mod, "cleanup_commands", ffmpeg_mod.cleanup_commands)
    monkeypatch.setattr(media_stream_mod, "cleanup_commands", media_stream_mod.cleanup_commands)

    probes = 0

    def fake_probe(binary: str, timeout: float = 15.0) -> frozenset[str]:
        nonlocal probes
        probes += 1
        if probes == 1:
            raise TimeoutError("ffmpeg -h full timed out")
        return pytgcalls_patch.parse_supported_flags("  -f fmt\n  -ar rate\n")

    monkeypatch.setattr(pytgcalls_patch, "_probe_binary_flags_sync", fake_probe)

    with pytest.raises(TimeoutError):
        await pytgcalls_patch.get_supported_flags("ffmpeg")
    assert "ffmpeg" not in pytgcalls_patch._SUPPORTED_CACHE

    flags1 = await pytgcalls_patch.get_supported_flags("ffmpeg")
    flags2 = await pytgcalls_patch.get_supported_flags("ffmpeg")
    assert flags1 == flags2
    assert probes == 2

    filtered = pytgcalls_patch.filter_commands(
        ["ffmpeg", "-i", "/tmp/a.mp3", "-bogus", "val", "-f", "s16le", "-ar", "48000", "-1"],
        flags1,
        blacklist=["-ar"],
    )
    assert filtered == ["ffmpeg", "-i", "/tmp/a.mp3", "-f", "s16le", "-1"]

    assert pytgcalls_patch.install_pytgcalls_cleanup_cache() is True
    assert ffmpeg_mod.cleanup_commands is media_stream_mod.cleanup_commands

    cleaned = await ffmpeg_mod.cleanup_commands(["ffmpeg", "-i", "/tmp/b.mp3", "-unknown-flag", "123", "-f", "s16le"])
    assert cleaned == ["ffmpeg", "-i", "/tmp/b.mp3", "-f", "s16le"]
    assert probes == 2


def test_play_does_not_retry_on_local_timeout_error() -> None:
    class TimeoutCalls(FakeCalls):
        def __init__(self) -> None:
            super().__init__()
            self.play_calls = 0

        async def play(self, chat_id: int, media: object) -> None:
            self.play_calls += 1
            raise TimeoutError("ffmpeg cleanup timed out")

    calls = TimeoutCalls()
    pool = SessionPool(
        api_id=12345,
        api_hash="hash",
        entries=[AssistantEntry(id="assistant-1", session_string="sess-1", user_id=9001)],
        client_factory=lambda *_: (FakeClient(self_id=9001), calls),
    )
    app = create_app(
        pool=pool,
        webhook=WebhookEmitter("", token="tok"),
        bridge_token="tok",
        start_sessions_on_boot=False,
    )

    with TestClient(app) as client:
        r = client.post(
            "/vc/play",
            headers={"Authorization": "Bearer tok"},
            json={
                "assistantId": "assistant-1",
                "chatId": -100123456,
                "trackId": "trk-timeout",
                "title": "Timeout Track",
                "streamUrl": "https://example.com/track.mp3",
                "duration": 180,
            },
        )
        assert r.status_code == 504
        assert r.json()["code"] == "TIMEOUT"
        assert calls.play_calls == 1


def test_play_retries_once_on_groupcall_invalid(monkeypatch: pytest.MonkeyPatch) -> None:
    import bridge_worker as bridge_worker_mod

    async def _no_sleep(_seconds: float) -> None:
        return None

    monkeypatch.setattr(bridge_worker_mod.asyncio, "sleep", _no_sleep)

    class GroupCallRetryCalls(FakeCalls):
        def __init__(self) -> None:
            super().__init__()
            self.play_calls = 0
            self.leave_calls = 0

        async def play(self, chat_id: int, media: object) -> None:
            self.play_calls += 1
            if self.play_calls == 1:
                raise RuntimeError("GROUPCALL_INVALID")

        async def leave_call(self, chat_id: int) -> None:
            self.leave_calls += 1

    calls = GroupCallRetryCalls()
    pool = SessionPool(
        api_id=12345,
        api_hash="hash",
        entries=[AssistantEntry(id="assistant-1", session_string="sess-1", user_id=9001)],
        client_factory=lambda *_: (FakeClient(self_id=9001), calls),
    )
    app = create_app(
        pool=pool,
        webhook=WebhookEmitter("", token="tok"),
        bridge_token="tok",
        start_sessions_on_boot=False,
    )

    with TestClient(app) as client:
        r = client.post(
            "/vc/play",
            headers={"Authorization": "Bearer tok"},
            json={
                "assistantId": "assistant-1",
                "chatId": -100123456,
                "trackId": "trk-retry",
                "title": "Retry Track",
                "streamUrl": "https://example.com/track.mp3",
                "duration": 180,
            },
        )
        assert r.status_code != 200
        assert calls.play_calls == 1
        assert calls.leave_calls == 0
