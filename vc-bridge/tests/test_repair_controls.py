"""Offline bridge regressions: no Telegram client, message, music or network."""
import asyncio
import pathlib
import sys
import unittest
from types import SimpleNamespace
from unittest.mock import AsyncMock, Mock, patch
sys.path.insert(0, str(pathlib.Path(__file__).resolve().parents[1]))
from bridge_worker import BridgeError, BridgeWorker, playback_fence

class RepairControls(unittest.IsolatedAsyncioTestCase):
    def setUp(self):
        self.calls = SimpleNamespace(play=AsyncMock(), pause_stream=AsyncMock(), leave_call=AsyncMock())
        self.entry = SimpleNamespace(id="fixture", started=True, calls=self.calls)
        self.w = BridgeWorker(SimpleNamespace(ensure_started=AsyncMock()), None)
        self.w._resolve_entry = Mock(return_value=self.entry)
        self.token = playback_fence.set((2, 3, "fixture-only-fence"))
        self.addCleanup(playback_fence.reset, self.token)
    def install(self,i):
        s=SimpleNamespace(assistant_id="fixture", source="fictional.pcm", duration=30, paused=True, transport_uncertain=False)
        self.w.active_calls[i] = s
        self.w._fences[i] = playback_fence.get()
        return s
    async def test_failed_stop_retains_ownership_for_retry(self):
        s=self.install(-1)
        self.calls.leave_call.side_effect=[TimeoutError(),None]
        with self.assertRaises(BridgeError):
            await self.w.stop("fixture",-1)
        self.assertIs(self.w.active_calls.get(-1),s)
        await self.w.stop("fixture",-1)
        self.assertNotIn(-1,self.w.active_calls)
    async def test_paused_seek_preserves_pause_for_separate_rooms(self):
        for count in (2,3,10,12,48):
            self.calls.pause_stream.reset_mock()
            ids=list(range(-count,0))
            for i in ids:self.install(i)
            with patch("bridge_worker._build_media_stream",return_value=object()):
                await asyncio.gather(*(self.w.seek("fixture",i,4) for i in ids))
            self.assertEqual(self.calls.pause_stream.await_count,count)
            self.assertTrue(all(self.w.active_calls[i].paused for i in ids))
    async def test_sol_failed_repause_retains_uncertain_transport(self):
        s=self.install(-1)
        self.calls.pause_stream.side_effect=TimeoutError("synthetic replacement pause failure")
        self.calls.leave_call.side_effect=[TimeoutError("synthetic stop failure"), None]
        with patch("bridge_worker._build_media_stream",return_value=object()):
            with self.assertRaises(BridgeError) as err:
                await self.w.seek("fixture",-1,4)
        self.assertEqual(err.exception.code,"SEEK_STOP_UNCONFIRMED")
        self.assertFalse(s.paused)
        self.assertTrue(s.transport_uncertain)
        with self.assertRaises(BridgeError):
            await self.w.resume("fixture",-1)
        await self.w.stop("fixture",-1)
        self.assertNotIn(-1,self.w.active_calls)
    async def test_sol_failed_repause_confirmed_exit(self):
        self.install(-2)
        self.calls.pause_stream.side_effect=TimeoutError("synthetic pause failure")
        with patch("bridge_worker._build_media_stream",return_value=object()):
            with self.assertRaises(BridgeError) as err:
                await self.w.seek("fixture",-2,4)
        self.assertEqual(err.exception.code,"SEEK_STOPPED")
        self.assertNotIn(-2,self.w.active_calls)
    async def test_rejected_control_logs_no_opaque_fence(self):
        self.install(-1)
        tok=playback_fence.set((2,2,"incoming-fixture"))
        try:
            with self.assertLogs("vc-bridge.worker",level="WARNING") as logged, self.assertRaises(BridgeError):
                await self.w.stop("fixture",-1)
        finally:playback_fence.reset(tok)
        for marker in ("fixture-only-fence","incoming-fixture"):
            self.assertNotIn(marker," ".join(logged.output))

    async def test_stopped_fence_cannot_resurrect_and_retry_is_exact(self):
        self.install(-1)
        ack=await self.w.stop("fixture",-1)
        self.assertTrue(ack["ok"])
        self.calls.leave_call.reset_mock()
        self.assertTrue((await self.w.stop("fixture",-1))["alreadyStopped"])
        self.assertEqual(self.calls.leave_call.await_count,0)
        with self.assertRaises(BridgeError):
            await self.w.stop("different",-1)
        with self.assertRaises(BridgeError):
            await self.w.play({"chatId":-1,"assistantId":"fixture","filePath":"fictional.pcm","trackId":"old"})
        self.assertEqual(self.calls.play.await_count,0)

if __name__=="__main__":unittest.main()

class SOLBridgeExtra(unittest.IsolatedAsyncioTestCase):
    async def test_unknown_participant_observation(self):
        w=BridgeWorker(SimpleNamespace(),None)
        with self.assertRaises(BridgeError):
            await w._inspect_vc_participants(SimpleNamespace(calls=None),-1)
        with self.assertRaises(BridgeError):
            await w._inspect_vc_participants(SimpleNamespace(calls=SimpleNamespace(get_participants=AsyncMock(return_value=None))),-1)
        self.assertEqual(await w._inspect_vc_participants(SimpleNamespace(calls=SimpleNamespace(get_participants=AsyncMock(return_value=[]))),-1),(0,None))
    async def test_stop_all_failed_lifecycle_stays_uncertain(self):
        from session_pool import AssistantEntry,SessionPool
        e=AssistantEntry(id="fixture",session_string="fictional",started=True,client=SimpleNamespace(stop=AsyncMock(side_effect=TimeoutError())),calls=SimpleNamespace(stop=AsyncMock(side_effect=TimeoutError())))
        pool=SessionPool(api_id=1,api_hash="fixture",entries=[e])
        with self.assertRaises(RuntimeError):
            await pool.stop_all()
        self.assertTrue(e.started);self.assertTrue(e.lifecycle_uncertain)
        with self.assertRaises(RuntimeError):
            await pool.ensure_started(e)
        e.calls.stop.side_effect=None;e.client.stop.side_effect=None
        await pool.stop_all();self.assertFalse(e.started);self.assertFalse(e.lifecycle_uncertain)
    async def test_terminal_ignored_ack_is_not_success(self):
        import httpx
        from bridge_worker import WebhookEmitter
        async with httpx.AsyncClient(transport=httpx.MockTransport(lambda req:httpx.Response(200,json={"ok":True,"ignored":True}))) as c:
            emitter=WebhookEmitter("http://fixture.invalid",http_client=c)
            with patch("bridge_worker.asyncio.sleep",new=AsyncMock()):
                self.assertFalse(await emitter.emit("track_end",-1,trackId="fictional"))
    async def test_unmute_missing_capability_and_pause_preserved(self):
        calls=SimpleNamespace(resume=AsyncMock())
        entry=SimpleNamespace(id="fixture",calls=calls)
        w=BridgeWorker(SimpleNamespace(ensure_started=AsyncMock()),None)
        w._resolve_entry=Mock(return_value=entry)
        state=SimpleNamespace(assistant_id="fixture",paused=True,muted=True,transport_uncertain=False)
        w.active_calls[-1]=state
        with self.assertRaises(BridgeError):
            await w.unmute("fixture",-1)
        self.assertTrue(state.paused);self.assertTrue(state.muted)
        calls.unmute=AsyncMock()
        await w.unmute("fixture",-1)
        self.assertTrue(state.paused);self.assertFalse(state.muted);calls.resume.assert_not_awaited()
