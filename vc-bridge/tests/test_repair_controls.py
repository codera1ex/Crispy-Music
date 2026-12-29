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
        s=SimpleNamespace(assistant_id="fixture", source="fictional.pcm", duration=30, paused=True)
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
    async def test_rejected_control_logs_no_opaque_fence(self):
        self.install(-1)
        tok=playback_fence.set((2,2,"incoming-fixture"))
        try:
            with self.assertLogs("vc-bridge.worker",level="WARNING") as logged, self.assertRaises(BridgeError):
                await self.w.stop("fixture",-1)
        finally:playback_fence.reset(tok)
        for marker in ("fixture-only-fence","incoming-fixture"):
            self.assertNotIn(marker," ".join(logged.output))

if __name__=="__main__":unittest.main()
