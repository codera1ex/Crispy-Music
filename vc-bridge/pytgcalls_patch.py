"""Cache PyTgCalls `cleanup_commands` (`ffmpeg -h full`) flags per binary."""

from __future__ import annotations

import asyncio
import logging
import re
import subprocess
from typing import Iterable

logger = logging.getLogger("vc-bridge.patch")

_FLAG_RE = re.compile(r"(?m)^ *(--?\w[\w-]*(?:, *--?\w[\w-]*)*)")
_SUPPORTED_CACHE: dict[str, frozenset[str]] = {}
_CACHE_LOCKS: dict[str, asyncio.Lock] = {}
_PATCHED = False


def parse_supported_flags(help_output: str) -> frozenset[str]:
    supported: set[str] = {"-i"}
    for names in _FLAG_RE.findall(help_output):
        for name in names.split(","):
            flag = name.strip()
            if flag:
                supported.add(flag)
    return frozenset(supported)


def filter_commands(
    commands: list[str],
    supported: set[str] | frozenset[str],
    blacklist: Iterable[str] | None = None,
) -> list[str]:
    blocked = set(blacklist) if blacklist is not None else None
    new_commands: list[str] = []
    ignore_next = False

    def is_flag(arg: str) -> bool:
        return arg[0] == "-" and not arg[1:].replace(".", "", 1).isdigit()

    for v in commands:
        if len(v) > 0:
            if is_flag(v):
                ignore_next = (v not in supported) or (blocked is not None and v in blocked)

            if not ignore_next:
                new_commands.append(v)
            elif not is_flag(v):
                ignore_next = False
    return new_commands


def _probe_binary_flags_sync(binary: str, timeout: float = 15.0) -> frozenset[str]:
    res = subprocess.run(
        [binary, "-h", "full"],
        stdout=subprocess.PIPE,
        stderr=subprocess.PIPE,
        timeout=timeout,
        check=False,
    )
    output = res.stdout.decode("utf-8", errors="replace")
    return parse_supported_flags(output)


async def get_supported_flags(binary: str, timeout: float = 15.0) -> frozenset[str]:
    cached = _SUPPORTED_CACHE.get(binary)
    if cached is not None:
        return cached
    lock = _CACHE_LOCKS.setdefault(binary, asyncio.Lock())
    async with lock:
        cached = _SUPPORTED_CACHE.get(binary)
        if cached is not None:
            return cached
        flags = await asyncio.to_thread(_probe_binary_flags_sync, binary, timeout)
        if len(flags) > 1:
            _SUPPORTED_CACHE[binary] = flags
        return flags


def install_pytgcalls_cleanup_cache() -> bool:
    """Patch pytgcalls `cleanup_commands` references to reuse cached `-h full` flags."""
    global _PATCHED
    if _PATCHED:
        return True
    try:
        import pytgcalls.ffmpeg as ffmpeg_mod
    except Exception:
        return False

    orig_cleanup = getattr(ffmpeg_mod, "cleanup_commands", None)
    ffmpeg_error = getattr(ffmpeg_mod, "FFmpegError", RuntimeError)
    if orig_cleanup is None:
        return False

    async def cached_cleanup_commands(
        commands: list[str],
        process_name: str | None = None,
        blacklist: list[str] | None = None,
    ) -> list[str]:
        binary = process_name if process_name else (commands[0] if commands else "")
        if not binary:
            return await orig_cleanup(commands, process_name=process_name, blacklist=blacklist)
        try:
            supported = await get_supported_flags(binary)
        except FileNotFoundError as exc:
            label = commands[0] if commands else binary
            raise ffmpeg_error(f"{label} not installed") from exc
        if len(supported) <= 1:
            return await orig_cleanup(commands, process_name=process_name, blacklist=blacklist)
        return filter_commands(commands, supported, blacklist)

    ffmpeg_mod.cleanup_commands = cached_cleanup_commands
    for mod_name in ("pytgcalls.types.stream.media_stream", "pytgcalls.ytdlp"):
        try:
            mod = __import__(mod_name, fromlist=["cleanup_commands"])
            if hasattr(mod, "cleanup_commands"):
                setattr(mod, "cleanup_commands", cached_cleanup_commands)
        except Exception:
            pass

    _PATCHED = True
    logger.info("[VCPatch] Installed pytgcalls cleanup_commands flag cache")
    return True


async def prewarm_ffmpeg_flag_cache(binaries: tuple[str, ...] = ("ffmpeg", "ffprobe")) -> None:
    for binary in binaries:
        try:
            flags = await get_supported_flags(binary)
            logger.info("[VCPatch] Cached %d supported flags for %s", len(flags), binary)
        except Exception as exc:
            logger.warning("[VCPatch] Flag cache prewarm failed for %s: %s", binary, exc)
