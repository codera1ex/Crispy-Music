(() => {
  const tg = window.Telegram && window.Telegram.WebApp ? window.Telegram.WebApp : null;
  if (tg) {
    tg.ready();
    tg.expand();
    try {
      tg.setHeaderColor("#fff0f6");
      tg.setBackgroundColor("#fff0f6");
    } catch (_) {}
  }

  const state = {
    tab: "overview",
    role: "",
    chatsPage: 1,
    chatsLimit: 20,
    chatsTotal: 0,
    chatsQuery: "",
    reqSeq: 0,
    abortCtrl: null,
  };

  function getInitData() {
    return tg && tg.initData ? tg.initData : "";
  }

  function showAuthError(title, msg) {
    const banner = document.getElementById("auth-banner");
    document.getElementById("auth-banner-title").textContent = title;
    document.getElementById("auth-banner-msg").textContent = msg;
    banner.classList.remove("hidden");
  }

  function hideAuthError() {
    document.getElementById("auth-banner").classList.add("hidden");
  }

  function escapeHTML(str) {
    return String(str ?? "")
      .replace(/&/g, "&amp;")
      .replace(/</g, "&lt;")
      .replace(/>/g, "&gt;")
      .replace(/"/g, "&quot;");
  }

  function formatBytes(bytes) {
    if (!Number.isFinite(bytes) || bytes <= 0) return "0 B";
    const units = ["B", "KB", "MB", "GB", "TB"];
    let i = 0;
    let v = bytes;
    while (v >= 1024 && i < units.length - 1) {
      v /= 1024;
      i++;
    }
    return `${v.toFixed(i === 0 ? 0 : 1)} ${units[i]}`;
  }

  function formatTTL(sec) {
    if (!sec || sec <= 0) return "0s";
    const h = Math.floor(sec / 3600);
    const m = Math.floor((sec % 3600) / 60);
    const s = sec % 60;
    if (h > 0) return `${h}h ${m}m`;
    if (m > 0) return `${m}m ${s}s`;
    return `${s}s`;
  }

  async function apiGet(path, signal) {
    const initData = getInitData();
    if (!initData) {
      showAuthError(
        "Missing Telegram initData",
        "Open this page from the bot's /admin button inside Telegram. initData is required and expires after 1 hour."
      );
      throw new Error("missing initData");
    }

    const res = await fetch(path, {
      method: "GET",
      signal,
      headers: {
        "X-Telegram-Init-Data": initData,
      },
    });

    const data = await res.json().catch(() => ({}));
    if (!res.ok) {
      const msg = data.message || data.error || `HTTP ${res.status}`;
      if (res.status === 401) {
        showAuthError("Session Expired or Invalid", `${msg} — Re-open /admin from Telegram to refresh initData.`);
      } else if (res.status === 403) {
        showAuthError("Access Denied", "Only configured Owner or Sudo accounts can view the Admin Panel.");
      } else if (res.status === 429) {
        showAuthError("Rate Limited", msg);
      } else {
        showAuthError("Request Error", msg);
      }
      throw new Error(msg);
    }

    hideAuthError();
    return data;
  }

  async function apiPost(path, body) {
    const initData = getInitData();
    if (!initData) {
      throw new Error("missing Telegram initData");
    }
    const res = await fetch(path, {
      method: "POST",
      headers: {
        "Content-Type": "application/json",
        "X-Telegram-Init-Data": initData,
      },
      body: body ? JSON.stringify(body) : "{}",
    });
    const data = await res.json().catch(() => ({}));
    if (!res.ok) {
      throw new Error(data.message || data.error || `HTTP ${res.status}`);
    }
    return data;
  }

  let toastTimer = null;
  function showToast(msg, isError) {
    const el = document.getElementById("toast-container");
    if (!el) return;
    el.textContent = msg;
    el.className = `toast ${isError ? "toast-err" : "toast-ok"}`;
    if (toastTimer) clearTimeout(toastTimer);
    toastTimer = setTimeout(() => {
      el.classList.add("hidden");
    }, 4500);
  }

  function applyRoleBadge(role) {
    const roleEl = document.getElementById("role-badge");
    if (!roleEl) return;
    const normalized = (role || "unknown").toLowerCase();
    state.role = normalized;
    roleEl.textContent = normalized.toUpperCase();
    roleEl.className = `badge ${normalized === "owner" ? "badge-owner" : normalized === "sudo" ? "badge-sudo" : "badge-muted"}`;
  }

  function renderOverview(data) {
    applyRoleBadge((data.principal && data.principal.role) || "unknown");

    const ent = data.entities || {};
    document.getElementById("kpi-entities").textContent = `${ent.usersCount ?? 0} / ${ent.groupsCount ?? 0}`;
    document.getElementById("kpi-entities-meta").textContent = ent.dbAvailable ? "Unique MongoDB" : "DB Unavailable";
    document.getElementById("kpi-active-vcs").textContent = String(ent.activeVCs ?? 0);
    document.getElementById("kpi-web-rooms").textContent = `Web Rooms: ${ent.activeWebRooms ?? 0}`;

    const m = data.metrics || {};
    document.getElementById("kpi-songs").textContent = String(m.songsPlayedTotal ?? 0);
    document.getElementById("kpi-songs-24h").textContent = `24h: ${m.songsPlayed24h ?? 0}`;

    const cache = data.cache || {};
    const indexedCount = cache.indexedCount ?? 0;
    const hits = cache.hits ?? m.cacheHitsTotal ?? 0;
    const misses = cache.misses ?? m.cacheMissesTotal ?? 0;
    const totalCache = hits + misses;
    const rate = totalCache > 0 ? `${cache.hitRate ?? ((hits / totalCache) * 100).toFixed(1)}%` : "0%";

    document.getElementById("kpi-cache-count").textContent = String(indexedCount);
    document.getElementById("kpi-cache-rate").textContent = `Hit Rate: ${rate}`;
    document.getElementById("cache-qty-indexed").textContent = String(indexedCount);
    document.getElementById("cache-qty-hits").textContent = String(hits);
    document.getElementById("cache-qty-misses").textContent = String(misses);

    const setLat = (id, nId, stat) => {
      const s = stat || {};
      document.getElementById(id).textContent = s.samples > 0 ? `${s.p50Ms} / ${s.p95Ms}` : "—";
      document.getElementById(nId).textContent = s.samples > 0 ? `${s.samples} samples` : "No samples yet";
    };
    setLat("lat-search", "lat-search-n", m.searchLatency);
    setLat("lat-download", "lat-download-n", m.downloadLatency);
    setLat("lat-vcjoin", "lat-vcjoin-n", m.vcJoinLatency);

    const up = data.upstream || {};
    const og = up.onegrab || {};
    const tt = up.typetube || {};
    document.getElementById("upstream-list").innerHTML = `
      <div class="kv-row">
        <div class="kv-top">
          <span class="kv-key">OneGrab</span>
          <span class="badge ${og.configured ? "badge-sudo" : "badge-muted"}">${og.configured ? "CONFIGURED" : "UNSET"}</span>
        </div>
        <div class="row-sub">Timeouts: ${og.timeouts ?? 0} · Fallbacks: ${og.fallbacks ?? 0}</div>
      </div>
      <div class="kv-row">
        <div class="kv-top">
          <span class="kv-key">TypeTube</span>
          <span class="badge ${tt.configured ? "badge-owner" : "badge-muted"}">${tt.configured ? "CONFIGURED" : "DISABLED"}</span>
        </div>
        <div class="row-sub">Timeouts: ${tt.timeouts ?? 0} · Fallbacks: ${tt.fallbacks ?? 0}</div>
      </div>
    `;

    const disk = data.disk || {};
    const diskText = disk.status === "ok"
      ? `${formatBytes(disk.freeBytes)} free / ${formatBytes(disk.totalBytes)} (${disk.usedPercent}%)`
      : "unavailable";
    const ram = data.ram || {};
    const ramText = ram.status === "ok"
      ? `${formatBytes(ram.usedBytes)} / ${formatBytes(ram.totalBytes)} (${ram.usedPercent}%)`
      : "unavailable";

    const br = data.bridge || {};
    const brBadge = br.status === "healthy" ? "badge-sudo" : br.status === "not_configured" ? "badge-muted" : "badge-err";
    const brDetail = br.status === "healthy"
      ? `Started: ${br.started ?? 0}/${br.assistants ?? 0} · Webhook: ${br.webhookEndpoint || "/api/vc/events"} (${br.tokenConfigured ? "auth on" : "open"})`
      : `${br.error || br.status || "unavailable"} · Webhook: ${br.webhookEndpoint || "/api/vc/events"}`;

    const ck = data.cookies || {};
    const ckBadge = ck.status === "valid" ? "badge-sudo" : "badge-warn";
    const ckDetail = ck.status === "valid"
      ? `${ck.count} file(s) · age ${ck.ageDays}d`
      : "No valid cookie files";

    document.getElementById("infra-list").innerHTML = `
      <div class="kv-row">
        <div class="kv-top">
          <span class="kv-key">Storage (${escapeHTML(disk.path || "downloads")})</span>
          <span class="kv-val">${escapeHTML(diskText)}</span>
        </div>
      </div>
      <div class="kv-row">
        <div class="kv-top">
          <span class="kv-key">System RAM</span>
          <span class="kv-val">${escapeHTML(ramText)}</span>
        </div>
      </div>
      <div class="kv-row">
        <div class="kv-top">
          <span class="kv-key">VC Bridge &amp; Webhook</span>
          <span class="badge ${brBadge}">${escapeHTML((br.status || "unknown").toUpperCase())}</span>
        </div>
        <div class="row-sub">${escapeHTML(brDetail)}</div>
      </div>
      <div class="kv-row">
        <div class="kv-top">
          <span class="kv-key">Cookies</span>
          <span class="badge ${ckBadge}">${escapeHTML((ck.status || "missing").toUpperCase())}</span>
        </div>
        <div class="row-sub">${escapeHTML(ckDetail)}</div>
      </div>
    `;

    const asst = data.assistants || {};
    document.getElementById("assistant-summary").innerHTML = `
      <span class="badge badge-sudo">Free ${asst.free ?? 0}</span>
      <span class="badge badge-owner">Locked ${asst.locked ?? 0}</span>
      <span class="badge badge-err">Banned ${asst.banned ?? 0}</span>
    `;

    const items = asst.items || [];
    if (items.length === 0) {
      document.getElementById("assistant-list").innerHTML = `<div class="list-row"><span class="muted-meta">No assistant sessions configured.</span></div>`;
      return;
    }

    document.getElementById("assistant-list").innerHTML = items.map((item) => {
      const badgeCls = item.status === "free" ? "badge-sudo" : item.status === "locked" ? "badge-owner" : "badge-err";
      const rests = (item.restrictions || [])
        .map((r) => `chat ${r.chatId} (${r.code || "restricted"}, TTL ${formatTTL(r.ttlRemainingSec)})`)
        .join("; ");
      const identity = item.username
        ? `@${item.username}`
        : (item.userId ? `id:${item.userId}` : item.id);
      const activeList = Array.isArray(item.activeChats) && item.activeChats.length > 0
        ? `chats: ${item.activeChats.join(", ")}`
        : `activeChats: ${item.activeChatsCount ?? 0}`;
      const subParts = [identity, activeList];
      if (item.cooldownSec > 0) subParts.push(`cooldown: ${formatTTL(item.cooldownSec)}`);
      if (rests) subParts.push(rests);

      return `
        <div class="list-row">
          <div class="row-top">
            <span class="kv-key">${escapeHTML(item.name || identity)}</span>
            <span class="badge ${badgeCls}">${escapeHTML(item.status)}</span>
          </div>
          <div class="row-sub">${escapeHTML(subParts.join(" · "))}</div>
        </div>
      `;
    }).join("");
  }

  function renderControlState(data) {
    if (data.role) {
      applyRoleBadge(data.role);
    }
    const maint = data.maintenance || {};
    const badge = document.getElementById("ctrl-maint-badge");
    badge.textContent = maint.enabled ? "MAINTENANCE" : "NORMAL";
    badge.className = `badge ${maint.enabled ? "badge-warn" : "badge-sudo"}`;

    const rt = data.runtime || {};
    const mem = rt.memory || {};
    const ram = rt.ram || {};
    const rooms = data.rooms || {};
    const health = data.health || {};

    document.getElementById("ctrl-uptime").textContent = formatTTL(rt.uptimeSec || 0);
    document.getElementById("ctrl-goversion").textContent = rt.goVersion || "Go";
    document.getElementById("ctrl-goroutines").textContent = String(rt.goroutines ?? 0);
    document.getElementById("ctrl-gc").textContent = `GC: ${mem.numGC ?? 0}`;
    document.getElementById("ctrl-ram").textContent = ram.status === "ok"
      ? `${formatBytes(ram.usedBytes)} / ${formatBytes(ram.totalBytes)}`
      : formatBytes(mem.sysBytes ?? 0);
    document.getElementById("ctrl-heap").textContent = `Heap: ${formatBytes(mem.heapInuseBytes ?? 0)}`;
    document.getElementById("ctrl-rooms-queued").textContent = `${rooms.activeRoomsCount ?? 0} / ${rooms.totalQueuedTracks ?? 0}`;
    document.getElementById("ctrl-bridge-health").textContent = `Bridge: ${health.bridge || "unknown"} · VCs: ${rooms.activeCallsCount ?? 0}`;

    const alerts = data.alerts || [];
    const alertsEl = document.getElementById("ctrl-alerts-list");
    const flagsLine = `VC Bridge: ${health.vcBridgeConfigured ? "ON" : "OFF"} · TypeTube: ${health.typeTubeConfigured ? "ON" : "OFF"} · CacheCh: ${health.cacheChannelConfigured ? "ON" : "OFF"} · Cookies: ${health.cookiesCount ?? 0}`;
    const alertRows = alerts.map((msg) => `
      <div class="list-row">
        <div class="row-top">
          <span class="kv-key">${escapeHTML(msg)}</span>
          <span class="badge badge-warn">ALERT</span>
        </div>
      </div>
    `);
    alertRows.unshift(`
      <div class="list-row">
        <div class="row-top">
          <span class="kv-key">Runtime Flags</span>
          <span class="badge ${alerts.length > 0 ? "badge-warn" : "badge-sudo"}">${alerts.length > 0 ? `${alerts.length} ACTIVE` : "HEALTHY"}</span>
        </div>
        <div class="row-sub">${escapeHTML(flagsLine)}</div>
      </div>
    `);
    alertsEl.innerHTML = alertRows.join("");

    document.getElementById("ctrl-maint-toggle").checked = Boolean(maint.enabled);
    document.getElementById("ctrl-maint-reason").value = maint.reason || "";

    const isOwner = state.role === "owner";
    document.getElementById("ctrl-owner-note").textContent = isOwner
      ? "Owner role verified. Changes update runtime state immediately."
      : "Read-only view (sudo). Write controls require Owner role.";
    document.getElementById("ctrl-maint-save").disabled = !isOwner;
    document.getElementById("ctrl-leave-btn").disabled = !isOwner;
  }

  function renderChats(data) {
    const activeVCs = data.activeVCs || [];
    const activeBlock = document.getElementById("active-vcs-block");
    if (activeVCs.length > 0) {
      activeBlock.classList.remove("hidden");
      document.getElementById("active-vcs-list").innerHTML = activeVCs.map((vc) => `
        <div class="list-row">
          <div class="row-top">
            <span class="kv-key">${escapeHTML(vc.chatId)}</span>
            <span class="badge badge-owner">${escapeHTML(vc.engine || vc.state)}</span>
          </div>
          <div class="row-sub">state: ${escapeHTML(vc.state || "active")}${vc.assistantId ? ` · assistant: ${escapeHTML(vc.assistantId)}` : ""}</div>
        </div>
      `).join("");
    } else {
      activeBlock.classList.add("hidden");
    }

    const chats = data.chats || [];
    state.chatsTotal = data.total ?? 0;
    document.getElementById("chats-total-chip").textContent = `${state.chatsTotal} groups`;
    const totalPages = Math.max(1, Math.ceil(state.chatsTotal / state.chatsLimit));
    document.getElementById("chats-page-info").textContent = `Page ${state.chatsPage} / ${totalPages} (${state.chatsTotal} total)`;
    document.getElementById("chats-prev").disabled = state.chatsPage <= 1;
    document.getElementById("chats-next").disabled = state.chatsPage >= totalPages;

    if (chats.length === 0) {
      document.getElementById("chats-list").innerHTML = `<div class="list-row"><span class="muted-meta">No chats matched.</span></div>`;
      return;
    }

    document.getElementById("chats-list").innerHTML = chats.map((c) => `
      <div class="list-row">
        <div class="row-top">
          <span class="kv-key">${escapeHTML(c.chatId)}</span>
          <span class="badge ${c.active ? "badge-sudo" : "badge-muted"}">${c.active ? escapeHTML(c.engine || "ACTIVE") : "IDLE"}</span>
        </div>
        <div class="row-sub">adminMode: ${escapeHTML(c.adminMode || "default")} · adminPlay: ${Boolean(c.adminPlay)}</div>
      </div>
    `).join("");
  }

  async function loadCurrentTab() {
    if (state.abortCtrl) {
      state.abortCtrl.abort();
    }
    state.abortCtrl = new AbortController();
    const seq = ++state.reqSeq;
    const signal = state.abortCtrl.signal;

    const refreshBtn = document.getElementById("refresh-btn");
    if (refreshBtn) {
      refreshBtn.disabled = true;
      refreshBtn.classList.add("is-loading");
    }
    try {
      if (state.tab === "overview") {
        const data = await apiGet("/api/admin/overview", signal);
        if (seq === state.reqSeq) renderOverview(data);
      } else if (state.tab === "control") {
        const data = await apiGet("/api/admin/control/state", signal);
        if (seq === state.reqSeq) renderControlState(data);
      } else if (state.tab === "chats") {
        const q = encodeURIComponent(state.chatsQuery);
        const data = await apiGet(`/api/admin/chats?page=${state.chatsPage}&limit=${state.chatsLimit}&q=${q}`, signal);
        if (seq === state.reqSeq) renderChats(data);
      }
    } catch (_) {
    } finally {
      if (seq === state.reqSeq && refreshBtn) {
        refreshBtn.disabled = false;
        refreshBtn.classList.remove("is-loading");
      }
    }
  }

  document.querySelectorAll(".tab-btn").forEach((btn) => {
    btn.addEventListener("click", () => {
      const target = btn.dataset.tab;
      state.tab = target;
      document.querySelectorAll(".tab-btn").forEach((b) => b.classList.toggle("active", b.dataset.tab === target));
      document.querySelectorAll(".tab-panel").forEach((p) => p.classList.toggle("active", p.id === `tab-${target}`));
      loadCurrentTab();
    });
  });

  document.getElementById("refresh-btn").addEventListener("click", loadCurrentTab);

  document.getElementById("chats-search-btn").addEventListener("click", () => {
    state.chatsQuery = document.getElementById("chats-search").value.trim();
    state.chatsPage = 1;
    loadCurrentTab();
  });

  document.getElementById("chats-search").addEventListener("keydown", (e) => {
    if (e.key === "Enter") {
      state.chatsQuery = e.target.value.trim();
      state.chatsPage = 1;
      loadCurrentTab();
    }
  });

  document.getElementById("chats-prev").addEventListener("click", () => {
    if (state.chatsPage > 1) {
      state.chatsPage--;
      loadCurrentTab();
    }
  });

  document.getElementById("chats-next").addEventListener("click", () => {
    const totalPages = Math.max(1, Math.ceil(state.chatsTotal / state.chatsLimit));
    if (state.chatsPage < totalPages) {
      state.chatsPage++;
      loadCurrentTab();
    }
  });

  document.getElementById("ctrl-maint-save").addEventListener("click", async (e) => {
    const btn = e.currentTarget;
    const enabled = document.getElementById("ctrl-maint-toggle").checked;
    const reason = document.getElementById("ctrl-maint-reason").value.trim();
    btn.disabled = true;
    try {
      const res = await apiPost("/api/admin/control/maintenance", { enabled, reason });
      showToast(`Runtime maintenance flag ${res.maintenance.enabled ? "enabled" : "disabled"}.`, false);
      loadCurrentTab();
    } catch (err) {
      showToast(err.message || "Failed to update maintenance state", true);
    } finally {
      btn.disabled = state.role !== "owner";
    }
  });

  let pendingLeaveChatID = "";
  const confirmModal = document.getElementById("confirm-modal");

  document.getElementById("ctrl-leave-btn").addEventListener("click", () => {
    const raw = document.getElementById("ctrl-leave-chatid").value.trim();
    if (!/^-?\d+$/.test(raw) || raw === "0") {
      showToast("Enter a valid non-zero numeric chat ID.", true);
      return;
    }
    pendingLeaveChatID = raw;
    document.getElementById("confirm-msg").textContent = `Instruct bot to leave chat ${raw}?`;
    confirmModal.classList.remove("hidden");
  });

  document.getElementById("confirm-cancel").addEventListener("click", () => {
    pendingLeaveChatID = "";
    confirmModal.classList.add("hidden");
  });

  document.getElementById("confirm-ok").addEventListener("click", async () => {
    const chatID = pendingLeaveChatID;
    pendingLeaveChatID = "";
    confirmModal.classList.add("hidden");
    if (!chatID) return;
    const leaveBtn = document.getElementById("ctrl-leave-btn");
    if (leaveBtn) leaveBtn.disabled = true;
    try {
      await apiPost(`/api/admin/control/chats/${encodeURIComponent(chatID)}/leave`, {});
      document.getElementById("ctrl-leave-chatid").value = "";
      showToast(`Bot left chat ${chatID}.`, false);
    } catch (err) {
      showToast(err.message || "Failed to leave chat", true);
    } finally {
      if (leaveBtn) leaveBtn.disabled = state.role !== "owner";
    }
  });

  confirmModal.addEventListener("click", (e) => {
    if (e.target === confirmModal) {
      pendingLeaveChatID = "";
      confirmModal.classList.add("hidden");
    }
  });

  document.addEventListener("keydown", (e) => {
    if (e.key === "Escape" && !confirmModal.classList.contains("hidden")) {
      pendingLeaveChatID = "";
      confirmModal.classList.add("hidden");
    }
  });

  loadCurrentTab();
})();
