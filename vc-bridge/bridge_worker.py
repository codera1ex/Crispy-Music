"""PyTgCalls worker, Telegram error classifier, and Go webhook emitter."""

from __future__ import annotations

import asyncio
from contextvars import ContextVar
from functools import wraps
import inspect
import os
import logging
import re
import time
from dataclasses import dataclass, field
from typing import Any

import httpx

from session_pool import AssistantEntry, SessionPool

logger = logging.getLogger("vc-bridge.worker")

_FLOOD_RE = re.compile(r"(?:flood[_\s]?wait|retry[_\s]?after)[:_\s]+(\d+)", re.IGNORECASE)

_VERIFIED_RESTRICTION_CODES = (
    "USER_BANNED_IN_CHAT",
    "USER_BANNED_IN_CHANNEL",
    "PARTICIPANT_BANNED",
    "KICKED_FROM_CHAT",
    "USER_KICKED",
    "CHANNEL_PRIVATE",
    "CHAT_WRITE_FORBIDDEN",
    "CHAT_SEND_MEDIA_FORBIDDEN",
    "GROUPCALL_FORBIDDEN",
    "VOICECHAT_FORBIDDEN",
    "VOICE_MESSAGES_FORBIDDEN",
)


playback_fence: ContextVar[tuple[int, int, str] | None] = ContextVar("playback_fence", default=None)


def serialized_playback(fn):
    """Serialize mutations for a chat and reject superseded lease generations."""
    @wraps(fn)
    async def wrapped(self, *args, **kwargs):
        chat_id = int(args[0]["chatId"] if fn.__name__ == "play" else args[1])
        async with self._chat_lock(chat_id):
            fence = playback_fence.get()
            current = self._fences.get(chat_id)
            terminal = self._stopped_fences.get(chat_id)
            if current is not None:
                if fence is None or fence[:2] < current[:2] or (
                    fence[:2] == current[:2] and fence[2] != current[2]
                ):
                    logger.warning("STALE_PLAYBACK chat_id=%s op=%s current=%s incoming=%s", chat_id, fn.__name__, current[:2], fence[:2] if fence else None)
                    raise BridgeError("STALE_PLAYBACK", "playback ownership changed", status_code=409)
                if fn.__name__ != "play" and fence != current:
                    raise BridgeError("STALE_PLAYBACK", "playback ownership changed", status_code=409)
                if fn.__name__ == "play" and fence != current and (
                    terminal is None or terminal[0] != current
                ):
                    raise BridgeError("STOP_UNCONFIRMED", "previous fenced transport exit not confirmed", status_code=503)
            elif fence is not None and fn.__name__ != "play":
                raise BridgeError("STALE_PLAYBACK", "playback ownership is unknown", status_code=409)
            if terminal is not None and fence == terminal[0]:
                if fn.__name__ == "stop" and args[0] == terminal[1]:
                    return {"ok": True, "operation": "stop", "alreadyStopped": True,
                            "assistantId": args[0], "chatId": chat_id,
                            "playbackVersion": fence[0], "playbackGeneration": fence[1]}
                raise BridgeError("STALE_PLAYBACK", "fence already stopped", status_code=409)
            state = self.active_calls.get(chat_id)
            if fn.__name__ != "play" and state is not None and args[0] and args[0] != state.assistant_id:
                raise BridgeError("STALE_PLAYBACK", "assistant ownership changed", status_code=409)
            if state is not None and getattr(state,"transport_uncertain",False) and fn.__name__ not in ("stop", "leave"):
                raise BridgeError("STOP_UNCONFIRMED", "previous transport cleanup pending", status_code=503)
            if fn.__name__ == "play" and fence is not None:
                self._fences[chat_id] = fence
            # Retain attempted fence on all ambiguous mutations. Only an
            # affirmative stop for this fence releases transport ownership.
            result=await fn(self,*args,**kwargs)
            if isinstance(result,dict) and result.get("ok") is True:
                result["operation"]=fn.__name__
                if fence is not None:
                    result["playbackVersion"]=fence[0]
                    result["playbackGeneration"]=fence[1]
                    if fn.__name__ == "stop":
                        self._stopped_fences[chat_id] = (fence, args[0])
            return result
    return wrapped


class BridgeError(Exception):
    """Structured error matching internal/assistant/classifier.go BridgeError."""

    def __init__(
        self,
        code: str,
        message: str,
        status_code: int = 500,
        retry_after: int = 0,
        group_restricted: bool = False,
    ) -> None:
        super().__init__(message)
        self.code = code
        self.message = message
        self.status_code = status_code
        self.retry_after = retry_after
        self.group_restricted = group_restricted

    def to_payload(self) -> dict[str, Any]:
        payload: dict[str, Any] = {
            "code": self.code,
            "error": self.message,
            "message": self.message,
        }
        if self.retry_after > 0:
            payload["retryAfter"] = self.retry_after
        if self.group_restricted:
            payload["groupRestricted"] = True
        return payload


_PEER_CACHE_MISS_TOKENS = (
    "PEER_ID_INVALID",
    "CHANNEL_INVALID",
    "ID NOT FOUND",
    "PEER NOT FOUND",
)

_CHANNEL_UNREACHABLE_CODES = (
    "CHANNEL_INVALID",
    "PEER_ID_INVALID",
    "CHAT_ID_INVALID",
    "USER_NOT_PARTICIPANT",
    "INVITE_HASH_EXPIRED",
    "INVITE_HASH_INVALID",
)


def _is_peer_cache_miss(exc: Exception) -> bool:
    if isinstance(exc, KeyError):
        return True
    upper = f"{type(exc).__name__} {exc}".upper()
    return any(tok in upper for tok in _PEER_CACHE_MISS_TOKENS)


def _is_not_in_call_error(exc: Exception) -> bool:
    upper = f"{type(exc).__name__} {exc}".upper()
    return any(tok in upper for tok in ("NOTINCALL", "NOT_IN_CALL", "NOT IN A CALL", "NOT IN CALL"))


def classify_telegram_error(exc: Exception) -> BridgeError:
    """Maps MTProto/PyTgCalls/network exceptions into structured BridgeError codes."""
    if isinstance(exc, BridgeError):
        return exc

    if isinstance(exc, (asyncio.TimeoutError, TimeoutError)):
        return BridgeError("TIMEOUT", str(exc) or "request timed out", status_code=504)
    if isinstance(exc, (ConnectionError, OSError, httpx.TimeoutException, httpx.TransportError)):
        return BridgeError("NETWORK_ERROR", str(exc) or "network transport error", status_code=503)

    cls_name = type(exc).__name__.upper()
    raw_msg = str(exc) or type(exc).__name__
    msg = f"{type(exc).__name__}: {raw_msg}" if raw_msg != type(exc).__name__ else raw_msg
    upper_msg = msg.upper()

    retry_after = int(getattr(exc, "value", 0) or getattr(exc, "x", 0) or 0)
    if retry_after <= 0:
        if m := _FLOOD_RE.search(msg):
            retry_after = int(m.group(1))
    if "FLOOD" in cls_name or "FLOOD_WAIT" in upper_msg or retry_after > 0:
        return BridgeError(
            "FLOOD_WAIT",
            msg,
            status_code=429,
            retry_after=max(1, retry_after),
        )

    for code in _VERIFIED_RESTRICTION_CODES:
        compact = code.replace("_", "")
        if code in upper_msg or compact in cls_name:
            return BridgeError(code, msg, status_code=403, group_restricted=True)

    if any(tok in upper_msg for tok in ("TIMEOUT", "TIMED OUT", "TEMPORARILY UNAVAILABLE", "RPC_CALL_FAIL", "INTERNAL_SERVER_ERROR")):
        return BridgeError("TIMEOUT", msg, status_code=504)

    for code in _CHANNEL_UNREACHABLE_CODES:
        compact = code.replace("_", "")
        if code in upper_msg or compact in cls_name:
            status = 403 if code == "USER_NOT_PARTICIPANT" else 400
            return BridgeError(code, msg, status_code=status, group_restricted=False)

    return BridgeError(cls_name or "BRIDGE_ERROR", msg, status_code=400, group_restricted=False)


@dataclass
class ActiveCallState:
    chat_id: int
    assistant_id: str
    track_id: str
    title: str
    source: str
    duration: int = 0
    paused: bool = False
    muted: bool = False
    started_at: float = field(default_factory=time.monotonic)
    fence: tuple[int, int, str] | None = None
    end_not_before: float = 0.0
    transport_uncertain: bool = False


class WebhookEmitter:
    """Posts asynchronous VC lifecycle events to the Go bot `/api/vc/events` endpoint."""

    def __init__(self, callback_url: str, token: str = "", http_client: httpx.AsyncClient | None = None) -> None:
        self.callback_url = callback_url.strip()
        self.token = token.strip()
        self._owns_client = http_client is None
        self._emit_sem = asyncio.Semaphore(32)
        self._client = http_client or httpx.AsyncClient(
            timeout=httpx.Timeout(4.0, connect=1.5),
            limits=httpx.Limits(max_connections=64, max_keepalive_connections=32, keepalive_expiry=30.0),
        )

    async def close(self) -> None:
        if self._owns_client:
            await self._client.aclose()

    async def emit(self, event_type: str, chat_id: int, **fields: Any) -> bool:
        if not self.callback_url:
            return False
        payload: dict[str, Any] = {"type": event_type, "chatId": chat_id}
        payload.update({k: v for k, v in fields.items() if v is not None})
        headers: dict[str, str] = {"Content-Type": "application/json"}
        if self.token:
            headers["Authorization"] = f"Bearer {self.token}"
        try:
            async with self._emit_sem:
                # The initial participant event can arrive before the Go lease commits.
                # Retry only an explicitly ignored event, with a bounded delay.
                for delay in (0.0, 0.2, 0.5, 1.0):
                    if delay:
                        await asyncio.sleep(delay)
                    resp = await self._client.post(self.callback_url, json=payload, headers=headers)
                    resp.raise_for_status()
                    try:
                        body=resp.json()
                    except ValueError:
                        return False
                    if not isinstance(body,dict):
                        return False
                    if body.get("ignored") is True:
                        continue
                    return body.get("ok") is True
                return False
        except Exception as exc:
            logger.warning("Failed delivering webhook event=%s chat_id=%s: %s", event_type, chat_id, exc)
            return False

    async def emit_participants(self, chat_id: int, assistant_id: str, count: int, assistant_muted: bool | None = None,
                                fence: tuple[int, int, str] | None = None) -> bool:
        fields = {} if fence is None else {
            "playbackVersion": fence[0], "playbackGeneration": fence[1], "playbackLease": fence[2],
        }
        return await self.emit(
            "participants",
            chat_id,
            assistantId=assistant_id,
            participantCount=max(0, count),
            assistantMuted=assistant_muted,
            **fields,
        )

    async def emit_track_end(self, chat_id: int, assistant_id: str, track_id: str) -> bool:
        return await self.emit("track_end", chat_id, assistantId=assistant_id, trackId=track_id)

    async def emit_error(self, chat_id: int, assistant_id: str, code: str, error: str, track_id: str = "") -> bool:
        return await self.emit("error", chat_id, assistantId=assistant_id, trackId=track_id, code=code, error=error)


def _build_media_stream(source: str, position_sec: float = 0.0) -> Any:
    af_filter = os.getenv("VC_FFMPEG_AF", "").strip()
    parts: list[str] = []
    if source.startswith(("http://", "https://")):
        parts.append("-reconnect 1 -reconnect_streamed 1 -reconnect_delay_max 5")
    if position_sec > 0:
        parts.append(f"-ss {int(position_sec)}")
    if af_filter:
        parts.append(f"-af {af_filter}")
    ffmpeg_params = " ".join(parts) if parts else None
    try:
        from pytgcalls.types import AudioQuality, MediaStream  # type: ignore

        kwargs: dict[str, Any] = {
            "audio_parameters": AudioQuality.HIGH,
            "video_flags": MediaStream.Flags.IGNORE,
        }
        if ffmpeg_params:
            kwargs["ffmpeg_parameters"] = ffmpeg_params
        return MediaStream(source, **kwargs)
    except ImportError:
        return {"source": source, "positionSec": position_sec, "ffmpeg_parameters": ffmpeg_params}


async def _call_maybe_async(fn: Any, *args: Any, **kwargs: Any) -> Any:
    res = fn(*args, **kwargs)
    if inspect.isawaitable(res):
        return await res
    return res


class BridgeWorker:
    """Coordinates PyTgCalls playback operations and event callbacks."""

    def __init__(self, pool: SessionPool, webhook: WebhookEmitter) -> None:
        self.pool = pool
        self.webhook = webhook
        self.active_calls: dict[int, ActiveCallState] = {}
        self._hooked_assistants: set[str] = set()
        self._verified_chats: set[tuple[str, int]] = set()
        self._locks: dict[int, asyncio.Lock] = {}
        self._fences: dict[int, tuple[int, int, str]] = {}
        self._stopped_fences: dict[int, tuple[tuple[int, int, str], str]] = {}

    def _chat_lock(self, chat_id: int) -> asyncio.Lock:
        return self._locks.setdefault(chat_id, asyncio.Lock())

    def attach_handlers(self, entry: AssistantEntry) -> None:
        if entry.id in self._hooked_assistants or entry.calls is None:
            return
        if not hasattr(entry.calls, "on_update"):
            return
        self._hooked_assistants.add(entry.id)

        @entry.calls.on_update()
        async def _on_update(_client: Any, update: Any) -> None:
            await self._handle_pytgcalls_update(entry, update)

    async def _handle_pytgcalls_update(self, entry: AssistantEntry, update: Any) -> None:
        chat_id = int(getattr(update, "chat_id", 0) or 0)
        if chat_id == 0:
            return
        cls_name = type(update).__name__
        logger.info("[VCUpdate] chat_id=%s session_id=%s update=%s", chat_id, entry.id, cls_name)
        if "StreamEnded" in cls_name or "StreamAudioEnded" in cls_name:
            # PyTgCalls does not carry the originating playback generation in
            # these updates. A late end of A must not be relabeled as end of B.
            # The Go owned timer handles known-duration tracks; unknown-duration
            # transport completion requires an independently correlated signal.
            logger.info("Uncorrelated stream end ignored chat_id=%s session_id=%s", chat_id, entry.id)
            return

        if "Participant" in cls_name or "GroupCall" in cls_name:
            try:
                state = self.active_calls.get(chat_id)
                if state is None or state.assistant_id != entry.id or state.transport_uncertain:
                    return
                count, assistant_muted = await self._inspect_vc_participants(entry, chat_id)
                if self.active_calls.get(chat_id) is state:
                    await self.webhook.emit_participants(chat_id, entry.id, count, assistant_muted=assistant_muted, fence=state.fence)
            except Exception as exc:
                logger.debug("Unable to refresh participant count chat_id=%s: %s", chat_id, exc)

    def _resolve_entry(self, assistant_id: str, session_string: str = "") -> AssistantEntry:
        entry = self.pool.get(assistant_id, session_string=session_string)
        if entry is None:
            raise BridgeError("ASSISTANT_NOT_FOUND", f"assistant '{assistant_id}' is not configured", status_code=404)
        return entry

    async def _inspect_vc_participants(self, entry: AssistantEntry, chat_id: int) -> tuple[int, bool | None]:
        if entry.calls is None or not callable(getattr(entry.calls,"get_participants",None)):
            raise BridgeError("PARTICIPANTS_UNAVAILABLE","participant observation unavailable",status_code=503)
        participants = await _call_maybe_async(entry.calls.get_participants, chat_id)
        if participants is None:
            raise BridgeError("PARTICIPANTS_UNAVAILABLE","participant observation unknown",status_code=503)
        if not participants:
            return 0,None
        count = 0
        assistant_muted: bool | None = None
        for p in participants:
            pid = int(getattr(p, "user_id", 0) or getattr(p, "peer_id", 0) or 0)
            if entry.user_id and pid == entry.user_id:
                assistant_muted = bool(getattr(p, "muted_by_admin", False))
                continue
            count += 1
        return count, assistant_muted

    async def _count_human_participants(self, entry: AssistantEntry, chat_id: int) -> int:
        count, _ = await self._inspect_vc_participants(entry, chat_id)
        return count

    async def _resolve_and_get_chat(self, entry: AssistantEntry, chat_id: int) -> None:
        if entry.client is None:
            return
        if hasattr(entry.client, "resolve_peer"):
            await entry.client.resolve_peer(chat_id)
        await entry.client.get_chat(chat_id)

    async def _resolve_after_join(self, entry: AssistantEntry, chat_id: int) -> None:
        if entry.client is None:
            return
        last_exc: Exception | None = None
        for delay in (0.2, 0.4, 0.8):
            try:
                if hasattr(entry.client, "resolve_peer"):
                    await entry.client.resolve_peer(chat_id)
                else:
                    await entry.client.get_chat(chat_id)
                return
            except Exception as exc:
                upper = f"{type(exc).__name__} {exc}".upper()
                if "INVITE_HASH_EXPIRED" in upper or "INVITE_HASH_INVALID" in upper:
                    raise
                if "CHANNEL_INVALID" not in upper and "PEER_ID_INVALID" not in upper:
                    raise
                last_exc = exc
                await asyncio.sleep(delay)
        if last_exc is not None:
            raise last_exc

    async def _ensure_group_joined(
        self,
        entry: AssistantEntry,
        chat_id: int,
        invite_link: str = "",
        force_invite: bool = False,
    ) -> None:
        if entry.client is None:
            return
        cache_key = (entry.id, chat_id)
        if not force_invite and cache_key in self._verified_chats:
            logger.info("[VCJoin] Assistant already verified in chat_id=%s session_id=%s", chat_id, entry.id)
            return
        if not force_invite:
            try:
                await self._resolve_and_get_chat(entry, chat_id)
                self._verified_chats.add(cache_key)
                logger.info("[VCJoin] Assistant already in chat_id=%s session_id=%s (resolved without invite)", chat_id, entry.id)
                return
            except Exception as exc:
                last_err: Exception = exc
                if _is_peer_cache_miss(exc):
                    logger.info(
                        "[VCJoin] Peer cache miss for chat_id=%s session_id=%s (%s); warming dialogs cache",
                        chat_id,
                        entry.id,
                        exc,
                    )
                    await self.pool.warm_peer_cache(entry, target_chat_id=chat_id, limit=500)
                    try:
                        await self._resolve_and_get_chat(entry, chat_id)
                        self._verified_chats.add(cache_key)
                        logger.info("[VCJoin] Assistant resolved chat_id=%s session_id=%s after dialog warm", chat_id, entry.id)
                        return
                    except Exception as retry_exc:
                        last_err = retry_exc
        else:
            last_err = BridgeError("USER_NOT_PARTICIPANT", f"assistant not participant in {chat_id}", status_code=400)

        if invite_link:
            joined_chat: Any = None
            already_participant = False
            try:
                joined_chat = await entry.client.join_chat(invite_link)
                logger.info("[VCJoin] Assistant joined chat_id=%s session_id=%s via invite link", chat_id, entry.id)
            except Exception as join_exc:
                if "USER_ALREADY_PARTICIPANT" in str(join_exc).upper():
                    already_participant = True
                    logger.info("[VCJoin] Assistant already participant in chat_id=%s session_id=%s", chat_id, entry.id)
                else:
                    classified = classify_telegram_error(join_exc)
                    logger.warning(
                        "[VCJoin] Failed joining chat_id=%s session_id=%s via invite: code=%s error=%s",
                        chat_id,
                        entry.id,
                        classified.code,
                        classified.message,
                    )
                    raise classified from join_exc

            joined_id = int(getattr(joined_chat, "id", 0) or 0) if joined_chat is not None else 0
            if joined_id == chat_id or (joined_chat is not None and not already_participant):
                try:
                    if hasattr(entry.client, "resolve_peer"):
                        await entry.client.resolve_peer(chat_id)
                except Exception:
                    pass
                self._verified_chats.add(cache_key)
                return

            try:
                await self._resolve_after_join(entry, chat_id)
                self._verified_chats.add(cache_key)
                return
            except Exception as post_join_exc:
                last_err = post_join_exc

        classified = classify_telegram_error(last_err)
        if classified.code in ("CHANNEL_INVALID", "PEER_ID_INVALID"):
            classified = BridgeError(
                classified.code,
                (
                    f"assistant session '{entry.id}' cannot resolve chat {chat_id} "
                    f"(may not be a member of this group or lacks access_hash/invite access): {classified.message}"
                ),
                status_code=400,
                group_restricted=False,
            )
        logger.error(
            "[VCJoin] Group access failed chat_id=%s session_id=%s: code=%s error=%s",
            chat_id,
            entry.id,
            classified.code,
            classified.message,
        )
        raise classified from last_err

    @serialized_playback
    async def play(self, req: dict[str, Any]) -> dict[str, Any]:
        chat_id = int(req["chatId"])
        assistant_id = str(req.get("assistantId") or "")
        session_string = str(req.get("sessionString") or "")
        source = str(req.get("filePath") or req.get("streamUrl") or "").strip()
        if not source:
            raise BridgeError("INVALID_SOURCE", "filePath or streamUrl is required", status_code=400)

        entry = self._resolve_entry(assistant_id, session_string=session_string)
        invite_link = str(req.get("inviteLink") or req.get("chat_invite_link") or req.get("invite_link") or "").strip()
        t_start = time.monotonic()
        t_play_ms = 0.0
        new_state = None
        try:
            await self.pool.ensure_started(entry, on_calls_created=self.attach_handlers)
            await self._ensure_group_joined(entry, chat_id, invite_link)

            if not source.startswith(("http://", "https://")) and os.path.exists(source):
                source = os.path.abspath(source)
            pos = float(req.get("positionSec") or 0.0)
            media = _build_media_stream(source, position_sec=pos)
            self.active_calls[chat_id] = ActiveCallState(
                chat_id=chat_id,
                assistant_id=entry.id,
                track_id=str(req.get("trackId") or ""),
                title=str(req.get("title") or ""),
                source=source,
                duration=int(req.get("duration") or 0),
                paused=False,
                transport_uncertain=True,
                started_at=time.monotonic(),
                fence=playback_fence.get(),
                end_not_before=time.monotonic() + max(0.0, float(req.get("duration") or 0) - pos - 1.0)
                if int(req.get("duration") or 0) > 0 else 0.0,
            )
            new_state = self.active_calls[chat_id]
            t_calls = time.monotonic()
            # One requested transport start. No retry through a different
            # access path or while a previous leave is unconfirmed.
            await _call_maybe_async(entry.calls.play, chat_id, media)
            t_play_ms = (time.monotonic() - t_calls) * 1000.0
        except BaseException as exc:
            state = self.active_calls.get(chat_id)
            if state is not None:
                state.transport_uncertain = True
                state.fence = playback_fence.get()
            # Keep state and fence for explicit stop/reconciliation, even if
            # the transport operation timed out or was canceled.
            if isinstance(exc, asyncio.CancelledError):
                raise
            if isinstance(exc, BridgeError):
                raise
            raise classify_telegram_error(exc) from exc

        if chat_id in self.active_calls:
            self.active_calls[chat_id].started_at = time.monotonic()
            self.active_calls[chat_id].transport_uncertain = False

        total_ms = (time.monotonic() - t_start) * 1000.0
        logger.info(
            "[VCTiming] chat_id=%s session_id=%s track_id=%s total_ms=%.1f calls_play_ms=%.1f",
            chat_id,
            entry.id,
            req.get("trackId") or "",
            total_ms,
            t_play_ms,
        )

        async def _emit_participants_bg() -> None:
            try:
                state = self.active_calls.get(chat_id)
                if state is None or state.assistant_id != entry.id or state.transport_uncertain or state.fence != playback_fence.get():
                    return
                count, assistant_muted = await self._inspect_vc_participants(entry, chat_id)
                if self.active_calls.get(chat_id) is state:
                    await self.webhook.emit_participants(chat_id, entry.id, count, assistant_muted=assistant_muted, fence=state.fence)
            except Exception:
                pass

        asyncio.create_task(_emit_participants_bg())

        return {"ok": True, "assistantId": entry.id, "chatId": chat_id,"trackId":str(req.get("trackId") or "")}

    @serialized_playback
    async def pause(self, assistant_id: str, chat_id: int) -> dict[str, Any]:
        entry = self._resolve_entry(assistant_id)
        try:
            await self.pool.ensure_started(entry, on_calls_created=self.attach_handlers)
            fn = getattr(entry.calls, "pause_stream", None) or getattr(entry.calls, "pause")
            await _call_maybe_async(fn, chat_id)
            if state := self.active_calls.get(chat_id):
                state.paused = True
            return {"ok": True,"assistantId":entry.id,"chatId":chat_id}
        except Exception as exc:
            raise classify_telegram_error(exc) from exc

    @serialized_playback
    async def resume(self, assistant_id: str, chat_id: int) -> dict[str, Any]:
        entry = self._resolve_entry(assistant_id)
        try:
            await self.pool.ensure_started(entry, on_calls_created=self.attach_handlers)
            fn = getattr(entry.calls, "resume_stream", None) or getattr(entry.calls, "resume")
            await _call_maybe_async(fn, chat_id)
            if state := self.active_calls.get(chat_id):
                state.paused = False
            return {"ok": True,"assistantId":entry.id,"chatId":chat_id}
        except Exception as exc:
            raise classify_telegram_error(exc) from exc

    @serialized_playback
    async def seek(self, assistant_id: str, chat_id: int, position_sec: float) -> dict[str, Any]:
        state = self.active_calls.get(chat_id)
        if state is None:
            raise BridgeError("NO_ACTIVE_STREAM", "no active stream to seek", status_code=404)
        entry = self._resolve_entry(assistant_id or state.assistant_id)
        try:
            await self.pool.ensure_started(entry, on_calls_created=self.attach_handlers)
            media = _build_media_stream(state.source, position_sec=max(0.0, position_sec))
            # Replacing a stream resets its transport pause state.
            pause = None
            if state.paused:
                pause = getattr(entry.calls, "pause_stream", None) or getattr(entry.calls, "pause",None)
                if not callable(pause):
                    raise BridgeError("PAUSE_UNSUPPORTED","cannot seek while preserving pause",status_code=503)
            was_paused=state.paused
            state.transport_uncertain=True
            state.paused=False
            await _call_maybe_async(entry.calls.play, chat_id, media)
            if pause is not None:
                try:
                    await _call_maybe_async(pause, chat_id)
                except Exception as pause_error:
                    # The replacement is already active; old paused state is no longer true.
                    state.paused = False
                    state.transport_uncertain = True
                    try:
                        await asyncio.wait_for(_call_maybe_async(entry.calls.leave_call, chat_id), timeout=4.0)
                    except Exception as stop_error:
                        if not _is_not_in_call_error(stop_error):
                            raise BridgeError("SEEK_STOP_UNCONFIRMED", "replacement transport stop unconfirmed", status_code=503) from pause_error
                    self.active_calls.pop(chat_id, None)
                    raise BridgeError("SEEK_STOPPED", "replacement stopped after pause failed", status_code=409) from pause_error
            state.paused=was_paused
            state.transport_uncertain=False
            state.started_at = time.monotonic()
            state.end_not_before = state.started_at + max(0.0, state.duration - position_sec - 1.0) if state.duration > 0 else 0.0
            return {"ok": True,"assistantId":entry.id,"chatId":chat_id}
        except BridgeError:
            raise
        except Exception as exc:
            raise classify_telegram_error(exc) from exc

    @serialized_playback
    async def stop(self, assistant_id: str, chat_id: int) -> dict[str, Any]:
        state = self.active_calls.get(chat_id)
        aid = assistant_id or (state.assistant_id if state else "")
        if not aid:
            raise BridgeError("STOP_UNCONFIRMED","assistant identity required",status_code=503)
        entry = self._resolve_entry(aid)
        if entry.calls is None or not entry.started:
            if state is not None or playback_fence.get() is not None:
                raise BridgeError("STOP_UNCONFIRMED", "call transport unavailable", status_code=503)
            return {"ok": True, "alreadyStopped": True,"assistantId":aid,"chatId":chat_id}
        try:
            await _call_maybe_async(entry.calls.leave_call, chat_id)
        except Exception as exc:
            if _is_not_in_call_error(exc):
                self.active_calls.pop(chat_id, None)
                return {"ok": True, "alreadyStopped": True,"assistantId":aid,"chatId":chat_id}
            if state is not None: state.transport_uncertain=True
            raise classify_telegram_error(exc) from exc
        self.active_calls.pop(chat_id, None)
        return {"ok": True,"assistantId":aid,"chatId":chat_id}

    async def leave(self, assistant_id: str, chat_id: int) -> dict[str, Any]:
        res = await self.stop(assistant_id, chat_id)
        if res.get("alreadyStopped"):
            return {**res,"alreadyLeft":True,"operation":"leave"}
        return {**res,"operation":"leave"}

    async def prepare(self, req: dict[str, Any]) -> dict[str, Any]:
        chat_id = int(req["chatId"])
        assistant_id = str(req.get("assistantId") or "")
        session_string = str(req.get("sessionString") or "")
        invite_link = str(req.get("inviteLink") or req.get("chat_invite_link") or req.get("invite_link") or "").strip()
        entry = self._resolve_entry(assistant_id, session_string=session_string)
        t0 = time.monotonic()
        try:
            await self.pool.ensure_started(entry, on_calls_created=self.attach_handlers)
            await self._ensure_group_joined(entry, chat_id, invite_link)
            elapsed_ms = (time.monotonic() - t0) * 1000.0
            logger.info("[VCPrepare] chat_id=%s session_id=%s ready_ms=%.1f", chat_id, entry.id, elapsed_ms)
            return {"ok": True, "assistantId": entry.id, "chatId": chat_id}
        except BridgeError:
            raise
        except Exception as exc:
            raise classify_telegram_error(exc) from exc

    async def recheck(self, assistant_id: str, chat_id: int, session_string: str = "") -> dict[str, Any]:
        entry = self._resolve_entry(assistant_id, session_string=session_string)
        try:
            await self.pool.ensure_started(entry, on_calls_created=self.attach_handlers)
            if entry.client is not None:
                await self._ensure_group_joined(entry, chat_id)
                if hasattr(entry.client, "get_chat_member"):
                    member = await entry.client.get_chat_member(chat_id, "me")
                    status_str = str(getattr(member, "status", "")).upper()
                    if "BANNED" in status_str or "KICKED" in status_str:
                        raise BridgeError("USER_BANNED_IN_CHAT", "assistant is banned in this chat", status_code=403, group_restricted=True)
            return {"ok": True, "assistantId": entry.id, "chatId": chat_id}
        except BridgeError as be:
            logger.warning("Recheck failed chat_id=%s session_id=%s code=%s error=%s", chat_id, entry.id, be.code, be.message)
            raise
        except Exception as exc:
            classified = classify_telegram_error(exc)
            logger.warning("Recheck failed chat_id=%s session_id=%s code=%s error=%s", chat_id, entry.id, classified.code, classified.message)
            raise classified from exc

    async def participant_count(self, assistant_id: str, chat_id: int) -> dict[str, int]:
        entry = self._resolve_entry(assistant_id)
        try:
            await self.pool.ensure_started(entry, on_calls_created=self.attach_handlers)
            count = await self._count_human_participants(entry, chat_id)
            return {"count":count,"assistantId":entry.id,"chatId":chat_id}
        except Exception as exc:
            raise classify_telegram_error(exc) from exc

    @serialized_playback
    async def unmute(self, assistant_id: str, chat_id: int) -> dict[str, Any]:
        state = self.active_calls.get(chat_id)
        aid = assistant_id or (state.assistant_id if state else "")
        if not aid:
            raise BridgeError("ASSISTANT_NOT_FOUND", "assistantId or active call required to unmute", status_code=404)
        entry = self._resolve_entry(aid)
        try:
            await self.pool.ensure_started(entry, on_calls_created=self.attach_handlers)
            unmute_fn = getattr(entry.calls, "unmute", None) or getattr(entry.calls, "unmute_stream", None)
            if not callable(unmute_fn):
                raise BridgeError("UNMUTE_UNSUPPORTED","transport unmute unavailable",status_code=503)
            await _call_maybe_async(unmute_fn,chat_id)
            if state is not None:
                state.muted = False
            return {"ok": True, "assistantId": entry.id, "chatId": chat_id, "muted": False}
        except BridgeError:
            raise
        except Exception as exc:
            raise classify_telegram_error(exc) from exc
