"""Assistant session loading, ID normalization, and PyTgCalls client lifecycle."""

from __future__ import annotations

import asyncio
import logging
import os
import re
from dataclasses import dataclass, field
from typing import Any, Callable, Mapping

logger = logging.getLogger("vc-bridge.sessions")


@dataclass
class AssistantEntry:
    id: str
    session_string: str
    user_id: int = 0
    username: str = ""
    name: str = ""
    client: Any = None
    calls: Any = None
    started: bool = False
    lifecycle_uncertain: bool = False
    calls_stop_confirmed: bool = False
    client_stop_confirmed: bool = False
    _start_lock: asyncio.Lock | None = field(default=None, init=False, repr=False, compare=False)

    def start_lock(self) -> asyncio.Lock:
        if self._start_lock is None:
            self._start_lock = asyncio.Lock()
        return self._start_lock


def normalize_assistant_id(raw_id: str) -> str:
    """Normalizes assistant_1 / assistant-1 so Go and Python configs always match."""
    cleaned = raw_id.strip()
    if not cleaned:
        return ""
    return re.sub(r"^assistant_(\d+)$", r"assistant-\1", cleaned)


def _parse_entry(default_id: str, raw: str) -> AssistantEntry | None:
    raw = raw.strip()
    if not raw:
        return None
    if "|" not in raw:
        return AssistantEntry(id=default_id, session_string=raw)

    parts = [p.strip() for p in raw.split("|", 3)]
    if len(parts) == 2:
        aid = normalize_assistant_id(parts[0]) or default_id
        return AssistantEntry(id=aid, session_string=parts[1]) if parts[1] else None
    if len(parts) == 3:
        aid = normalize_assistant_id(parts[0]) or default_id
        uid = int(parts[1]) if parts[1].isdigit() else 0
        return AssistantEntry(id=aid, user_id=uid, session_string=parts[2]) if parts[2] else None
    aid = normalize_assistant_id(parts[0]) or default_id
    uid = int(parts[1]) if parts[1].isdigit() else 0
    uname = parts[2].lstrip("@")
    return AssistantEntry(id=aid, user_id=uid, username=uname, session_string=parts[3]) if parts[3] else None


def parse_sessions_from_env(env: Mapping[str, str] | None = None) -> list[AssistantEntry]:
    """Parses STRING_SESSION, STRING_SESSION2..10, and ASSISTANT_SESSIONS matching internal/config/vc.go."""
    source = env if env is not None else os.environ
    entries: list[AssistantEntry] = []
    seen_sessions: set[str] = set()
    seen_ids: set[str] = set()

    def add_entry(default_id: str, raw: str) -> None:
        parsed = _parse_entry(default_id, raw)
        if not parsed or not parsed.session_string:
            return
        if parsed.session_string in seen_sessions:
            return
        seen_sessions.add(parsed.session_string)

        aid = parsed.id
        suffix = 2
        while aid in seen_ids:
            aid = f"{default_id}-{suffix}"
            suffix += 1
        parsed.id = aid
        seen_ids.add(aid)
        entries.append(parsed)

    first = (source.get("STRING_SESSION") or "").strip()
    if first:
        add_entry("assistant-1", first)

    for idx in range(2, 11):
        val = (source.get(f"STRING_SESSION{idx}") or "").strip()
        if val:
            add_entry(f"assistant-{idx}", val)

    multi = (source.get("ASSISTANT_SESSIONS") or "").replace(",", "\n").replace(";", "\n")
    next_idx = len(entries) + 1
    for line in multi.splitlines():
        line = line.strip()
        if not line:
            continue
        add_entry(f"assistant-{next_idx}", line)
        next_idx += 1

    return entries


def _default_factory(api_id: int, api_hash: str, entry: AssistantEntry) -> tuple[Any, Any]:
    from pyrogram import Client  # type: ignore
    from pytgcalls import PyTgCalls  # type: ignore

    client = Client(
        name=f"crispy_{entry.id}",
        api_id=api_id,
        api_hash=api_hash,
        session_string=entry.session_string,
        in_memory=True,
        no_updates=False,
    )
    calls = PyTgCalls(client)
    return client, calls


class SessionPool:
    """Manages multiple PyTgCalls + MTProto assistant sessions."""

    def __init__(
        self,
        api_id: int = 0,
        api_hash: str = "",
        entries: list[AssistantEntry] | None = None,
        client_factory: Callable[[int, str, AssistantEntry], tuple[Any, Any]] | None = None,
    ) -> None:
        self.api_id = api_id
        self.api_hash = api_hash
        self._factory = client_factory or _default_factory
        self._entries: dict[str, AssistantEntry] = {}
        self._by_session: dict[str, AssistantEntry] = {}
        for entry in entries or []:
            self.register(entry)

    @classmethod
    def from_env(
        cls,
        env: Mapping[str, str] | None = None,
        client_factory: Callable[[int, str, AssistantEntry], tuple[Any, Any]] | None = None,
    ) -> "SessionPool":
        source = env if env is not None else os.environ
        raw_api_id = (source.get("API_ID") or "0").strip()
        api_id = int(raw_api_id) if raw_api_id.isdigit() else 0
        api_hash = (source.get("API_HASH") or "").strip()
        entries = parse_sessions_from_env(source)
        return cls(api_id=api_id, api_hash=api_hash, entries=entries, client_factory=client_factory)

    def register(self, entry: AssistantEntry) -> AssistantEntry:
        norm_id = normalize_assistant_id(entry.id) or entry.id
        entry.id = norm_id
        self._entries[norm_id] = entry
        if entry.session_string:
            self._by_session[entry.session_string] = entry
        return entry

    def get(self, assistant_id: str, session_string: str = "") -> AssistantEntry | None:
        norm = normalize_assistant_id(assistant_id)
        if norm and norm in self._entries:
            return self._entries[norm]
        if assistant_id and assistant_id in self._entries:
            return self._entries[assistant_id]
        if session_string and session_string in self._by_session:
            return self._by_session[session_string]
        if session_string:
            created = AssistantEntry(
                id=norm or f"assistant-{len(self._entries) + 1}",
                session_string=session_string,
            )
            return self.register(created)
        return None

    def all(self) -> list[AssistantEntry]:
        return list(self._entries.values())

    async def ensure_started(
        self,
        entry: AssistantEntry,
        on_calls_created: Callable[[AssistantEntry], None] | None = None,
    ) -> AssistantEntry:
        if entry.started and not entry.lifecycle_uncertain and entry.client is not None and entry.calls is not None:
            return entry

        async with entry.start_lock():
            if entry.lifecycle_uncertain:
                raise RuntimeError("assistant lifecycle cleanup pending")
            if entry.started and entry.client is not None and entry.calls is not None:
                return entry

            if entry.client is None or entry.calls is None:
                if not self.api_id or not self.api_hash:
                    raise RuntimeError("API_ID and API_HASH are required to start assistant sessions")
                entry.client, entry.calls = self._factory(self.api_id, self.api_hash, entry)
                if on_calls_created is not None:
                    on_calls_created(entry)

            if not entry.started:
                calls_starting = False
                entry.lifecycle_uncertain=True
                entry.client_stop_confirmed=False
                entry.calls_stop_confirmed=True
                try:
                    await entry.client.start()
                    if entry.user_id == 0 or not entry.username or not entry.name:
                        try:
                            me = await entry.client.get_me()
                            if entry.user_id == 0:
                                entry.user_id = int(getattr(me, "id", 0) or 0)
                            if not entry.username:
                                entry.username = str(getattr(me, "username", "") or "")
                            if not entry.name:
                                first = str(getattr(me, "first_name", "") or "").strip()
                                last = str(getattr(me, "last_name", "") or "").strip()
                                entry.name = " ".join(p for p in (first, last) if p)
                        except Exception as exc:  # pragma: no cover - defensive
                            logger.warning("Failed to fetch assistant self profile id=%s: %s", entry.id, exc)
                    calls_starting = True
                    entry.calls_stop_confirmed=False
                    await entry.calls.start()
                except BaseException:
                    # Both starts can fail after side effects. Preserve unknown
                    # lifecycle when either rollback cannot be confirmed.
                    await self._stop_components(entry)
                    raise
                entry.started = True
                entry.lifecycle_uncertain=False
                await self.warm_peer_cache(entry, limit=100)
        return entry

    async def warm_peer_cache(self, entry: AssistantEntry, target_chat_id: int = 0, limit: int = 200) -> bool:
        """Iterates dialogs so Kurigram/Pyrogram caches access_hash for supergroups/channels."""
        client = entry.client
        if client is None or not hasattr(client, "get_dialogs"):
            return False
        found = False
        try:
            dialogs = client.get_dialogs(limit=limit)
            if hasattr(dialogs, "__aiter__"):
                async for dialog in dialogs:
                    chat = getattr(dialog, "chat", None)
                    cid = int(getattr(chat, "id", 0) or 0)
                    if target_chat_id and cid == target_chat_id:
                        found = True
                        break
            elif dialogs is not None:
                for dialog in dialogs:
                    chat = getattr(dialog, "chat", None)
                    cid = int(getattr(chat, "id", 0) or 0)
                    if target_chat_id and cid == target_chat_id:
                        found = True
                        break
        except Exception as exc:
            logger.debug("Peer cache warm failed id=%s target_chat_id=%s: %s", entry.id, target_chat_id, exc)
        return found

    async def start_all(self, on_calls_created: Callable[[AssistantEntry], None] | None = None) -> None:
        for entry in list(self._entries.values()):
            try:
                await self.ensure_started(entry, on_calls_created=on_calls_created)
            except Exception as exc:
                logger.error("Failed starting assistant session id=%s: %s", entry.id, exc)

    async def _stop_components(self, entry: AssistantEntry) -> bool:
        entry.lifecycle_uncertain=True
        for attr, confirmed in (("calls","calls_stop_confirmed"),("client","client_stop_confirmed")):
            if getattr(entry,confirmed):
                continue
            component=getattr(entry,attr)
            stop=getattr(component,"stop",None)
            if not callable(stop):
                continue
            try:
                await asyncio.wait_for(stop(),timeout=4.0)
                setattr(entry,confirmed,True)
            except Exception:
                logger.warning("Assistant %s stop not confirmed id=%s",attr,entry.id)
        if entry.calls_stop_confirmed and entry.client_stop_confirmed:
            entry.started=False
            entry.lifecycle_uncertain=False
            return True
        return False

    async def stop_all(self) -> None:
        async def stop_one(entry):
            if not entry.started and not entry.lifecycle_uncertain:
                return True
            entry.lifecycle_uncertain=True
            try:
                async with asyncio.timeout(9.0):
                    async with entry.start_lock():
                        return await self._stop_components(entry)
            except TimeoutError:
                return False
        results=await asyncio.gather(*(stop_one(e) for e in list(self._entries.values())))
        if not all(results):
            raise RuntimeError("one or more assistant session stops unconfirmed")
