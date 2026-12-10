import {
    connect,
    emit,
    formatTime,
    haptic,
    joinWithPassword,
    on,
    platform,
    safeURL,
    state,
    telegram,
    validPasscode
} from './core.js';
import {setTrackArtwork} from './artwork.js';

export function createSessionScreen({startListening}) {
    const screen = document.getElementById('session-notice');
    const title = document.getElementById('session-title');
    const description = document.getElementById('session-description');
    const status = document.getElementById('session-status');
    const steps = document.getElementById('session-steps');
    const primary = document.getElementById('session-primary');
    const primaryLabel = document.getElementById('session-primary-label');
    const primaryIcon = document.getElementById('session-primary-icon');
    const secondary = document.getElementById('session-secondary');
    const hint = document.getElementById('session-hint');
    const app = document.getElementById('app');
    const passwordForm = document.getElementById('partner-join-form');
    const passwordInput = document.getElementById('partner-join-password');
    const passwordError = document.getElementById('partner-join-error');
    const passwordButton = document.getElementById('partner-join-button');
    const passwordLabel = document.getElementById('partner-join-label');
    const art = screen.querySelector('.session-art');
    const trackPreview = document.getElementById('session-track');
    const trackTitle = document.getElementById('session-track-title');
    const trackMeta = document.getElementById('session-track-meta');
    const trackStatus = document.getElementById('session-track-status');
    const cover = document.getElementById('session-cover');
    const record = screen.querySelector('.session-record');
    const writeNotice = document.getElementById('write-access-notice');
    let writePromptDismissed = false;
    let retryable = false;
    let admitted = false;
    let entered = false;
    let hadWriteAccess = false;
    let currentCode = 'connecting';
    const entryKey = `crispy:entered:${state.roomId}`;
    let previousListener = '';
    try {
        previousListener = sessionStorage.getItem(entryKey) || '';
    } catch { /* Storage is optional; server admission still decides access. */
    }

    function rememberEntry() {
        try {
            if (state.permissions.userId) sessionStorage.setItem(entryKey, String(state.permissions.userId));
        } catch { /* Rejoining this document still works without storage. */
        }
    }

    function dismissWritePrompt() {
        writePromptDismissed = true;
        writeNotice.close();
        primary.focus({preventScroll: true});
    }

    document.getElementById('write-access-dismiss').addEventListener('click', dismissWritePrompt);
    writeNotice.addEventListener('cancel', event => {
        event.preventDefault();
        dismissWritePrompt();
    });

    function syncWritePrompt() {
        const needed = state.permissions.userId && !state.permissions.allowsWriteToPM;
        const visible = currentCode === 'listening_required' && admitted && !screen.hidden;
        if (needed && visible && !writePromptDismissed) {
            if (!writeNotice.open) writeNotice.showModal();
        } else if (writeNotice.open) {
            writeNotice.close();
            if (visible) primary.focus({preventScroll: true});
        }
    }

    const fromGroup = ['Head back to the Telegram group hosting this session.', 'Tap its player button directly instead of a shared link.'];
    const states = {
        connecting: {
            title: 'Warming up your soundstage',
            description: 'Syncing live audio and room state…',
            status: 'Tuning in',
            loading: true
        },
        listening_required: {
            title: 'Step into the vibe',
            description: 'Cue up a song or jump straight into the live mix.',
            status: 'Soundstage ready',
            action: 'Tune in live'
        },
        partner_password_required: {
            title: 'Private\nlistening session.',
            description: 'Enter the room key shared with you to join.',
            status: 'Key required'
        },
        public_access_disabled: {
            title: 'This session\nis invite-only.',
            description: 'Open access is currently locked for this room. Ask the host to enable access or share a room key.',
            status: 'Locked session',
            steps: ['Ask the session host to unlock access or set a room key.', 'Reopen their invite link once updated.']
        },
        group_launch_required: {
            title: 'Launch from the\nhosting group.',
            description: 'This live deck belongs to a Telegram group. Open it right inside that chat to tune in.',
            status: 'Group launch needed',
            steps: fromGroup
        },
        group_context_mismatch: {
            title: 'Wrong chat\nopened.',
            description: 'That link belongs to a different group. Switch to the right Telegram chat and tap its player button.',
            status: 'Chat mismatch',
            steps: fromGroup
        },
        group_context_missing: {
            title: 'Open inside the\nlinked group.',
            description: 'Telegram did not pass along the group context. Tap a fresh player button from the group chat.',
            status: 'Missing group link',
            steps: fromGroup
        },
        chat_binding_required: {
            title: 'One quick link.\nThen press play.',
            description: 'This group needs a quick one-time verification before everyone can spin tracks together.',
            status: 'Setup needed',
            steps: ['Go back to your Telegram group.', 'Tap Verify group on the latest bot card, then open the Mini App again.']
        },
        chat_binding_unavailable: {
            title: 'Couldn’t reach\nthe soundstage.',
            description: 'Room verification timed out for a moment. Give it a second and retry.',
            status: 'Signal paused',
            retry: 'Reconnect'
        },
        telegram_authentication_required: {
            title: 'Refresh your\nTelegram session.',
            description: 'Your session signature expired. Tap a fresh room button inside Telegram to reconnect.',
            status: 'Session expired',
            steps: ['Switch back to your Telegram chat.', 'Launch a fresh player button from ˹𝖬𝖾𝗅𝗈𝖽𝗒˼ ✘ ˹𝖬𝗎𝗌𝗂𝖼˼ ♪.']
        },
        private_room_owner_required: {
            title: 'Someone else’s\npersonal deck.',
            description: 'Personal soundstages are tied to the account that created them. Launch yours straight from DM with ˹𝖬𝖾𝗅𝗈𝖽𝗒˼ ✘ ˹𝖬𝗎𝗌𝗂𝖼˼ ♪.',
            status: 'Personal session',
            steps: ['Open your DM chat with ˹𝖬𝖾𝗅𝗈𝖽𝗒˼ ✘ ˹𝖬𝗎𝗌𝗂𝖼˼ ♪.', 'Send /player to open your own deck.']
        },
        invalid_room_identity: {
            title: 'Open your\nsoundstage.',
            description: 'Launch ˹𝖬𝖾𝗅𝗈𝖽𝗒˼ ✘ ˹𝖬𝗎𝗌𝗂𝖼˼ ♪ straight from a group card or bot DM button.',
            status: 'Room link needed',
            steps: ['Visit your group or DM chat with ˹𝖬𝖾𝗅𝗈𝖽𝗒˼ ✘ ˹𝖬𝗎𝗌𝗂𝖼˼ ♪.', 'Send /player and tap its studio button.']
        },
        signed_room_mismatch: {
            title: 'Grab a fresh\nroom button.',
            description: 'This shortcut points to an older room state. Open the latest player button from your chat.',
            status: 'Link refreshed',
            steps: fromGroup
        },
        telegram_required: {
            title: 'Built for live\nTelegram vibes.',
            description: '˹𝖬𝖾𝗅𝗈𝖽𝗒˼ ✘ ˹𝖬𝗎𝗌𝗂𝖼˼ ♪ decks run inside Telegram. Tap the player button from your group or bot DM to step in.',
            status: 'Launch in Telegram',
            steps: ['Open ˹𝖬𝖾𝗅𝗈𝖽𝗒˼ ✘ ˹𝖬𝗎𝗌𝗂𝖼˼ ♪ in Telegram.', 'Send /player and launch the room card.']
        },
        session_in_use: {
            title: 'Active on\nanother screen.',
            description: 'Another tab or device is currently streaming your session. Pull playback here or keep listening there.',
            status: 'Active elsewhere',
            action: 'Play on this device'
        },
        session_moved: {
            title: 'Stream moved\nto another tab.',
            description: 'Your audio session switched to another window and paused here. Take control back anytime.',
            status: 'Moved away',
            action: 'Play on this device'
        },
        connection_unavailable: {
            title: 'Finding your\nsignal again.',
            description: 'Live sync is taking an extra beat. We are retrying automatically, or you can reconnect now.',
            status: 'Reconnecting',
            retry: 'Reconnect'
        }
    };

    function setImage(container, value) {
        const url = safeURL(value);
        if (!url) {
            container.hidden = true;
            container.replaceChildren();
            container.dataset.source = '';
            container.dataset.failed = '';
            container.dataset.loaded = '';
            return;
        }
        if (container.dataset.source !== url) {
            container.dataset.source = url;
            container.dataset.failed = '';
            container.dataset.loaded = '';
            const image = document.createElement('img');
            image.alt = '';
            image.addEventListener('load', () => {
                if (container.dataset.source !== url) return;
                container.dataset.loaded = 'true';
                container.hidden = false;
                record.toggleAttribute('hidden', true);
            });
            setTrackArtwork(image, url);
            container.replaceChildren(image);
        }
        container.hidden = container.dataset.failed === 'true' || container.dataset.loaded !== 'true';
    }

    function renderListeningContext() {
        if ((currentCode !== 'listening_required' && currentCode !== 'connecting') || screen.hidden) return;
        const connecting = currentCode === 'connecting';
        const track = admitted ? state.room?.track : null;
        const preparing = track?.ready === false;
        const playing = Boolean(track && !preparing && state.room.playback?.status === 'playing');
        const playback = !track ? 'idle' : preparing ? 'preparing' : playing ? 'playing' : 'paused';
        screen.dataset.playback = playback;
        art.hidden = !track;
        trackPreview.hidden = !track;
        title.textContent = connecting ? 'Warming up your soundstage' : 'Step into the vibe';
        description.textContent = connecting ? 'Syncing live audio and room state…' : !track ? 'Cue up a song or jump straight into the live mix.'
            : preparing ? 'Buffering the next track in high clarity…'
                : playing ? 'Music is rolling live — tap in to listen along.' : 'The deck is paused right now — step inside to resume.';
        primaryLabel.textContent = connecting ? 'Tuning in…' : playing ? 'Tune in live' : 'Enter room';
        primaryIcon.setAttribute('href', `/static/assets/icons.svg?v=90#${playing ? 'volume' : 'music'}`);
        if (track) {
            trackTitle.textContent = track.title || 'Untitled track';
            trackTitle.title = trackTitle.textContent;
            trackMeta.textContent = [track.artist || (track.user ? `Added by ${track.user}` : track.platform), Number(track.duration) > 0 ? formatTime(track.duration) : ''].filter(Boolean).join(' · ');
            trackMeta.hidden = !trackMeta.textContent;
            trackStatus.textContent = preparing ? 'Getting ready…' : playing ? 'Now playing' : 'Paused';
            trackPreview.dataset.playing = String(playing);
        }
        setImage(cover, track?.thumbnail);
        record.toggleAttribute('hidden', !cover.hidden);
        syncWritePrompt();
    }

    on('room', renderListeningContext);
    on('permissions', () => {
        const revoked = state.permissions.userId && hadWriteAccess && !state.permissions.allowsWriteToPM;
        if (revoked) writePromptDismissed = false;
        if (state.permissions.userId) hadWriteAccess = state.permissions.allowsWriteToPM;
        renderListeningContext();
    });

    function show(code, message) {
        currentCode = code;
        const view = states[code] || {
            ...states.telegram_authentication_required,
            description: typeof message === 'string' && message ? message : states.telegram_authentication_required.description
        };
        retryable = Boolean(view.retry);
        title.textContent = view.title;
        description.textContent = view.description;
        status.textContent = view.status;
        const passwordRequired = code === 'partner_password_required';
        screen.classList.toggle('passcode-entry', passwordRequired);
        screen.classList.toggle('is-entry', code === 'listening_required' || code === 'connecting');
        passwordForm.hidden = !passwordRequired;
        screen.dataset.state = code === 'listening_required' ? 'listening' : code === 'connecting' ? 'connecting' : 'blocked';
        screen.setAttribute('aria-busy', String(Boolean(view.loading)));
        art.hidden = code === 'connecting';
        delete screen.dataset.playback;
        trackPreview.hidden = true;
        cover.hidden = true;
        record.removeAttribute('hidden');
        steps.replaceChildren(...(view.steps || []).map(copy => {
            const item = document.createElement('li');
            item.textContent = copy;
            return item;
        }));
        steps.hidden = !view.steps;
        primary.hidden = passwordRequired;
        primary.disabled = code === 'connecting';
        primaryLabel.textContent = code === 'connecting' ? 'Tuning in…' : view.action || view.retry || (platform.isTelegramWebApp ? 'Return to Telegram' : 'Back to ˹𝖬𝖾𝗅𝗈𝖽𝗒˼ ✘ ˹𝖬𝗎𝗌𝗂𝖼˼ ♪');
        primaryIcon.setAttribute('href', `/static/assets/icons.svg?v=90#${view.retry ? 'restart' : view.action ? 'volume' : 'logout'}`);
        secondary.hidden = !view.retry && !view.action && !passwordRequired;
        secondary.textContent = platform.isTelegramWebApp ? 'Return to Telegram' : 'Back to ˹𝖬𝖾𝗅𝗈𝖽𝗒˼ ✘ ˹𝖬𝗎𝗌𝗂𝖼˼ ♪';
        hint.hidden = true;
        screen.hidden = false;
        app.hidden = true;
        document.body.classList.add('session-blocked');
        for (const node of document.body.children) if (node !== screen && node.tagName !== 'SCRIPT') node.inert = true;
        for (const dialog of document.querySelectorAll('dialog[open]')) dialog.close();
        renderListeningContext();
        if (!view.loading) {
            (code === 'listening_required' && writeNotice.open ? writeNotice.querySelector('[data-action="write-access"]') : title).focus({preventScroll: true});
            if (code !== 'listening_required' && !passwordRequired) haptic('warning');
        }
    }

    function joining(value) {
        passwordForm.setAttribute('aria-busy', String(value));
        passwordInput.readOnly = value;
        passwordButton.disabled = value || !validPasscode(passwordInput.value);
        passwordLabel.textContent = value ? 'Unlocking…' : 'Enter soundstage';
    }

    passwordInput.addEventListener('input', () => {
        passwordInput.setAttribute('aria-invalid', 'false');
        passwordError.hidden = true;
        joining(false);
    });
    passwordForm.addEventListener('submit', event => {
        event.preventDefault();
        if (passwordButton.disabled) return;
        if (!validPasscode(passwordInput.value)) {
            passwordError.textContent = 'Use 4–64 characters without leading or trailing spaces.';
            passwordError.hidden = false;
            return;
        }
        passwordError.hidden = true;
        if (joinWithPassword(passwordInput.value)) joining(true);
    });
    on('partner-password-required', error => {
        show('partner_password_required');
        joining(false);
        passwordInput.setAttribute('aria-invalid', String(error.invalid));
        passwordError.textContent = error.invalid ? error.message : '';
        passwordError.hidden = !error.invalid;
        if (error.invalid) haptic('error');
        passwordInput.focus();
    });
    on('request-error', error => {
        if (error.type !== 'join' || currentCode !== 'partner_password_required') return;
        joining(false);
        passwordError.textContent = String(error.message);
        passwordError.hidden = false;
    });

    function back() {
        if (!platform.isTelegramWebApp) {
            location.assign('/');
            return;
        }
        try {
            if (typeof telegram.close === 'function') {
                telegram.close();
                return;
            }
        } catch { /* Let the user close the native window if this client cannot. */
        }
        hint.textContent = 'Close this Mini App using Telegram’s close button to jump back into chat.';
        hint.hidden = false;
    }

    screen.addEventListener('click', event => {
        const button = event.target.closest('button[data-session-action]');
        if (!button || button.disabled) return;
        haptic('selection');
        if (button === primary && currentCode === 'listening_required') {
            startListening();
        } else if (button === primary && ['session_in_use', 'session_moved'].includes(currentCode)) {
            state.sessionFailure = null;
            state.stopped = false;
            admitted = false;
            show('connecting');
            connect({takeOver: true});
        } else if (button === primary && retryable) {
            primary.disabled = true;
            location.reload();
        } else back();
    });
    on('back', () => {
        if (writeNotice.open) dismissWritePrompt(); else if (!screen.hidden) back();
    });

    function reveal() {
        if (screen.hidden) return;
        screen.hidden = true;
        if (writeNotice.open) writeNotice.close();
        app.hidden = false;
        entered = true;
        rememberEntry();
        emit('session-visible');
        document.body.classList.remove('session-blocked');
        for (const node of document.body.children) if (node !== screen && node.tagName !== 'SCRIPT') node.inert = false;
        if (screen.contains(document.activeElement)) document.getElementById('workspace').focus({preventScroll: true});
    }

    on('session-ready', () => {
        passwordForm.reset();
        passwordInput.type = 'password';
        const toggle = passwordForm.querySelector('[data-action="toggle-passcode"]');
        if (toggle) {
            const use = toggle.querySelector('use');
            if (use) use.setAttribute('href', '/static/assets/icons.svg?v=90#eye');
            toggle.setAttribute('aria-label', 'Show passcode');
            toggle.title = 'Show passcode';
            toggle.setAttribute('aria-pressed', 'false');
        }
        admitted = true;
        const restoring = !entered && state.permissions.userId && previousListener === String(state.permissions.userId);
        if (!entered && !restoring && !state.joinedListening) show('listening_required');
        else {
            reveal();
            if (restoring && !state.joinedListening) startListening();
        }
    });
    on('listening', () => {
        if (!admitted || state.stopped || state.sessionFailure) return;
        if (state.joinedListening && currentCode === 'listening_required') reveal();
        if (state.joinedListening && entered) rememberEntry();
    });
    on('sleep-expired', () => {
        previousListener = '';
        try {
            sessionStorage.removeItem(entryKey);
        } catch { /* The current session still respects the timer without storage. */
        }
    });
    on('authentication-failed', error => show(error.code === 'invalid_start_param' ? 'signed_room_mismatch' : error.code, error.message));
    on('session-ended', message => show('session_moved', message));
    on('connection', () => {
        if (admitted || state.stopped) return;
        if (state.connection === 'reconnecting') show('connection_unavailable');
        else if (['connecting', 'connected'].includes(state.connection)) show('connecting');
    });
    return {show};
}
