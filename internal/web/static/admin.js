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
    errorLevel: "ALL",
    chatsPage: 1,
    chatsLimit: 20,
    chatsTotal: 0,
    chatsQuery: "",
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

  async function apiGet(path) {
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

  function renderOverview(data) {
    const roleEl = document.getElementById("role-badge");
    const role = (data.principal && data.principal.role) || "unknown";
    roleEl.textContent = role.toUpperCase();
    roleEl.className = `badge ${role === "owner" ? "badge-owner" : role === "sudo" ? "badge-sudo" : "badge-muted"}`;

    const ent = data.entities || {};
    document.getElementById("kpi-entities").textContent = `${ent.usersCount ?? 0} / ${ent.groupsCount ?? 0}`;
    document.getElementById("kpi-entities-meta").textContent = ent.dbAvailable ? "MongoDB Live" : "DB Unavailable";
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
      document.getElementById(id).textContent = s.samples > 0 ? `${s.p50Ms} / ${s.p95Ms}` : "unavailable";
      document.getElementById(nId).textContent = `${s.samples ?? 0} samples`;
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

  async function loadCurrentTab() {
    try {
      if (state.tab === "overview") {
        const data = await apiGet("/api/admin/overview");
        renderOverview(data);
      } else if (state.tab === "errors") {
        const data = await apiGet(`/api/admin/errors?limit=100&level=${encodeURIComponent(state.errorLevel)}`);
        renderErrors(data);
      } else if (state.tab === "chats") {
        const q = encodeURIComponent(state.chatsQuery);
        const data = await apiGet(`/api/admin/chats?page=${state.chatsPage}&limit=${state.chatsLimit}&q=${q}`);
        renderChats(data);
      }
    } catch (_) {}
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

  loadCurrentTab();
})();
