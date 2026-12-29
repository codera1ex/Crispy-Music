"""FastAPI entrypoint for the Crispy Music PyTgCalls VC Bridge sidecar."""

from __future__ import annotations

import hmac
import logging
import os
from contextlib import asynccontextmanager
from typing import Any

from fastapi import Depends, FastAPI, Header, HTTPException, Request
from fastapi.exceptions import RequestValidationError
from fastapi.responses import JSONResponse
from pydantic import BaseModel, Field

from bridge_worker import BridgeError, BridgeWorker, WebhookEmitter, playback_fence
from pytgcalls_patch import install_pytgcalls_cleanup_cache, prewarm_ffmpeg_flag_cache
from session_pool import SessionPool

logger = logging.getLogger("vc-bridge")
logging.basicConfig(level=os.getenv("LOG_LEVEL", "INFO").upper())


class PlayPayload(BaseModel):
    chatId: int
    assistantId: str = ""
    sessionString: str = ""
    trackId: str = ""
    title: str = ""
    filePath: str = ""
    streamUrl: str = ""
    duration: int = 0
    positionSec: float = 0.0
    inviteLink: str = ""
    invite_link: str = ""
    chat_invite_link: str = ""


class ChatActionPayload(BaseModel):
    assistantId: str = ""
    chatId: int


class SeekPayload(BaseModel):
    assistantId: str = ""
    chatId: int
    positionSec: float = Field(ge=0.0)


class RecheckPayload(BaseModel):
    assistantId: str = ""
    sessionString: str = ""
    chatId: int


class PreparePayload(BaseModel):
    assistantId: str = ""
    sessionString: str = ""
    chatId: int
    inviteLink: str = ""
    invite_link: str = ""
    chat_invite_link: str = ""


def create_app(
    pool: SessionPool | None = None,
    webhook: WebhookEmitter | None = None,
    bridge_token: str | None = None,
    start_sessions_on_boot: bool = True,
) -> FastAPI:
    token_value = (os.getenv("VC_BRIDGE_TOKEN", "") if bridge_token is None else bridge_token).strip()
    resolved_pool = pool or SessionPool.from_env()
    resolved_webhook = webhook or WebhookEmitter(
        callback_url=os.getenv("BOT_CALLBACK_URL", ""),
        token=token_value,
    )
    worker = BridgeWorker(pool=resolved_pool, webhook=resolved_webhook)

    @asynccontextmanager
    async def lifespan(_app: FastAPI):
        try:
            if start_sessions_on_boot:
                install_pytgcalls_cleanup_cache()
                await prewarm_ffmpeg_flag_cache()
                await resolved_pool.start_all(on_calls_created=worker.attach_handlers)
            yield
        finally:
            try:
                await resolved_pool.stop_all()
            finally:
                await resolved_webhook.close()

    app = FastAPI(title="Crispy Music VC Bridge", version="1.0.0", lifespan=lifespan)
    app.state.pool = resolved_pool
    app.state.webhook = resolved_webhook
    app.state.worker = worker

    @app.middleware("http")
    async def bind_playback_fence(request: Request, call_next):
        token = request.headers.get("X-Playback-Lease", "")
        version = request.headers.get("X-Playback-Version", "")
        generation = request.headers.get("X-Playback-Generation", "")
        fence = None
        if token or version or generation:
            try:
                fence = (int(version), int(generation), token)
                if not token or fence[0] <= 0 or fence[1] <= 0:
                    raise ValueError
            except ValueError:
                return JSONResponse(status_code=400, content={"error": "invalid playback fence"})
        marker = playback_fence.set(fence)
        try:
            return await call_next(request)
        finally:
            playback_fence.reset(marker)

    @app.exception_handler(BridgeError)
    async def _bridge_error_handler(request: Request, exc: BridgeError) -> JSONResponse:
        logger.warning(
            "BridgeError path=%s status=%d code=%s error=%s",
            request.url.path,
            exc.status_code,
            exc.code,
            exc.message,
        )
        return JSONResponse(status_code=exc.status_code, content=exc.to_payload())

    @app.exception_handler(RequestValidationError)
    async def _validation_error_handler(request: Request, exc: RequestValidationError) -> JSONResponse:
        detail = "; ".join(f"{'.'.join(str(p) for p in err.get('loc', []))}: {err.get('msg')}" for err in exc.errors())
        logger.warning("Validation error path=%s detail=%s", request.url.path, detail)
        return JSONResponse(
            status_code=400,
            content={
                "code": "INVALID_REQUEST",
                "error": detail or "invalid request payload",
                "message": detail or "invalid request payload",
            },
        )

    @app.exception_handler(Exception)
    async def _unhandled_error_handler(request: Request, exc: Exception) -> JSONResponse:
        msg = f"{type(exc).__name__}: {exc}"
        logger.exception("Unhandled error path=%s: %s", request.url.path, msg)
        return JSONResponse(
            status_code=500,
            content={
                "code": "INTERNAL_ERROR",
                "error": msg,
                "message": msg,
            },
        )

    def require_auth(authorization: str | None = Header(default=None)) -> None:
        if not token_value:
            raise HTTPException(status_code=503, detail="bridge authentication not configured")
        if not authorization or not authorization.startswith("Bearer "):
            raise HTTPException(status_code=401, detail="missing or invalid bearer token")
        supplied = authorization[len("Bearer "):].strip()
        if not hmac.compare_digest(supplied, token_value):
            raise HTTPException(status_code=401, detail="invalid bearer token")

    @app.get("/health")
    async def health(authorization: str | None = Header(default=None)) -> dict[str, Any]:
        if not authorization:
            return {"ok": True}
        require_auth(authorization)
        entries = resolved_pool.all()
        return {
            "ok": True,
            "assistants": len(entries),
            "started": sum(1 for a in entries if a.started and not a.lifecycle_uncertain),
            "sessions": [
                {
                    "id": a.id,
                    "userId": a.user_id,
                    "username": a.username,
                    "name": a.name,
                    "started": a.started and not a.lifecycle_uncertain,
                    "lifecycleUncertain":a.lifecycle_uncertain,
                }
                for a in entries
            ],
        }

    @app.post("/vc/play", dependencies=[Depends(require_auth)])
    @app.post("/play", dependencies=[Depends(require_auth)])
    async def play(payload: PlayPayload) -> dict[str, Any]:
        return await worker.play(payload.model_dump())

    @app.post("/vc/pause", dependencies=[Depends(require_auth)])
    @app.post("/pause", dependencies=[Depends(require_auth)])
    async def pause(payload: ChatActionPayload) -> dict[str, Any]:
        return await worker.pause(payload.assistantId, payload.chatId)

    @app.post("/vc/resume", dependencies=[Depends(require_auth)])
    @app.post("/resume", dependencies=[Depends(require_auth)])
    async def resume(payload: ChatActionPayload) -> dict[str, Any]:
        return await worker.resume(payload.assistantId, payload.chatId)

    @app.post("/vc/unmute", dependencies=[Depends(require_auth)])
    @app.post("/unmute", dependencies=[Depends(require_auth)])
    async def unmute(payload: ChatActionPayload) -> dict[str, Any]:
        return await worker.unmute(payload.assistantId, payload.chatId)

    @app.post("/vc/seek", dependencies=[Depends(require_auth)])
    @app.post("/seek", dependencies=[Depends(require_auth)])
    async def seek(payload: SeekPayload) -> dict[str, Any]:
        return await worker.seek(payload.assistantId, payload.chatId, payload.positionSec)

    @app.post("/vc/stop", dependencies=[Depends(require_auth)])
    @app.post("/stop", dependencies=[Depends(require_auth)])
    async def stop(payload: ChatActionPayload) -> dict[str, Any]:
        return await worker.stop(payload.assistantId, payload.chatId)

    @app.post("/vc/leave", dependencies=[Depends(require_auth)])
    @app.post("/leave", dependencies=[Depends(require_auth)])
    async def leave(payload: ChatActionPayload) -> dict[str, Any]:
        return await worker.leave(payload.assistantId, payload.chatId)

    @app.post("/vc/prepare", dependencies=[Depends(require_auth)])
    @app.post("/prepare", dependencies=[Depends(require_auth)])
    async def prepare(payload: PreparePayload) -> dict[str, Any]:
        return {**(await worker.prepare(payload.model_dump())),"operation":"prepare"}

    @app.post("/vc/check", dependencies=[Depends(require_auth)])
    @app.post("/recheck", dependencies=[Depends(require_auth)])
    async def recheck(payload: RecheckPayload) -> dict[str, Any]:
        return {**(await worker.recheck(payload.assistantId,payload.chatId,session_string=payload.sessionString)),"operation":"check"}

    @app.post("/vc/participants", dependencies=[Depends(require_auth)])
    async def participants(payload: ChatActionPayload) -> dict[str, Any]:
        return await worker.participant_count(payload.assistantId, payload.chatId)

    return app


app = create_app()
