(() => {
  const tg = window.Telegram && window.Telegram.WebApp ? window.Telegram.WebApp : null;
  if (tg) {
    tg.ready();
    tg.expand();
    try {
      tg.setHeaderColor("#090d16");
      tg.setBackgroundColor("#090d16");
    } catch (_) {}
  }

  const state = {
    tab: "overview",
    role: "",
    errorLevel: "ALL",
    chatsPage: 1,
    chatsLimit: 20,
    chatsTotal: 0,
    chatsQuery: "",
    auditAction: "",
    auditStatus: "",
    auditActorId: "",
    auditQuery: "",
    auditEntries: [],
    auditNextBefore: "",
  };
  let activeReadController = null;
  let readGeneration = 0;

  function beginRead() {
    activeReadController?.abort();
    const controller = new AbortController();
    activeReadController = controller;
    return { controller, generation: ++readGeneration };
  }

  function isCurrentRead(request, tab) {
    return request.generation === readGeneration && state.tab === tab && !request.controller.signal.aborted;
  }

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
  function showToast(msg, isError, targetId = "toast-container") {
    const el = document.getElementById(targetId);
    if (!el) return;
    el.textContent = msg;
    el.className = `toast ${isError ? "toast-err" : "toast-ok"}`;
    if (toastTimer) clearTimeout(toastTimer);
    toastTimer = setTimeout(() => {
      el.classList.add("hidden");
    }, 4500);
  }

  function renderOverview(data) {
    const roleEl = document.getElementById("role-badge");
    const role = (data.principal && data.principal.role) || "unknown";
    state.role = role;
    roleEl.textContent = role.toUpperCase();
    roleEl.className = `badge ${role === "owner" ? "badge-owner" : role === "sudo" ? "badge-sudo" : "badge-muted"}`;

    const ent = data.entities || {};
    document.getElementById("kpi-entities").textContent = ent.dbAvailable && ent.knownActiveUsers != null && ent.knownActiveChats != null ? String(ent.knownActiveUsers) + " / " + String(ent.knownActiveChats) : "Unavailable";
    document.getElementById("kpi-entities-meta").textContent = ent.dbAvailable && ent.knownActiveUsers != null ? "Inactive: " + ent.knownInactiveUsers + "/" + ent.knownInactiveChats + " · Unknown: " + ent.unknownUsers + "/" + ent.unknownChats + " · consent unknown" : "Membership counts unavailable";
    document.getElementById("kpi-active-vcs").textContent = String(ent.activeVCs ?? 0);
    document.getElementById("kpi-web-rooms").textContent = `Web Rooms: ${ent.activeWebRooms ?? 0}`;

    const m = data.metrics || {};
    document.getElementById("kpi-songs").textContent = String(m.songsPlayedTotal ?? 0);
    document.getElementById("kpi-songs-24h").textContent = `24h: ${m.songsPlayed24h ?? 0}`;

    const hits = m.cacheHitsTotal ?? 0;
    const misses = m.cacheMissesTotal ?? 0;
    const totalCache = hits + misses;
    const rate = totalCache > 0 ? `${((hits / totalCache) * 100).toFixed(1)}%` : "—";
    document.getElementById("kpi-cache").textContent = `${hits} / ${misses}`;
    document.getElementById("kpi-cache-rate").textContent = `Hit Rate: ${rate}`;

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
    const br = data.bridge || {};
    const brBadge = br.status === "healthy" ? "badge-sudo" : br.status === "not_configured" ? "badge-muted" : "badge-err";
    const brDetail = br.status === "healthy"
      ? `Started: ${br.started ?? 0}/${br.assistants ?? 0}`
      : (br.error || br.status || "unavailable");

    const ck = data.cookies || {};
    const ckBadge = ck.status === "valid" ? "badge-sudo" : "badge-warn";
    const ckDetail = ck.status === "valid"
      ? `${ck.count} file(s) · age ${ck.ageDays}d`
      : "No valid cookie files";

    document.getElementById("infra-list").innerHTML = `
      <div class="kv-row">
        <div class="kv-top">
          <span class="kv-key">Disk (${escapeHTML(disk.path || "downloads")})</span>
          <span class="kv-val">${escapeHTML(diskText)}</span>
        </div>
      </div>
      <div class="kv-row">
        <div class="kv-top">
          <span class="kv-key">vc-bridge</span>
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
      const subParts = [
        item.username ? `@${item.username}` : (item.userId ? `id:${item.userId}` : item.id),
        `activeChats: ${item.activeChatsCount ?? 0}`,
      ];
      if (item.cooldownSec > 0) subParts.push(`cooldown: ${formatTTL(item.cooldownSec)}`);
      if (rests) subParts.push(rests);

      return `
        <div class="list-row">
          <div class="row-top">
            <span class="kv-key">${escapeHTML(item.name || item.id)}</span>
            <span class="badge ${badgeCls}">${escapeHTML(item.status)}</span>
          </div>
          <div class="row-sub">${escapeHTML(subParts.join(" · "))}</div>
        </div>
      `;
    }).join("");
  }

  function renderErrors(data) {
    const entries = data.entries || [];
    document.getElementById("errors-count").textContent = `${entries.length} / ${data.capacity ?? 500} entries`;
    if (entries.length === 0) {
      document.getElementById("errors-feed").innerHTML = `<div class="list-row"><span class="muted-meta">No ${escapeHTML(state.errorLevel)} log entries in ring buffer.</span></div>`;
      return;
    }
    document.getElementById("errors-feed").innerHTML = entries.map((e) => {
      const badgeCls = e.level === "ERROR" ? "badge-err" : "badge-warn";
      const attrs = e.attrs && Object.keys(e.attrs).length > 0
        ? `<pre class="code-attrs">${escapeHTML(JSON.stringify(e.attrs))}</pre>`
        : "";
      return `
        <div class="list-row">
          <div class="row-top">
            <span class="badge ${badgeCls}">${escapeHTML(e.level)}</span>
            <span class="muted-meta">${escapeHTML(new Date(e.time).toLocaleString())}</span>
          </div>
          <div class="kv-key">${escapeHTML(e.msg)}</div>
          ${attrs}
        </div>
      `;
    }).join("");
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
          <div class="row-sub">${escapeHTML(vc.trackTitle || "No track metadata")} ${vc.assistantId ? `· ${escapeHTML(vc.assistantId)}` : ""}</div>
        </div>
      `).join("");
    } else {
      activeBlock.classList.add("hidden");
    }

    const chats = data.chats || [];
    state.chatsTotal = data.total ?? 0;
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
        <div class="row-sub">adminMode: ${escapeHTML(c.adminMode || "default")} · adminPlay: ${Boolean(c.adminPlay)}${c.trackTitle ? ` · ${escapeHTML(c.trackTitle)}` : ""}</div>
      </div>
    `).join("");
  }

  function renderOps(data) {
    if (data.role) {
      state.role = data.role;
      const roleEl = document.getElementById("role-badge");
      if (roleEl) {
        roleEl.textContent = data.role.toUpperCase();
        roleEl.className = `badge ${data.role === "owner" ? "badge-owner" : data.role === "sudo" ? "badge-sudo" : "badge-muted"}`;
      }
    }
    const rt = data.runtime || {};
    const mem = rt.memory || {};
    document.getElementById("ops-uptime").textContent = formatTTL(rt.uptimeSec || 0);
    document.getElementById("ops-goversion").textContent = rt.goVersion || "Go";
    document.getElementById("ops-goroutines").textContent = String(rt.goroutines ?? 0);
    document.getElementById("ops-gc").textContent = `GC: ${mem.numGC ?? 0}`;
    document.getElementById("ops-heap").textContent = formatBytes(mem.heapInuseBytes ?? 0);
    document.getElementById("ops-sys").textContent = `Sys: ${formatBytes(mem.sysBytes ?? 0)}`;

    const rooms = data.rooms || {};
    document.getElementById("ops-rooms-count").textContent = String(rooms.activeRoomCount ?? 0);
    document.getElementById("ops-queued-count").textContent = `Queued: ${rooms.totalQueuedTracks ?? 0}`;
    document.getElementById("ops-sessions-badge").textContent = `${rooms.activeSessionsCount ?? 0} sessions`;

    const al = data.alerts || {};
    const alertItems = al.items || [];
    const flagsSummary = `VC Bridge: ${al.vcBridgeConfigured ? "ON" : "OFF"} · TypeTube: ${al.typeTubeConfigured ? "ON" : "OFF"} · CacheCh: ${al.cacheChannelConfigured ? "ON" : "OFF"} · Cookies: ${al.cookiesCount ?? 0}`;
    const alertRows = alertItems.map((msg) => `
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
          <span class="badge ${al.maintenanceEnabled ? "badge-warn" : "badge-sudo"}">${al.maintenanceEnabled ? "MAINTENANCE" : "HEALTHY"}</span>
        </div>
        <div class="row-sub">${escapeHTML(flagsSummary)}</div>
      </div>
    `);
    document.getElementById("ops-alerts-list").innerHTML = alertRows.join("");

    const isOwner = state.role === "owner";
    document.getElementById("ops-skip-manual-btn").disabled = !isOwner;
    const roomItems = rooms.items || [];
    if (roomItems.length === 0) {
      document.getElementById("ops-rooms-list").innerHTML =
        `<div class="list-row"><span class="muted-meta">No active music rooms right now.</span></div>`;
      return;
    }

    document.getElementById("ops-rooms-list").innerHTML = roomItems.map((rm) => `
      <div class="list-row">
        <div class="row-top">
          <span class="kv-key">${escapeHTML(rm.chatId)}</span>
          <div class="pill-row">
            <span class="badge badge-owner">${escapeHTML(rm.engine || "webapp")}</span>
            <button class="action-btn danger-btn ops-skip-room-btn" data-chatid="${escapeHTML(rm.chatId)}" type="button" ${isOwner ? "" : "disabled"}>Skip</button>
          </div>
        </div>
        <div class="row-sub">${escapeHTML(rm.playingTitle || "No track")} · queue: ${rm.queueLength ?? 0} · autoplay: ${rm.autoplay ? "on" : "off"}</div>
      </div>
    `).join("");

    document.querySelectorAll(".ops-skip-room-btn").forEach((btn) => {
      btn.addEventListener("click", () => openSkipConfirm(btn.dataset.chatid));
    });
  }

  function renderControlsState(data) {
    if (data.role) {
      state.role = data.role;
    }
    const maint = data.maintenance || {};
    const badge = document.getElementById("ctrl-maint-badge");
    badge.textContent = maint.enabled ? "MAINTENANCE" : "NORMAL";
    badge.className = `badge ${maint.enabled ? "badge-warn" : "badge-sudo"}`;

    document.getElementById("ctrl-maint-toggle").checked = Boolean(maint.enabled);
    document.getElementById("ctrl-maint-reason").value = maint.reason || "";
    document.getElementById("ctrl-uptime").textContent = formatTTL(data.uptimeSec || 0);
    document.getElementById("ctrl-active-calls").textContent = String(data.activeCallsCount ?? 0);

    const flags = data.runtimeFlags || {};
    document.getElementById("ctrl-bridge-flag").textContent = flags.vcBridgeConfigured ? "Configured" : "Unset";
    document.getElementById("ctrl-other-flags").textContent =
      `TT:${flags.typeTubeConfigured ? "ON" : "OFF"} · CacheCh:${flags.cacheChannelConfigured ? "ON" : "OFF"}`;

    const isOwner = state.role === "owner";
    document.getElementById("ctrl-owner-note").textContent = isOwner
      ? "Owner role verified. Changes take effect immediately and are recorded in the Audit Log."
      : "Read-only view (sudo). Write controls require Owner role.";
    document.getElementById("ctrl-maint-save").disabled = !isOwner;
    document.getElementById("ctrl-flush-btn").disabled = !isOwner;
    document.getElementById("ctrl-leave-btn").disabled = !isOwner;
  }

  function renderAudit(data, append) {
    const incoming = data.entries || [];
    state.auditEntries = append ? state.auditEntries.concat(incoming) : incoming;
    state.auditNextBefore = data.nextBefore || "";

    document.getElementById("audit-count").textContent = `${state.auditEntries.length} entries`;
    const moreBtn = document.getElementById("audit-more-btn");
    moreBtn.classList.toggle("hidden", !state.auditNextBefore);

    if (state.auditEntries.length === 0) {
      document.getElementById("audit-feed").innerHTML =
        `<div class="list-row"><span class="muted-meta">No audit entries match the selected filters.</span></div>`;
      return;
    }

    document.getElementById("audit-feed").innerHTML = state.auditEntries.map((e) => {
      const badgeCls = e.status === "ok" ? "badge-sudo" : e.status === "denied" ? "badge-warn" : "badge-err";
      const actor = e.actorUsername ? `@${e.actorUsername}` : `id:${e.actorId}`;
      const errLine = e.error ? `<div class="row-sub" style="color:#fecdd3;">Error: ${escapeHTML(e.error)}</div>` : "";
      const detailObj = {
        id: e.id || "",
        requestId: e.requestId || "",
        actorId: e.actorId,
        target: e.target || "",
        params: e.params || {},
        error: e.error || "",
      };
      return `
        <div class="list-row">
          <div class="row-top">
            <span class="kv-key">${escapeHTML(e.action)}</span>
            <span class="badge ${badgeCls}">${escapeHTML((e.status || "ok").toUpperCase())}</span>
          </div>
          <div class="row-sub">${escapeHTML(new Date(e.ts).toLocaleString())} · ${escapeHTML(actor)} · target: ${escapeHTML(e.target || "—")}</div>
          ${errLine}
          <details class="audit-details">
            <summary>Details${e.requestId ? ` (${escapeHTML(e.requestId)})` : ""}</summary>
            <pre class="code-attrs">${escapeHTML(JSON.stringify(detailObj, null, 2))}</pre>
          </details>
        </div>
      `;
    }).join("");
  }

  async function loadAudit(append, request = beginRead()) {
    const tab = state.tab;
    const qs = new URLSearchParams({ limit: "50" });
    if (state.auditAction) qs.set("action", state.auditAction);
    if (state.auditStatus) qs.set("status", state.auditStatus);
    if (state.auditActorId) qs.set("actor_id", state.auditActorId);
    if (state.auditQuery) qs.set("q", state.auditQuery);
    if (append && state.auditNextBefore) qs.set("before", state.auditNextBefore);
    try {
      const data = await apiGet(`/api/admin/audit?${qs.toString()}`, request.controller.signal);
      if (!isCurrentRead(request, tab)) return;
      renderAudit(data, append);
    } catch (error) {
      if (error.name !== "AbortError") throw error;
    }
  }

  async function loadCurrentTab() {
    const request = beginRead();
    const tab = state.tab;
    const refreshBtn = document.getElementById("refresh-btn");
    if (refreshBtn) {
      refreshBtn.disabled = true;
      refreshBtn.classList.add("is-loading");
    }
    try {
      if (tab === "overview") {
        const data = await apiGet("/api/admin/overview", request.controller.signal);
        if (!isCurrentRead(request, tab)) return;
        renderOverview(data);
      } else if (tab === "ops") {
        const data = await apiGet("/api/admin/ops/snapshot", request.controller.signal);
        if (!isCurrentRead(request, tab)) return;
        renderOps(data);
      } else if (tab === "controls") {
        const data = await apiGet("/api/admin/controls/state", request.controller.signal);
        if (!isCurrentRead(request, tab)) return;
        renderControlsState(data);
      } else if (tab === "audit") {
        await loadAudit(false, request);
      } else if (tab === "errors") {
        const data = await apiGet(`/api/admin/errors?limit=100&level=${encodeURIComponent(state.errorLevel)}`, request.controller.signal);
        if (!isCurrentRead(request, tab)) return;
        renderErrors(data);
      } else if (tab === "chats") {
        const q = encodeURIComponent(state.chatsQuery);
        const data = await apiGet(`/api/admin/chats?page=${state.chatsPage}&limit=${state.chatsLimit}&q=${q}`, request.controller.signal);
        if (!isCurrentRead(request, tab)) return;
        renderChats(data);
      }
    } catch (_) {
    } finally {
      if (refreshBtn && isCurrentRead(request, tab)) {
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

  document.querySelectorAll(".filter-btn").forEach((btn) => {
    btn.addEventListener("click", () => {
      state.errorLevel = btn.dataset.level;
      document.querySelectorAll(".filter-btn").forEach((b) => b.classList.toggle("active", b.dataset.level === state.errorLevel));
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
    state.chatsPage++;
    loadCurrentTab();
  });

  document.getElementById("ctrl-maint-save").addEventListener("click", async (e) => {
    const btn = e.currentTarget;
    const enabled = document.getElementById("ctrl-maint-toggle").checked;
    const reason = document.getElementById("ctrl-maint-reason").value.trim();
    btn.disabled = true;
    try {
      const res = await apiPost("/api/admin/controls/maintenance", { enabled, reason });
      showToast(`Runtime maintenance flag ${res.maintenance.enabled ? "enabled" : "disabled"}.`, false);
      loadCurrentTab();
    } catch (err) {
      showToast(err.message || "Failed to update maintenance state", true);
    } finally {
      btn.disabled = state.role !== "owner";
    }
  });

  document.getElementById("ctrl-flush-btn").addEventListener("click", async (e) => {
    const btn = e.currentTarget;
    btn.disabled = true;
    try {
      const res = await apiPost("/api/admin/controls/cache/flush", {});
      showToast(`Lookup cache flushed (${res.cleared ?? 0} entries cleared).`, false);
    } catch (err) {
      showToast(err.message || "Failed to flush cache", true);
    } finally {
      btn.disabled = state.role !== "owner";
    }
  });

  let pendingConfirmAction = null;
  const confirmModal = document.getElementById("confirm-modal");

  function openLeaveConfirm(chatID) {
    pendingConfirmAction = { type: "leave", chatID };
    document.getElementById("confirm-msg").textContent = `Instruct bot to leave chat ${chatID}? This action is audited.`;
    confirmModal.classList.remove("hidden");
  }

  function openSkipConfirm(raw) {
    const chatID = String(raw || "").trim();
    if (!/^-?\d+$/.test(chatID) || chatID === "0") {
      showToast("Enter a valid non-zero numeric chat ID.", true, "ops-toast");
      return;
    }
    pendingConfirmAction = { type: "skip", chatID };
    document.getElementById("confirm-msg").textContent = `Skip the current playing track in chat ${chatID}? This action is audited.`;
    confirmModal.classList.remove("hidden");
  }

  document.getElementById("ctrl-leave-btn").addEventListener("click", () => {
    const raw = document.getElementById("ctrl-leave-chatid").value.trim();
    if (!/^-?\d+$/.test(raw) || raw === "0") {
      showToast("Enter a valid non-zero numeric chat ID.", true);
      return;
    }
    openLeaveConfirm(raw);
  });

  document.getElementById("ops-skip-manual-btn").addEventListener("click", () => {
    openSkipConfirm(document.getElementById("ops-skip-chatid").value);
  });

  document.getElementById("confirm-cancel").addEventListener("click", () => {
    pendingConfirmAction = null;
    confirmModal.classList.add("hidden");
  });

  document.getElementById("confirm-ok").addEventListener("click", async () => {
    const action = pendingConfirmAction;
    pendingConfirmAction = null;
    confirmModal.classList.add("hidden");
    if (!action) return;
    if (action.type === "leave") {
      try {
        await apiPost(`/api/admin/controls/chats/${encodeURIComponent(action.chatID)}/leave`, {});
        document.getElementById("ctrl-leave-chatid").value = "";
        showToast(`Bot left chat ${action.chatID}.`, false);
      } catch (err) {
        showToast(err.message || "Failed to leave chat", true);
      }
    } else if (action.type === "skip") {
      try {
        await apiPost(`/api/admin/controls/chats/${encodeURIComponent(action.chatID)}/skip`, {});
        document.getElementById("ops-skip-chatid").value = "";
        showToast(`Skipped track in chat ${action.chatID}.`, false, "ops-toast");
        loadCurrentTab();
      } catch (err) {
        showToast(err.message || "Failed to skip track", true, "ops-toast");
      }
    }
  });

  document.getElementById("audit-action-filter").addEventListener("change", (e) => {
    state.auditAction = e.target.value;
    loadCurrentTab();
  });

  document.getElementById("audit-status-filter").addEventListener("change", (e) => {
    state.auditStatus = e.target.value;
    loadCurrentTab();
  });

  function applyAuditSearchFilters() {
    state.auditQuery = document.getElementById("audit-query-filter").value.trim();
    state.auditActorId = document.getElementById("audit-actor-filter").value.trim();
    loadAudit(false);
  }

  document.getElementById("audit-search-btn").addEventListener("click", applyAuditSearchFilters);
  document.getElementById("audit-query-filter").addEventListener("keydown", (e) => {
    if (e.key === "Enter") applyAuditSearchFilters();
  });
  document.getElementById("audit-actor-filter").addEventListener("keydown", (e) => {
    if (e.key === "Enter") applyAuditSearchFilters();
  });

  document.getElementById("audit-refresh-btn").addEventListener("click", () => loadAudit(false));
  document.getElementById("audit-more-btn").addEventListener("click", () => loadAudit(true));

  loadCurrentTab();
})();
