// A single audio element follows the room clock. Local preferences never change room playback.
import {canControl, emit, notify, on, playbackPosition, preferences, safeURL, send, state} from './core.js';

export function createPlayback(audio) {
    let source = '';
    let activeTrackKey = '';
    let mediaAvailable = false;
    let hls = null;
    let hlsScript = null;
    let generation = 0;
    let retryTimer = null;
    let bufferingTimer = null;
    let retries = 0;
    let playPending = null;
    let lastSync = 0;
    let disposed = false;
    let observedTime = 0;
    let pendingSeek = null, pendingSeekTimer = null, pendingSeekRequestId = null;
    const bufferingStatuses = new Set(['Buffering…', 'Loading the track…']);

    function clearBuffering() {
        if (bufferingTimer) {
            clearTimeout(bufferingTimer);
            bufferingTimer = null;
        }
        if (bufferingStatuses.has(state.audioStatus) && !audio.seeking && audio.readyState >= 2) status('');
    }

    function delayBuffering(value, delay = 400) {
        if (bufferingTimer) clearTimeout(bufferingTimer);
        if (!readyToPlay()) return;
        bufferingTimer = setTimeout(() => {
            bufferingTimer = null;
            if (readyToPlay() && (audio.paused || audio.readyState < 3)) status(value);
        }, delay);
    }

    const savedVolume = Number(preferences.get('volume', 1));
    let userMuted = Boolean(preferences.get('music-muted', false));
    state.musicMuted = userMuted;
    audio.volume = Number.isFinite(savedVolume) ? Math.min(1, Math.max(0, savedVolume)) : 1;
    audio.muted = userMuted;

    function isMuted() {
        return userMuted || audio.muted;
    }

    function applyMuteState(muted, {persist = true, resumeIfPlaying = true} = {}) {
        userMuted = Boolean(muted);
        state.musicMuted = userMuted;
        audio.muted = userMuted;
        if (persist) preferences.set('music-muted', userMuted);
        if (userMuted) {
            if (bufferingTimer) {
                clearTimeout(bufferingTimer);
                bufferingTimer = null;
            }
            if (!audio.paused) audio.pause();
            if (state.room?.track && state.room.playback?.status === 'playing') status('Muted');
            emit('volume');
            return;
        }
        if (audio.volume === 0) {
            audio.volume = .7;
            if (persist) preferences.set('volume', audio.volume);
        }
        if (state.audioStatus === 'Muted') status('');
        emit('volume');
        if (resumeIfPlaying && state.joinedListening) synchronize();
    }

    function status(value) {
        if (state.audioStatus !== value) {
            state.audioStatus = value;
            emit('player-status');
        }
    }

    function clearPendingSeek() {
        pendingSeek = null;
        pendingSeekRequestId = null;
        clearTimeout(pendingSeekTimer);
        pendingSeekTimer = null;
    }

    function destroySource() {
        hls?.destroy();
        hls = null;
        clearTimeout(retryTimer);
        if (bufferingTimer) {
            clearTimeout(bufferingTimer);
            bufferingTimer = null;
        }
    }

    function loadHlsLibrary() {
        if (window.Hls) return Promise.resolve(window.Hls);
        if (!hlsScript) hlsScript = new Promise(resolve => {
            const script = document.createElement('script');
            script.src = 'https://cdn.jsdelivr.net/npm/hls.js@1/dist/hls.min.js';
            script.async = true;
            script.onload = () => resolve(window.Hls || null);
            script.onerror = () => {
                hlsScript = null;
                resolve(null);
            };
            document.head.append(script);
        });
        return hlsScript;
    }

    function readyToPlay() {
        if (state.room?.activeEngine === 'vc_assistant') return false;
        return !isMuted() && state.connection === 'connected' && state.permissions.userId && state.joinedListening && state.room?.playback.status === 'playing' && state.room?.track?.ready !== false && source && mediaAvailable && !disposed;
    }

    function play() {
        if (playPending) return playPending;
        if (isMuted() || !readyToPlay() || !audio.paused) return Promise.resolve();
        const currentGeneration = generation;
        // A join must wait for the attempt started by synchronize before revealing the room.
        const attempt = (async () => {
            try {
                await audio.play();
                if (currentGeneration === generation && !readyToPlay()) audio.pause();
            } catch (error) {
                if (currentGeneration !== generation) return;
                if (error.name === 'NotAllowedError') {
                    state.joinedListening = false;
                    state.audioBlocked = true;
                    status('');
                    emit('listening');
                } else if (error.name !== 'AbortError') status('This track couldn’t start. Tap Retry.');
            }
        })();
        playPending = attempt;
        attempt.then(() => {
            if (currentGeneration === generation && playPending === attempt) playPending = null;
        });
        return attempt;
    }

    function seekToRoom() {
        if (audio.readyState < 1 || audio.seeking || !source || pendingSeek !== null) return;
        const target = playbackPosition();
        const threshold = document.hidden ? 3.5 : 1.5;
        if (Math.abs(audio.currentTime - target) > threshold) {
            try {
                audio.currentTime = target;
            } catch { /* The stream may not be seekable until metadata arrives. */
            }
        }
    }

    function load(url) {
        destroySource();
        generation++;
        source = url;
        mediaAvailable = false;
        playPending = null;
        retries = 0;
        audio.pause();
        audio.removeAttribute('src');
        audio.load();
        audio.muted = userMuted;
        status(state.joinedListening ? (userMuted ? 'Muted' : 'Loading music…') : '');
        if (!url) {
            audio.removeAttribute('src');
            audio.load();
            audio.muted = userMuted;
            status('');
            return;
        }
        const parsed = new URL(url, location.origin);
        const isHls = /\.m3u8$/i.test(parsed.pathname) || /(?:format|type)=hls/i.test(parsed.search);
        if (isHls && !audio.canPlayType('application/vnd.apple.mpegurl')) {
            const currentGeneration = generation;
            loadHlsLibrary().then(Hls => {
                if (disposed || currentGeneration !== generation) return;
                if (!Hls?.isSupported()) {
                    status('This device can’t play this track.');
                    return;
                }
                mediaAvailable = true;
                hls = new Hls({enableWorker: true});
                hls.attachMedia(audio);
                hls.on(Hls.Events.MEDIA_ATTACHED, () => hls?.loadSource(url));
                hls.on(Hls.Events.MANIFEST_PARSED, () => {
                    seekToRoom();
                    play();
                });
                hls.on(Hls.Events.ERROR, (_, data) => {
                    if (!data.fatal) return;
                    if (retries++ < 2) {
                        if (data.type === Hls.ErrorTypes.NETWORK_ERROR) hls?.startLoad();
                        else if (data.type === Hls.ErrorTypes.MEDIA_ERROR) hls?.recoverMediaError();
                        else status('This track is unavailable. Tap Retry.');
                    } else status('This track is unavailable. Tap Retry.');
                });
            });
        } else {
            mediaAvailable = true;
            audio.src = url;
            audio.load();
            audio.muted = userMuted;
        }
    }

    function synchronize() {
        if (disposed) return;
        const vcLocked = state.room?.activeEngine === 'vc_assistant' && state.room?.vcSession?.active !== false && !state.room?.vcSession?.muted && !state.room?.vcSession?.banned && !state.room?.vcSession?.handoverPending;
        if (vcLocked) {
            activeTrackKey = '';
            if (source) load('');
            audio.pause();
            status('Playing in Voice Chat');
            return;
        }
        const track = state.room?.track;
        const baseUrl = track && track.ready !== false ? safeURL(track.audioUrl) : '';
        const trackKey = track ? `${track.id ?? ''}|${track.url ?? ''}|${baseUrl}` : '';
        let url = baseUrl;
        const parsed = baseUrl ? new URL(baseUrl) : null;
        if (parsed?.origin === location.origin && parsed.pathname === '/stream') {
            url = state.streamToken ? `${baseUrl}&session=${encodeURIComponent(state.streamToken)}` : source;
        }
        if (!track || track.ready === false || !baseUrl) {
            activeTrackKey = '';
            if (source) load('');
        } else if (trackKey !== activeTrackKey || !source) {
            activeTrackKey = trackKey;
            load(url);
        } else if (url && url !== source) {
            // Tokenized stream URLs rotate on reconnect even when the track is unchanged.
            // Reload through the normal path so the media element replaces its stale URL.
            load(url);
        }
        if (track?.ready === false) {
            status('Preparing the track…');
            return;
        }
        if (!track) {
            status('');
            return;
        }
        if (!state.joinedListening) {
            audio.pause();
            status('');
            return;
        }
        audio.muted = userMuted;
        if (isMuted()) {
            if (bufferingTimer) {
                clearTimeout(bufferingTimer);
                bufferingTimer = null;
            }
            if (!audio.paused) audio.pause();
            if (state.room.playback?.status === 'playing') status('Muted');
            else status('Paused');
            emit('progress', pendingSeek ?? playbackPosition());
            return;
        }
        const roomPlaying = state.room.playback?.status === 'playing';
        const transportAlive = state.connection === 'connected' || state.connection === 'reconnecting' || state.connection === 'connecting';
        const canKeepPlaying = roomPlaying && transportAlive && state.permissions.userId && track.ready !== false && source && mediaAvailable;
        if (canKeepPlaying) {
            seekToRoom();
            if (state.connection === 'connected') play();
        } else {
            if (bufferingTimer) {
                clearTimeout(bufferingTimer);
                bufferingTimer = null;
            }
            if (!roomPlaying || state.connection === 'closed') audio.pause();
            if (!roomPlaying) status('Paused');
        }
        emit('progress', pendingSeek ?? playbackPosition());
    }

    async function join({unmute = false} = {}) {
        if (disposed || state.stopped || state.connection !== 'connected' || !state.permissions.userId) return;
        state.joinedListening = true;
        state.audioBlocked = false;
        if (unmute && isMuted()) {
            applyMuteState(false, {persist: true, resumeIfPlaying: false});
        }
        if (state.room?.track) {
            synchronize();
            if (!isMuted()) await play();
        }
        emit('listening');
    }

    function tick() {
        if (disposed) return;
        if (Date.now() - lastSync > 3000) {
            lastSync = Date.now();
            if (readyToPlay()) {
                seekToRoom();
                play();
            }
        }
        emit('progress', pendingSeek ?? playbackPosition());
        if (state.sleepUntil && Date.now() >= state.sleepUntil) {
            state.sleepUntil = 0;
            state.joinedListening = false;
            audio.pause();
            emit('sleep-expired');
            emit('listening');
            notify('Sleep timer finished. Music stopped on this device.');
        }
        emit('tick');
    }

    const clock = setInterval(tick, 250);
    audio.addEventListener('loadedmetadata', synchronize);
    audio.addEventListener('canplay', () => {
        clearBuffering();
        seekToRoom();
        play();
    });
    audio.addEventListener('seeked', () => {
        observedTime = audio.currentTime;
        clearBuffering();
        play();
    });
    audio.addEventListener('timeupdate', () => {
        if (!audio.paused && Math.abs(audio.currentTime - observedTime) > .05) clearBuffering();
        observedTime = audio.currentTime;
    });
    audio.addEventListener('playing', () => {
        clearBuffering();
        status('');
    });
    audio.addEventListener('waiting', () => {
        if (readyToPlay()) delayBuffering('Buffering…');
    });
    audio.addEventListener('stalled', () => {
        if (readyToPlay() && audio.readyState < 3 && !audio.seeking) delayBuffering('Loading the track…');
    });
    audio.addEventListener('ended', () => {
        // Track transitions belong to the server timer. Client-ended events must not race it.
        status('Waiting for the next track…');
    });
    audio.addEventListener('error', () => {
        if (!source || !mediaAvailable || disposed) return;
        status('This track is unavailable. Tap Retry.');
        if (retries++ < 2) {
            const currentGeneration = generation;
            retryTimer = setTimeout(() => {
                if (currentGeneration !== generation || !source || hls) return;
                audio.load();
                play();
            }, 1800);
        }
    });
    audio.addEventListener('volumechange', () => emit('volume'));
    on('room', () => {
        if (pendingSeek !== null && Math.abs(playbackPosition() - pendingSeek) <= 1) clearPendingSeek();
        synchronize();
    });
    on('clock', seekToRoom);
    on('listening', synchronize);
    on('request-error', data => {
        if (data.type === 'seek' && data.requestId === pendingSeekRequestId) {
            clearPendingSeek();
            emit('progress', playbackPosition());
        }
    });
    on('request-success', data => {
        if (data.type === 'seek' && data.requestId === pendingSeekRequestId) {
            clearPendingSeek();
            synchronize();
        }
    });
    function syncMediaSession() {
        if (!('mediaSession' in navigator)) return;
        const track = state.room?.track;
        if (!track) {
            navigator.mediaSession.metadata = null;
            navigator.mediaSession.playbackState = 'none';
            return;
        }
        const art = safeURL(track.artwork || track.thumbnail || '');
        try {
            navigator.mediaSession.metadata = new MediaMetadata({
                title: track.title || track.name || 'Melody Music',
                artist: track.artist || track.channel || 'Live Room',
                album: 'Melody × Music',
                ...(art ? {artwork: [{src: art, sizes: '512x512', type: 'image/jpeg'}]} : {}),
            });
            navigator.mediaSession.playbackState = audio.paused ? 'paused' : 'playing';
        } catch {}
    }

    if ('mediaSession' in navigator) {
        const setAction = (name, fn) => { try { navigator.mediaSession.setActionHandler(name, fn); } catch {} };
        setAction('play', () => {
            if (isMuted()) applyMuteState(false, {persist: true, resumeIfPlaying: false});
            if (canControl() && state.room?.playback?.status !== 'playing') send('resume'); else if (readyToPlay()) play();
        });
        setAction('pause', () => { if (canControl() && state.room?.playback?.status === 'playing') send('pause'); else audio.pause(); });
        setAction('nexttrack', () => { if (canControl()) send('skip'); });
        audio.addEventListener('play', syncMediaSession);
        audio.addEventListener('pause', syncMediaSession);
        audio.addEventListener('ended', syncMediaSession);
        on('room', syncMediaSession);
    }

    on('transport-lost', () => {
        if (audio.paused) status('Reconnecting your player…');
    });
    document.addEventListener('visibilitychange', () => {
        if (!document.hidden) synchronize();
    });
    on('dispose', () => {
        disposed = true;
        clearInterval(clock);
        clearTimeout(pendingSeekTimer);
        destroySource();
        audio.pause();
    });
    window.addEventListener('pageshow', e => {
        if (e.persisted) synchronize();
    });
    return {
        join,
        retry() {
            if (source) {
                const url = source;
                source = '';
                load(url);
                synchronize();
            }
        },
        toggle() {
            if (!canControl() || !state.room?.track) return;
            const resuming = state.room.playback.status !== 'playing';
            if (resuming && isMuted()) applyMuteState(false, {persist: true, resumeIfPlaying: false});
            if (!state.joinedListening) join({unmute: resuming});
            send(resuming ? 'resume' : 'pause');
        },
        seek(seconds) {
            if (!canControl() || !state.room?.track || !Number.isFinite(seconds) || seconds < 0 || (state.room.track.duration > 0 && seconds > state.room.track.duration)) return;
            const requestId = send('seek', {positionSeconds: seconds});
            if (!requestId) return;
            pendingSeek = seconds;
            pendingSeekRequestId = requestId;
            clearTimeout(pendingSeekTimer);
            pendingSeekTimer = setTimeout(() => {
                clearPendingSeek();
                synchronize();
                emit('progress', playbackPosition());
            }, 5000);
            emit('progress', seconds);
        },
        volume(value) {
            if (!Number.isFinite(value)) return;
            value = Math.max(0, Math.min(1, value));
            audio.volume = value;
            preferences.set('volume', audio.volume);
            applyMuteState(value === 0, {persist: true, resumeIfPlaying: value > 0});
        },
        mute() {
            applyMuteState(!userMuted, {persist: true, resumeIfPlaying: true});
        },
        setMuted(muted, {resumeIfPlaying = true} = {}) {
            applyMuteState(muted, {persist: true, resumeIfPlaying});
        },
        syncMutedPreference(muted) {
            applyMuteState(muted, {persist: false, resumeIfPlaying: false});
        },
        getVolume() {
            return {volume: audio.volume, muted: isMuted()};
        }
    };
}
