(() => {
  "use strict";

  const CSRF_TOKEN = document.querySelector('meta[name="okbraincc-token"]')?.content || "";
  const SECTIONS = [
    "start-okrun",
    "okproxy",
    "local-switch",
    "backup-prodbox",
    "backup-sandbox",
    "db-maintenance",
    "local-ai",
    "observability"
  ];
  const SECTION_TITLES = {
    "start-okrun": "Start OKRun",
    "okproxy": "OKProxy Client",
    "local-switch": "OKRun Local Switch",
    "backup-prodbox": "Backup: Prodbox",
    "backup-sandbox": "Backup: Sandbox",
    "db-maintenance": "DB Maintenance",
    "local-ai": "Local AI",
    "observability": "Observability"
  };

  let state = null;
  let activeSection = "start-okrun";
  let pollTimer = null;
  let isFetching = false;
  let toastTimer = null;
  let localAICheckedOnVisit = false;

  const dirty = {
    okrunPath: false,
    okproxy: false,
    localSwitch: false,
    aiModel: false,
    aiNetwork: false
  };

  const disclosureInit = {
    okproxy: false,
    localSwitch: false,
    localAI: false
  };

  const backupSelection = {};

  let selectedDBRunId = null;
  let dbRunLogCache = {};
  let sheetOnClose = null;

  const $ = (id) => document.getElementById(id);

  function esc(str) {
    return String(str ?? "")
      .replace(/&/g, "&amp;")
      .replace(/</g, "&lt;")
      .replace(/>/g, "&gt;")
      .replace(/"/g, "&quot;");
  }

  function showToast(msg, tone = "") {
    const el = $("toast");
    el.textContent = msg;
    if (tone) el.dataset.tone = tone;
    else delete el.dataset.tone;
    el.hidden = false;
    clearTimeout(toastTimer);
    toastTimer = setTimeout(() => { el.hidden = true; }, 3200);
  }

  async function api(method, path, body, signal) {
    const headers = {};
    if (method !== "GET" && method !== "HEAD") {
      headers["X-OkBrainCC-Token"] = CSRF_TOKEN;
    }
    let payload;
    if (body !== undefined) {
      headers["Content-Type"] = "application/json";
      payload = JSON.stringify(body);
    }
    const res = await fetch(path, { method, headers, body: payload, signal, credentials: "same-origin" });
    const data = await res.json().catch(() => ({}));
    if (!res.ok) {
      const err = new Error(data.error || `Request failed (${res.status})`);
      err.status = res.status;
      err.data = data;
      throw err;
    }
    return data;
  }

  async function copyText(text, label = "Copied to clipboard") {
    if (!text) return;
    try {
      await navigator.clipboard.writeText(text);
      showToast(label, "green");
    } catch {
      const ta = document.createElement("textarea");
      ta.value = text;
      ta.className = "sr-only";
      document.body.appendChild(ta);
      ta.select();
      document.execCommand("copy");
      ta.remove();
      showToast(label, "green");
    }
  }

  function setBadge(badgeId, textId, label, tone) {
    const badge = $(badgeId);
    const text = $(textId);
    if (badge) badge.dataset.tone = tone;
    if (text) text.textContent = label;
  }

  function updateConsoleText(el, text, emptyText, follow = true) {
    if (!el) return;
    const display = text && text.length > 0 ? text : emptyText;
    if (el.textContent === display) return;
    const nearBottom = el.scrollHeight - el.scrollTop - el.clientHeight < 36;
    el.textContent = display;
    if (follow && nearBottom) {
      el.scrollTop = el.scrollHeight;
    }
  }

  function toneForProxyStatus(kind) {
    switch (kind) {
      case "running": return "green";
      case "starting":
      case "stopping":
      case "busy": return "blue";
      case "failed": return "red";
      default: return "muted";
    }
  }

  function toneForBackupRunStatus(status) {
    switch (status) {
      case "running": return "blue";
      case "success": return "green";
      case "failed": return "red";
      case "stopped": return "amber";
      default: return "muted";
    }
  }

  function toneForDBStatus(status) {
    switch (status) {
      case "running": return "blue";
      case "success": return "green";
      case "failed": return "red";
      default: return "amber";
    }
  }

  function formatDuration(seconds) {
    const s = Math.max(0, Number(seconds) || 0);
    const m = Math.floor(s / 60);
    const rem = s % 60;
    return `${m}m ${rem}s`;
  }

  // MARK: - Modal Sheet

  function openSheet({ tag = "", title = "", bodyEl, buttons = [], onClose = null }) {
    if (sheetOnClose) {
      const prevClose = sheetOnClose;
      sheetOnClose = null;
      prevClose();
    }
    sheetOnClose = onClose;
    $("sheet-tag").textContent = tag;
    $("sheet-title").textContent = title;
    const body = $("sheet-body");
    body.innerHTML = "";
    if (typeof bodyEl === "string") body.innerHTML = bodyEl;
    else if (bodyEl) body.appendChild(bodyEl);

    const foot = $("sheet-foot");
    foot.innerHTML = "";
    for (const b of buttons) {
      const btn = document.createElement("button");
      btn.type = "button";
      btn.className = `btn${b.variant ? " " + b.variant : ""}`;
      if (b.id) btn.id = b.id;
      btn.textContent = b.label;
      btn.addEventListener("click", () => b.onClick && b.onClick(btn));
      foot.appendChild(btn);
    }

    $("sheet").hidden = false;
  }

  function closeSheet() {
    if (sheetOnClose) {
      const prevClose = sheetOnClose;
      sheetOnClose = null;
      prevClose();
    }
    $("sheet").hidden = true;
    $("sheet-body").innerHTML = "";
    $("sheet-foot").innerHTML = "";
  }

  const observability = createObservability({ api, copyText, setBadge, esc, showToast });

  // MARK: - Navigation

  function sectionFromHash() {
    const h = (location.hash || "").replace(/^#/, "");
    return SECTIONS.includes(h) ? h : "start-okrun";
  }

  function selectSection(section, updateHash = true) {
    if (!SECTIONS.includes(section)) section = "start-okrun";
    activeSection = section;
    if (updateHash && location.hash !== `#${section}`) {
      history.replaceState(null, "", `#${section}`);
    }

    for (const link of document.querySelectorAll(".nav-item")) {
      if (link.dataset.nav === section) link.setAttribute("aria-current", "page");
      else link.removeAttribute("aria-current");
    }
    for (const panel of document.querySelectorAll("[data-panel]")) {
      panel.hidden = panel.dataset.panel !== section;
    }

    $("page-title").textContent = SECTION_TITLES[section] || "Control Center";

    observability.select(section === "observability");

    if (section === "local-ai" && state && !localAICheckedOnVisit && !state.localAI.runtimeReady && !state.localAI.busy) {
      localAICheckedOnVisit = true;
      api("POST", "./api/local-ai/check").then(refreshState).catch(() => {});
    }

    if (section === "backup-prodbox" || section === "backup-sandbox") {
      refreshState();
    }
  }

  // MARK: - Polling & State Refresh

  async function refreshState(manual = false) {
    if (isFetching) return;
    isFetching = true;
    const refreshBtn = $("global-refresh");
    if (manual) refreshBtn.classList.add("spin");

    try {
      const params = new URLSearchParams();
      if (activeSection === "backup-prodbox") params.set("backupSystem", "prodbox");
      if (activeSection === "backup-sandbox") params.set("backupSystem", "prodboxSandbox");
      if (selectedDBRunId) params.set("dbRunId", selectedDBRunId);

      const qs = params.toString();
      state = await api("GET", `./api/state${qs ? "?" + qs : ""}`);
      renderAll();

      if (activeSection === "local-ai" && !localAICheckedOnVisit && !state.localAI.runtimeReady && !state.localAI.busy) {
        localAICheckedOnVisit = true;
        api("POST", "./api/local-ai/check").catch(() => {});
      }

      if (activeSection === "backup-prodbox") await maybeFetchBackupItemDetail("prodbox");
      if (activeSection === "backup-sandbox") await maybeFetchBackupItemDetail("prodboxSandbox");
    } catch (err) {
      if (manual) showToast(err.message, "red");
    } finally {
      isFetching = false;
      if (manual) setTimeout(() => refreshBtn.classList.remove("spin"), 300);
    }
  }

  function renderAll() {
    if (!state) return;
    renderChrome();
    renderOKRun();
    renderOKProxy();
    renderSwitch();
    renderBackupSystem("prodbox");
    renderBackupSystem("prodboxSandbox");
    renderDBMaintenance();
    renderLocalAI();
  }

  function renderChrome() {
    const app = state.app;
    const isDev = app.env === "dev";
    $("app-brand-name").textContent = isDev ? "okbraincc-dev" : "okbraincc";
    document.title = `${app.name} — Control Center`;
    $("side-address").textContent = app.address || "127.0.0.1";
    $("side-mode").textContent = app.mockMode ? `${app.env} (mock)` : app.env;

    const pillText = `${app.envDisplay.toLowerCase()} · ${app.address}${app.mockMode ? " · mock" : ""}`;
    setBadge("env-pill", "env-pill-text", pillText, isDev ? "amber" : "green");

    const shutBanner = $("shutdown-banner");
    shutBanner.hidden = !app.isShuttingDown;
    if (app.isShuttingDown) $("shutdown-banner-text").textContent = app.shutdownMessage || "Stopping services…";

    // Sidebar status dots
    const dot = (name, tone) => {
      const el = document.querySelector(`[data-nav-dot="${name}"]`);
      if (el) el.dataset.tone = tone;
    };

    dot("start-okrun", state.okrun.appExists ? "green" : "amber");
    dot("okproxy", toneForProxyStatus(state.okproxy.status.kind));
    dot("local-switch", toneForProxyStatus(state.localSwitch.status.kind));

    const pb = state.backups.prodbox;
    dot("backup-prodbox", pb.isRunning ? "blue" : (pb.status.loaded ? (pb.status.requiredComponentsAreCurrent ? "green" : "amber") : "muted"));
    const sb = state.backups.prodboxSandbox;
    dot("backup-sandbox", sb.isRunning ? "blue" : (sb.status.loaded ? (sb.status.requiredComponentsAreCurrent ? "green" : "amber") : "muted"));

    const db = state.dbMaintenance;
    const dbLatest = db.runs[0];
    dot("db-maintenance", db.isRunning ? "blue" : (dbLatest ? toneForDBStatus(dbLatest.status) : "muted"));

    dot("local-ai", state.localAI.statusTone || "muted");
  }

  // MARK: - 1. Start OKRun

  function renderOKRun() {
    const ok = state.okrun;
    $("okrun-autorun").checked = !!ok.autorunEnabled;
    if (!dirty.okrunPath) {
      $("okrun-path").value = ok.appPath || "";
    }

    let badgeLabel = "Ready";
    let badgeTone = "green";
    let note = `Default: ${ok.defaultAppPath}`;

    if (ok.launchStatus === "launching") {
      badgeLabel = "Launching…";
      badgeTone = "blue";
    } else if (ok.launchStatus === "launched") {
      badgeLabel = "Started";
      badgeTone = "green";
      note = "OkrunVM launched.";
    } else if (ok.launchStatus === "failed") {
      badgeLabel = "Failed";
      badgeTone = "red";
      note = ok.launchMessage || "Launch failed.";
    } else if (!ok.appExists) {
      badgeLabel = "App Not Found";
      badgeTone = "amber";
      note = `Application not found at ${ok.appPath}`;
    }

    setBadge("okrun-badge", "okrun-badge-text", badgeLabel, badgeTone);
    $("okrun-status-note").textContent = note;
  }

  // MARK: - 2. OKProxy Client

  function renderOKProxy() {
    const p = state.okproxy;
    const statusTone = toneForProxyStatus(p.status.kind);
    setBadge("okproxy-status-badge", "okproxy-status-text", p.status.title, statusTone);
    setBadge("okproxy-node-badge", "okproxy-node-text", p.nodeStatus.version || "Node.js needed", p.nodeStatus.isUsable ? "green" : "amber");
    setBadge("okproxy-install-badge", "okproxy-install-text", p.isInstalled ? "OKProxy installed" : "Not installed", p.isInstalled ? "green" : "amber");

    $("okproxy-node-warning").hidden = p.nodeStatus.isUsable;
    if (!p.nodeStatus.isUsable) {
      $("okproxy-node-warn-title").textContent = p.nodeStatus.title;
      $("okproxy-node-warn-msg").textContent = p.nodeStatus.message;
    }
    $("okproxy-install-node-btn").disabled = p.isBusy || p.isRunning;

    const hasErr = p.status.kind === "failed" && p.status.detail;
    $("okproxy-error-banner").hidden = !hasErr;
    if (hasErr) $("okproxy-error-text").textContent = p.status.detail;

    $("okproxy-enabled").checked = p.isEnabled;
    const draftHasFields = getOKProxyDraftHasRequired(p);
    $("okproxy-enabled").disabled = p.isEnabled ? false : (p.isBusy || !p.nodeStatus.isUsable || !p.isInstalled || !draftHasFields);

    $("okproxy-start-btn").hidden = p.isRunning;
    $("okproxy-stop-btn").hidden = !p.isRunning;
    $("okproxy-start-btn").disabled = p.isBusy || !p.nodeStatus.isUsable || !p.isInstalled || !draftHasFields;
    $("okproxy-stop-btn").disabled = p.isBusy;

    $("okproxy-repo-url").textContent = p.paths.repoURL;
    $("okproxy-install-path").textContent = p.paths.installPath;
    $("okproxy-node-detail").textContent = p.nodeStatus.message;

    const setupBtn = $("okproxy-setup-btn");
    setupBtn.textContent = p.isInstalled ? "Update OKProxy" : "Download & Set Up";
    setupBtn.disabled = p.isBusy || p.isRunning || !p.nodeStatus.isUsable;
    $("okproxy-update-node-btn").disabled = p.isBusy || p.isRunning;
    $("okproxy-refresh-btn").disabled = p.isBusy;

    if (!disclosureInit.okproxy) {
      disclosureInit.okproxy = true;
      $("okproxy-setup-details").open = !p.isInstalled;
      $("okproxy-config-details").open = !(p.canConfigure && p.settings.hasRequiredRuntimeFields);
    }

    if (!dirty.okproxy) {
      $("okproxy-server-host").value = p.settings.serverHost || "";
      $("okproxy-target-host").value = p.settings.targetHost || "";
      $("okproxy-multipath").checked = !!p.settings.multipathEnabled;
      $("okproxy-cert").value = p.settings.clientCertPath || "";
      $("okproxy-key").value = p.settings.clientKeyPath || "";
      $("okproxy-ca").value = p.settings.caCertPath || "";
    }

    const cfgDisabled = p.isBusy || p.isRunning || !p.canConfigure;
    for (const id of ["okproxy-server-host", "okproxy-target-host", "okproxy-multipath", "okproxy-cert", "okproxy-key", "okproxy-ca", "okproxy-save-btn"]) {
      $(id).disabled = cfgDisabled;
    }
    for (const btn of document.querySelectorAll("[data-pick-file]")) {
      btn.disabled = cfgDisabled;
    }

    const cfgNote = $("okproxy-config-note");
    if (!p.canConfigure) {
      cfgNote.hidden = false;
      cfgNote.textContent = !p.nodeStatus.isUsable
        ? "Install Node.js first to enable OKProxy configuration."
        : "Download and set up OKProxy first to enable configuration.";
    } else {
      cfgNote.hidden = true;
    }

    $("okproxy-log-path").textContent = p.paths.logPath;
    updateConsoleText($("okproxy-logs"), p.latestLogLines, "No OKProxy logs yet.");

    const showOp = p.isBusy || (p.lastOperationOutput && p.lastOperationOutput.length > 0);
    $("okproxy-op-card").hidden = !showOp;
    if (showOp) updateConsoleText($("okproxy-op-output"), p.lastOperationOutput, "");
  }

  function readOKProxyDraft() {
    return {
      serverHost: $("okproxy-server-host").value,
      targetHost: $("okproxy-target-host").value,
      multipathEnabled: $("okproxy-multipath").checked,
      clientCertPath: $("okproxy-cert").value,
      clientKeyPath: $("okproxy-key").value,
      caCertPath: $("okproxy-ca").value
    };
  }

  function getOKProxyDraftHasRequired(p) {
    const d = dirty.okproxy ? readOKProxyDraft() : p.settings;
    return [d.serverHost, d.targetHost, d.clientCertPath, d.clientKeyPath, d.caCertPath]
      .every((v) => String(v || "").trim().length > 0);
  }

  // MARK: - 3. OKRun Local Switch

  function renderSwitch() {
    const s = state.localSwitch;
    const statusTone = toneForProxyStatus(s.status.kind);
    setBadge("switch-status-badge", "switch-status-text", s.status.title, statusTone);
    setBadge("switch-node-badge", "switch-node-text", s.nodeStatus.version || "Node.js needed", s.nodeStatus.isUsable ? "green" : "amber");
    setBadge("switch-install-badge", "switch-install-text", s.isInstalled ? "Switch installed" : "Not installed", s.isInstalled ? "green" : "amber");

    $("switch-node-warning").hidden = s.nodeStatus.isUsable;
    if (!s.nodeStatus.isUsable) {
      $("switch-node-warn-title").textContent = s.nodeStatus.title;
      $("switch-node-warn-msg").textContent = s.nodeStatus.message;
    }
    $("switch-install-node-btn").disabled = s.isBusy || s.isRunning;

    const hasErr = s.status.kind === "failed" && s.status.detail;
    $("switch-error-banner").hidden = !hasErr;
    if (hasErr) $("switch-error-text").textContent = s.status.detail;

    $("switch-enabled").checked = s.isEnabled;
    const draftValid = getSwitchDraftHasRequired(s);
    $("switch-enabled").disabled = s.isEnabled ? false : (s.isBusy || !s.nodeStatus.isUsable || !s.isInstalled || !draftValid);

    $("switch-start-btn").hidden = s.isRunning;
    $("switch-stop-btn").hidden = !s.isRunning;
    $("switch-start-btn").disabled = s.isBusy || !s.nodeStatus.isUsable || !s.isInstalled || !draftValid;
    $("switch-stop-btn").disabled = s.isBusy;

    $("switch-repo-url").textContent = s.paths.repoURL;
    $("switch-source-url").textContent = s.paths.sourceURL;
    $("switch-install-path").textContent = s.paths.installPath;
    $("switch-node-detail").textContent = s.nodeStatus.message;

    const setupBtn = $("switch-setup-btn");
    setupBtn.textContent = s.isInstalled ? "Update OKRun Switch" : "Download & Set Up";
    setupBtn.disabled = s.isBusy || s.isRunning || !s.nodeStatus.isUsable;
    $("switch-update-node-btn").disabled = s.isBusy || s.isRunning;
    $("switch-refresh-btn").disabled = s.isBusy;

    if (!disclosureInit.localSwitch) {
      disclosureInit.localSwitch = true;
      $("switch-setup-details").open = !s.isInstalled;
      $("switch-config-details").open = !(s.canConfigure && s.settings.hasRequiredRuntimeFields);
    }

    if (!dirty.localSwitch) {
      $("switch-host").value = s.settings.host || "";
      $("switch-port").value = s.settings.port || "";
      $("switch-status-port").value = s.settings.statusPort || "";
    }

    const cfgDisabled = s.isBusy || s.isRunning || !s.canConfigure;
    for (const id of ["switch-host", "switch-port", "switch-status-port", "switch-save-btn"]) {
      $(id).disabled = cfgDisabled;
    }

    const cfgNote = $("switch-config-note");
    if (!s.canConfigure) {
      cfgNote.hidden = false;
      cfgNote.textContent = !s.nodeStatus.isUsable
        ? "Install Node.js first to enable OKRun Local Switch configuration."
        : "Download and set up OKRun Local Switch first to enable configuration.";
    } else {
      cfgNote.hidden = true;
    }

    $("switch-log-path").textContent = s.paths.logPath;
    updateConsoleText($("switch-logs"), s.latestLogLines, "No OKRun Local Switch logs yet.");

    const showOp = s.isBusy || (s.lastOperationOutput && s.lastOperationOutput.length > 0);
    $("switch-op-card").hidden = !showOp;
    if (showOp) updateConsoleText($("switch-op-output"), s.lastOperationOutput, "");
  }

  function readSwitchDraft() {
    return {
      host: $("switch-host").value,
      port: $("switch-port").value,
      statusPort: $("switch-status-port").value
    };
  }

  function getSwitchDraftHasRequired(s) {
    const d = dirty.localSwitch ? readSwitchDraft() : s.settings;
    const validPort = (v) => {
      const n = Number(String(v || "").trim());
      return Number.isInteger(n) && n >= 1 && n <= 65535;
    };
    return String(d.host || "").trim().length > 0 && validPort(d.port) && validPort(d.statusPort);
  }

  // MARK: - 4 & 5. Backup Systems (Prodbox & Sandbox)

  function backupLocation(b) {
    return `<strong>${b.storageType === "okdisk" ? "OkDisk" : "Local Disk"}</strong> · <code>${esc(b.backupDirectoryPath)}</code>`;
  }

  function renderBackupSystem(systemId) {
    const root = $(`backup-root-${systemId}`);
    const b = state.backups[systemId];
    if (!root || !b) return;

    const remote = b.storageType === "okdisk";
    const errors = b.status?.recentErrors || [];
    // Snapshot IDs can recur on another disk. Never reuse a previous location's details.
    const locationKey = `${b.storageType || "local"}|${b.backupDirectoryPath || ""}`;
    let sel = backupSelection[systemId];
    if (!sel || sel.locationKey !== locationKey) {
      sel = backupSelection[systemId] = {
        locationKey,
        itemId: null,
        restoreOptionId: "full",
        detail: null,
        detailError: null,
        loadingItem: null
      };
    }
    if (!sel.itemId || !b.items.some((i) => i.id === sel.itemId)) {
      sel.itemId = b.items[0]?.id || null;
      sel.detail = null;
      sel.detailError = null;
    }
    const selectedItem = b.items.find((i) => i.id === sel.itemId) || null;
    const statusLabel = b.status.loaded
      ? (b.status.requiredComponentsAreCurrent ? "Current" : "Needs Backup")
      : "Unknown";
    const statusTone = b.isRunning ? "blue" : (b.status.loaded ? (b.status.requiredComponentsAreCurrent ? "green" : "amber") : "muted");

    const openDirTarget = systemId === "prodbox" ? "backup-prodbox" : "backup-sandbox";

    const listHTML = b.isLoading && b.items.length === 0
      ? `<div class="empty"><strong>Loading…</strong><p>Reading backup snapshots.</p></div>`
      : b.items.length === 0
        ? (remote && errors.length
          ? `<div class="empty"><strong>No snapshots available</strong><p>Check OkDisk and refresh.</p></div>`
          : `<div class="empty"><strong>No Backups</strong><p>Run a backup to create your first snapshot.</p></div>`)
        : b.items.map((item) => `
            <button type="button" class="item" data-backup-select="${esc(systemId)}" data-item-id="${esc(item.id)}"
              data-tone="${toneForBackupRunStatus(item.status)}" aria-selected="${item.id === sel.itemId}">
              <span class="bar"></span>
              <span class="body">
                <span class="title">${esc(item.title)}</span>
                <span class="meta">${esc(item.subtitle)}</span>
              </span>
            </button>
          `).join("");

    let detailHTML = "";
    if (!selectedItem) {
      detailHTML = b.isLoading
        ? `<div class="empty"><strong>Loading backup details…</strong></div>`
        : `<div class="empty"><strong>No snapshot selected</strong><p>Select a backup to see details.</p></div>`;
    } else {
      const detail = sel.detail && sel.detail.itemId === selectedItem.id ? sel.detail : null;
      const comps = detail?.components || [];
      const detailError = sel.detailError?.itemId === selectedItem.id ? sel.detailError.message : "";
      const logText = detail ? (detail.log || "No logs found.") : (detailError ? "Logs unavailable." : "Loading logs…");

      const restoreControls = selectedItem.canRestore ? `
        <div class="actions">
          <select class="backup-restore-select" aria-label="Restore scope" data-backup-scope="${esc(systemId)}">
            ${b.restoreOptions.map((o) => `<option value="${esc(o.id)}"${o.id === sel.restoreOptionId ? " selected" : ""}>${esc(o.title)}</option>`).join("")}
          </select>
          <button type="button" class="btn danger" data-backup-restore="${esc(systemId)}" ${b.isRunning ? "disabled" : ""}>Restore</button>
        </div>
      ` : "";

      const compsBlock = selectedItem.operation === "backup" ? `
        <div class="stack">
          <strong class="subhead">Components</strong>
          ${comps.length === 0
            ? `<div class="callout"><small>${selectedItem.status === "running" ? "Components will appear after this backup writes data." : "Loading component details…"}</small></div>`
            : `<table class="data-table">
                <thead><tr><th>Name</th><th class="num-col">Size</th></tr></thead>
                <tbody>
                  ${comps.map((c) => `<tr><td>${esc(c.title)}</td><td class="num-col">${esc(c.size)}</td></tr>`).join("")}
                </tbody>
              </table>`
          }
        </div>
      ` : "";

      detailHTML = `
        <div class="panel-head">
          <div>
            <strong>${esc(selectedItem.title)}</strong>
            <small class="block muted">${esc(selectedItem.subtitle)}</small>
          </div>
          ${restoreControls}
        </div>
        <div class="panel-body stack">
          ${selectedItem.canRestore ? `<small>Restore source: ${backupLocation(b)}</small>` : ""}
          ${detailError ? `<div class="callout backup-error" data-tone="red">${esc(detailError)}</div>` : compsBlock}
          <div class="stack">
            <div class="split">
              <strong class="subhead">Logs</strong>
              <button type="button" class="btn" data-copy-from="backup-log-${esc(systemId)}">Copy</button>
            </div>
            <pre class="console compact" id="backup-log-${esc(systemId)}">${esc(logText)}</pre>
          </div>
        </div>
      `;
    }

    // Preserve scroll position of backup list & log console across polls
    const prevListScroll = root.querySelector(".item-list")?.scrollTop || 0;
    const prevLogEl = $(`backup-log-${systemId}`);
    const prevLogScroll = prevLogEl ? prevLogEl.scrollTop : 0;
    const wasLogAtBottom = prevLogEl ? (prevLogEl.scrollHeight - prevLogEl.scrollTop - prevLogEl.clientHeight < 36) : true;

    root.innerHTML = `
      <div class="panel">
        <div class="sec-head">
          <div>
            <div class="sec-sub">backup agent</div>
            <h2>${esc(b.title)}</h2>
            <p>${esc(b.remoteHost)} · ${esc(b.nextBackupCountdown)}</p>
          </div>
          <span class="badge" data-tone="${statusTone}"><i></i><span>${esc(b.isRunning ? "Running" : statusLabel)}</span></span>
        </div>

        <div class="toolbar-row">
          <div class="actions">
            <button type="button" class="btn primary" data-backup-run="${esc(systemId)}" ${b.isRunning ? "disabled" : ""}>Run Backup</button>
            ${b.isRunning ? `<button type="button" class="btn danger" data-backup-stop="${esc(systemId)}">Stop</button>` : ""}
            ${remote ? "" : `<button type="button" class="btn" data-open-dir="${esc(openDirTarget)}">Open Folder</button>`}
            <button type="button" class="btn" data-backup-settings="${esc(systemId)}">Settings</button>
            <button type="button" class="btn" data-backup-refresh="${esc(systemId)}">Refresh</button>
          </div>
          <small class="muted">Storage: ${backupLocation(b)}</small>
        </div>
        ${errors.length ? `<div class="callout backup-error" data-tone="red">
          <strong>Recent errors</strong>${errors.map((msg) => `<p>${esc(msg)}</p>`).join("")}
        </div>` : ""}

        <div class="split-view">
          <div class="card list-card">
            <div class="panel-head"><strong>Backups &amp; Restores</strong></div>
            <div class="item-list">${listHTML}</div>
          </div>
          <div class="card detail-card">${detailHTML}</div>
        </div>
      </div>
    `;

    const newList = root.querySelector(".item-list");
    if (newList) newList.scrollTop = prevListScroll;
    const newLog = $(`backup-log-${systemId}`);
    if (newLog) {
      newLog.scrollTop = (selectedItem?.status === "running" && wasLogAtBottom) ? newLog.scrollHeight : prevLogScroll;
    }
  }

  async function maybeFetchBackupItemDetail(systemId, force = false) {
    const b = state?.backups?.[systemId];
    if (!b) return;
    const sel = backupSelection[systemId];
    const item = b.items.find((i) => i.id === sel.itemId);
    if (!item) return;

    const isRunning = item.status === "running";
    if (!force && !isRunning && sel.detail && sel.detail.itemId === item.id) return;
    if (sel.loadingItem === item.id && !force) return;

    sel.loadingItem = item.id;
    try {
      const qs = new URLSearchParams({ itemId: item.id, date: item.date || "" }).toString();
      const detail = await api("GET", `./api/backups/${systemId}/item?${qs}`);
      if (backupSelection[systemId] === sel && sel.itemId === item.id) {
        sel.detailError = null;
        sel.detail = detail;
        renderBackupSystem(systemId);
      }
    } catch (err) {
      if (backupSelection[systemId] === sel && sel.itemId === item.id) {
        sel.detailError = { itemId: item.id, message: err.message };
        renderBackupSystem(systemId);
      }
    } finally {
      if (sel.loadingItem === item.id) sel.loadingItem = null;
    }
  }

  function openBackupSettingsSheet(systemId) {
    const b = state.backups[systemId];
    const isCurrentlyRemote = b.storageType === "okdisk";
    const wrap = document.createElement("div");
    wrap.className = "stack";
    wrap.innerHTML = `
      <div class="field">
        <label for="bs-storage">Backup storage</label>
        <select id="bs-storage" aria-describedby="bs-current">
          <option value="local"${isCurrentlyRemote ? "" : " selected"}>Local Disk</option>
          <option value="okdisk"${isCurrentlyRemote ? " selected" : ""}>OkDisk</option>
        </select>
        <small id="bs-current" class="muted">Current: ${backupLocation(b)}</small>
        <small id="bs-local-note" class="muted"${isCurrentlyRemote ? " hidden" : ""}>${
          isCurrentlyRemote
            ? "Switches back to this Mac's default local backup folder when saved."
            : `Uses the default local backup folder: <code>${esc(b.backupDirectoryPath)}</code>`
        }</small>
      </div>
      <div class="stack" id="bs-okdisk" hidden>
        <div class="field">
          <label for="bs-url">OkDisk URL</label>
          <div class="input-row">
            <input type="text" id="bs-url" spellcheck="false" autocapitalize="none" autocomplete="off"
              value="${esc(b.okDiskURL || "")}" placeholder="okdisk://host[:port][/Share/path]" aria-describedby="bs-help">
            <button type="button" class="btn" id="bs-connect">Connect</button>
          </div>
          <small id="bs-help" class="muted">Default share port: 8773. OkDisk uses plain HTTP. Use only on a trusted network. Backups require write access.</small>
        </div>
        <div class="field" id="bs-browser" hidden>
          <div class="split">
            <div>
              <strong class="subhead" id="bs-list-title" tabindex="-1"></strong>
              <code class="muted block" id="bs-browsing-url"></code>
            </div>
            <button type="button" class="btn" id="bs-up">Up</button>
          </div>
          <div id="bs-folders" class="card" role="group" aria-labelledby="bs-list-title"></div>
        </div>
        <div class="split callout" id="bs-selected-box">
          <div role="status"><strong>Selected folder</strong><code class="block" id="bs-selected"></code></div>
          <button type="button" class="btn" id="bs-clear" aria-label="Clear selected folder">Clear</button>
        </div>
      </div>
      <div class="callout backup-error" role="alert" id="bs-err" data-tone="red" hidden></div>
      <div class="field">
        <label for="bs-host">SSH Host</label>
        <input type="text" id="bs-host" value="${esc(b.remoteHost)}" spellcheck="false" placeholder="user@host.local">
      </div>
      <label class="check-row">
        <input type="checkbox" id="bs-enabled"${b.schedule.isEnabled ? " checked" : ""}>
        <span>Run automatically</span>
      </label>
      <div class="grid-3">
        <div class="field">
          <label for="bs-hours">Interval Hours (0–24)</label>
          <input type="number" id="bs-hours" min="0" max="24" value="${b.schedule.intervalHoursComponent}">
        </div>
        <div class="field">
          <label for="bs-mins">Interval Minutes (0–59)</label>
          <input type="number" id="bs-mins" min="0" max="59" value="${b.schedule.intervalMinuteComponent}">
        </div>
        <div class="field">
          <label for="bs-retention">Keep Backups (1–365)</label>
          <input type="number" id="bs-retention" min="1" max="365" value="${b.schedule.retentionCount}">
        </div>
      </div>
      <dl class="facts facts-divider">
        <dt>Next Backup</dt><dd>${esc(b.nextBackupCountdown)}</dd>
        <dt>Interval</dt><dd>${esc(b.schedule.intervalLabel)}</dd>
        <dt>Runner</dt><dd>In-app timer</dd>
        <dt>Original Cron</dt><dd><code>${esc(b.originalCron)}</code></dd>
        <dt>Original Schedule</dt><dd>${esc(b.originalSchedule)}</dd>
        <dt>Default Host</dt><dd><code>${esc(b.defaultRemoteHost)}</code></dd>
        <dt>Backup Script</dt><dd><code>${esc(b.backupScriptName)}</code></dd>
        <dt>Restore Script</dt><dd><code>${esc(b.restoreScriptName)}</code></dd>
      </dl>
    `;

    // Keep the draft in the sheet, independent of state polling. Only a saved
    // folder or a selectable browse response can supply the URL sent to Save.
    let selectedFolder = isCurrentlyRemote ? (b.okDiskURL || "") : "";
    let request = null;

    openSheet({
      tag: `${b.title} · Settings`,
      title: `${b.title} Settings`,
      bodyEl: wrap,
      onClose: () => {
        request?.abort();
        request = null;
      },
      buttons: [
        { label: "Cancel", onClick: closeSheet },
        {
          id: "bs-save",
          label: "Save",
          variant: "primary",
          onClick: async (btn) => {
            const host = $("bs-host").value.trim();
            const isEnabled = $("bs-enabled").checked;
            const hours = Math.min(24, Math.max(0, parseInt($("bs-hours").value, 10) || 0));
            const mins = Math.min(59, Math.max(0, parseInt($("bs-mins").value, 10) || 0));
            const intervalMinutes = Math.min(24 * 60, Math.max(1, hours * 60 + mins));
            const retentionCount = Math.min(365, Math.max(1, parseInt($("bs-retention").value, 10) || 30));

            const storageType = $("bs-storage").value;
            if (storageType === "okdisk" && !selectedFolder) {
              showError("Connect and choose an OkDisk folder before saving.");
              return;
            }
            error.hidden = true;
            btn.disabled = true;
            wrap.inert = true;
            try {
              await api("POST", `./api/backups/${systemId}/settings`, {
                storageType,
                okDiskURL: storageType === "okdisk" ? selectedFolder : "",
                remoteHost: host,
                isEnabled,
                intervalMinutes,
                retentionCount
              });
              if (wrap.isConnected) closeSheet();
              showToast(`${b.title} settings saved`, "green");
              refreshState();
            } catch (err) {
              if (!wrap.isConnected) return showToast(err.message, "red");
              wrap.inert = false;
              updateStorage();
              showError(err.message);
            }
          }
        }
      ]
    });

    const storage = $("bs-storage");
    const address = $("bs-url");
    const browser = $("bs-browser");
    const browsingUrl = $("bs-browsing-url");
    const selectedBox = $("bs-selected-box");
    const error = $("bs-err");
    const connect = $("bs-connect");
    const up = $("bs-up");
    const folders = $("bs-folders");
    const localNote = $("bs-local-note");

    function showError(message) {
      error.textContent = message;
      error.hidden = false;
      error.scrollIntoView({ block: "nearest" });
    }

    function updateStorage() {
      const remote = storage.value === "okdisk";
      $("bs-okdisk").hidden = !remote;
      localNote.hidden = remote;
      $("bs-save").disabled = remote && (!selectedFolder || !!request);
      $("bs-selected").textContent = request ? "Connecting…" : selectedFolder ||
        (browser.hidden ? "Connect to choose a folder." : "Open a share or folder to enable Save.");
      if (remote && selectedFolder && !request) selectedBox.dataset.tone = "green";
      else delete selectedBox.dataset.tone;
      $("bs-clear").disabled = !address.value && !selectedFolder;
      connect.disabled = !address.value.trim() || !!request;
      browser.inert = !!request;
    }

    async function browse(url) {
      if (!url) return;
      request?.abort();
      error.hidden = true;
      const controller = new AbortController();
      request = controller;
      updateStorage();
      try {
        const result = await api("POST", `./api/backups/${systemId}/browse`, { url }, controller.signal);
        if (controller.signal.aborted || !wrap.isConnected) return;
        if (result.error) throw new Error(result.error);
        const folderList = result.folders == null ? [] : result.folders;
        if (!result.url || !Array.isArray(folderList)) throw new Error("Invalid OkDisk listing.");
        const parentURL = typeof result.parentURL === "string" ? result.parentURL : "";
        address.value = result.url;
        browsingUrl.textContent = result.url;
        selectedFolder = result.selectable === true ? result.url : "";
        up.disabled = !parentURL;
        up.onclick = parentURL ? () => browse(parentURL) : null;
        const title = $("bs-list-title");
        title.textContent = parentURL ? "Folders" : "Shares";
        if (folderList.length) {
          folders.replaceChildren(...folderList.map((folder) => {
            const button = document.createElement("button");
            button.type = "button";
            button.className = "item";
            button.textContent = folder.name;
            button.onclick = () => browse(folder.url);
            return button;
          }));
        } else {
          folders.replaceChildren();
          folders.textContent = parentURL ? "No subfolders" : "No shares available";
        }
        folders.scrollTop = 0;
        browser.hidden = false;
        browser.inert = false;
        title.focus();
      } catch (err) {
        if (!controller.signal.aborted && wrap.isConnected) showError(err.message);
      } finally {
        if (request === controller && wrap.isConnected) {
          request = null;
          updateStorage();
        }
      }
    }

    function resetRequest() {
      request?.abort();
      request = null;
      error.hidden = true;
      updateStorage();
    }

    storage.onchange = resetRequest;
    address.oninput = () => {
      browser.hidden = true;
      selectedFolder = "";
      resetRequest();
    };
    address.onkeydown = (event) => {
      if (event.key === "Enter" && !event.isComposing) {
        event.preventDefault();
        if (!connect.disabled) connect.click();
      }
    };
    connect.onclick = () => browse(address.value.trim());
    $("bs-clear").onclick = () => {
      address.value = "";
      address.oninput();
      address.focus();
    };
    updateStorage();
    storage.focus();
  }

  function openBackupRestoreConfirm(systemId) {
    const b = state.backups[systemId];
    const sel = backupSelection[systemId];
    const item = b.items.find((i) => i.id === sel.itemId);
    if (!item?.canRestore || !item.date || b.isRunning) return;
    const option = b.restoreOptions.find((o) => o.id === sel.restoreOptionId) || b.restoreOptions[0];

    const body = document.createElement("div");
    body.className = "stack";
    body.innerHTML = `
      <div class="callout" data-tone="amber">
        <strong>Destructive remote restore</strong>
        <p>Restore source: ${backupLocation(b)}</p>
        <p>Restore <strong>${esc(option.title.toLowerCase())}</strong> on <code>${esc(b.remoteHost)}</code> from snapshot <code>${esc(item.title)}</code>.</p>
      </div>
    `;

    openSheet({
      tag: b.title,
      title: `Restore ${b.title}?`,
      bodyEl: body,
      buttons: [
        { label: "Cancel", onClick: closeSheet },
        {
          label: "Restore",
          variant: "danger",
          onClick: async (btn) => {
            const current = state.backups[systemId];
            if (sel !== backupSelection[systemId] ||
                current.storageType !== b.storageType ||
                current.backupDirectoryPath !== b.backupDirectoryPath ||
                current.remoteHost !== b.remoteHost ||
                current.isRunning ||
                !current.items.some((i) => i.id === item.id && i.date === item.date && i.canRestore)) {
              closeSheet();
              showToast("Restore settings or snapshots changed. Check the source and try again.", "red");
              return;
            }
            btn.disabled = true;
            try {
              const res = await api("POST", `./api/backups/${systemId}/restore`, {
                date: item.date,
                optionId: option.id,
                confirmed: true
              });
              if (res.itemId) sel.itemId = res.itemId;
              sel.detail = null;
              sel.detailError = null;
              if (body.isConnected) closeSheet();
              showToast(`Restore started for ${b.title}`, "green");
              refreshState();
            } catch (err) {
              btn.disabled = false;
              showToast(err.message, "red");
            }
          }
        }
      ]
    });
  }

  // MARK: - 6. DB Maintenance

  function renderDBMaintenance() {
    const db = state.dbMaintenance;
    const activeRun = db.runs.find((r) => r.id === db.activeRunId) || null;
    const cleanupRunning = db.isRunning && db.activeRunType !== "vacuum";
    const vacuumRunning = db.activeRunType === "vacuum";

    $("db-subtitle").textContent = `${db.remoteHost} · ${db.isRunning ? "Maintenance in progress" : db.nextRunCountdown}`;
    $("db-policy-summary").textContent = `Expire Code Project tool logs & images and web-search logs after ${db.schedule.retentionDays} days. All chat text is kept forever.`;

    const latest = activeRun || db.runs[0];
    if (latest) {
      setBadge("db-status-badge", "db-status-text", db.isStopping ? "Stopping…" : latest.statusTitle, toneForDBStatus(latest.status));
    } else {
      setBadge("db-status-badge", "db-status-text", "Idle", "muted");
    }

    $("db-persistence-error").hidden = !db.persistenceError;
    if (db.persistenceError) $("db-persistence-error-text").textContent = db.persistenceError;

    const cleanupBtn = $("db-cleanup-btn");
    cleanupBtn.textContent = cleanupRunning ? (db.isStopping ? "Stopping…" : "Stop") : "Start Manually";
    cleanupBtn.className = cleanupRunning ? "btn danger" : "btn primary";
    cleanupBtn.disabled = vacuumRunning || (cleanupRunning && db.isStopping);

    const vacBtn = $("db-vacuum-btn");
    vacBtn.textContent = vacuumRunning ? (db.isStopping ? "Stopping…" : "Stop") : "Vacuum";
    vacBtn.className = vacuumRunning ? "btn danger" : "btn";
    vacBtn.disabled = cleanupRunning || (vacuumRunning && db.isStopping);

    if (!selectedDBRunId || !db.runs.some((r) => r.id === selectedDBRunId)) {
      selectedDBRunId = db.activeRunId || db.runs[0]?.id || null;
    }

    for (const run of db.runs) {
      if (typeof run.log === "string") dbRunLogCache[run.id] = run.log;
    }

    const listEl = $("db-run-list");
    const prevListScroll = listEl.scrollTop;
    if (db.runs.length === 0) {
      listEl.innerHTML = `<div class="empty"><strong>No runs yet</strong></div>`;
    } else {
      listEl.innerHTML = db.runs.map((run) => `
        <button type="button" class="item" data-db-run="${esc(run.id)}"
          data-tone="${toneForDBStatus(run.status)}" aria-selected="${run.id === selectedDBRunId}">
          <span class="bar"></span>
          <span class="body">
            <span class="title">${esc(run.runTypeTitle)}</span>
            <span class="meta">${esc(run.startedAtDisplay)}</span>
            <span class="meta">${esc(run.triggerTitle)} · ${esc(run.statusTitle)}</span>
          </span>
        </button>
      `).join("");
      listEl.scrollTop = prevListScroll;
    }

    const detailEl = $("db-run-detail");
    const run = db.runs.find((r) => r.id === selectedDBRunId);
    if (!run) {
      detailEl.innerHTML = `
        <div class="empty">
          <strong>No Maintenance Runs</strong>
          <p>Start manually or enable daily maintenance in Settings. Run details and logs appear here.</p>
        </div>
      `;
      return;
    }

    const prevLogEl = $("db-log-console");
    const prevLogScroll = prevLogEl ? prevLogEl.scrollTop : 0;
    const wasAtBottom = prevLogEl ? (prevLogEl.scrollHeight - prevLogEl.scrollTop - prevLogEl.clientHeight < 36) : true;

    const configLine = run.configuration
      ? `${run.configuration.remoteHost} · ${run.triggerTitle}${run.runType === "vacuum" ? "" : ` · ${run.configuration.retentionDays}-day retention`}`
      : "";

    let reportHTML = "";
    if (run.report) {
      const rep = run.report;
      const lines = [];
      if (typeof rep.historyDeletedTotal === "number") {
        lines.push(`<div>${rep.historyDeletedTotal} tool-history records removed or cleared.</div>`);
      }
      if (rep.images) {
        lines.push(`<div>${rep.images.deleted} images removed · ${esc(rep.images.deletedBytesFormatted)} reclaimed</div>`);
        lines.push(`<small class="muted">${rep.images.examined} images examined · ${rep.images.protectedCount} protected or skipped</small>`);
        if (rep.images.needsAnotherPass) {
          lines.push(`<div class="tone-amber">Image cleanup needs another pass. See logs for protection reasons or errors.</div>`);
        }
      }
      if (rep.databaseCheck === "ok") {
        const msg = rep.compaction === "vacuum"
          ? "Database checked and vacuumed."
          : rep.compaction === "optimize-passive-checkpoint"
            ? "Database checked, optimized and checkpointed."
            : "Database check passed.";
        lines.push(`<small class="muted">${msg}</small>`);
      }
      if (rep.restorationFailed) {
        lines.push(`<div class="tone-red">Service restart failed — restore the configured writers manually.</div>`);
      }
      if (rep.error) {
        lines.push(`<div class="tone-amber"><code>${esc(rep.error)}</code></div>`);
      }
      reportHTML = lines.join("");
    }

    const logText = dbRunLogCache[run.id] ?? run.log ?? "Loading logs…";

    detailEl.innerHTML = `
      <div class="panel-head">
        <div>
          <strong>${esc(run.runTypeTitle)}</strong>
          <small class="block muted">${esc(formatDuration(run.durationSeconds))}${run.isRunning ? " elapsed" : ""}</small>
        </div>
        <span class="badge" data-tone="${toneForDBStatus(run.status)}"><i></i><span>${esc(run.statusTitle)}</span></span>
      </div>
      <div class="panel-body stack">
        <div class="report-box">
          ${configLine ? `<div><code>${esc(configLine)}</code></div>` : ""}
          ${run.exitCode !== null && run.exitCode !== undefined ? `<small class="muted">Exit code: ${esc(run.exitCode)}</small>` : ""}
          ${run.isRunning ? `<small class="muted">${db.isStopping ? "Waiting for safe shutdown. Do not force-quit CC." : "Live progress below; final counts appear when this run finishes."}</small>` : ""}
          ${reportHTML}
        </div>
        <div class="stack">
          <div class="split">
            <strong class="subhead">${run.isRunning ? "Live Logs" : "Logs"}</strong>
            <button type="button" class="btn" data-copy-from="db-log-console">Copy</button>
          </div>
          <pre class="console" id="db-log-console">${esc(logText || "Waiting for output…")}</pre>
        </div>
      </div>
    `;

    const newLog = $("db-log-console");
    if (newLog) {
      newLog.scrollTop = (run.isRunning && wasAtBottom) ? newLog.scrollHeight : prevLogScroll;
    }
  }

  function openDBSettingsSheet() {
    const db = state.dbMaintenance;
    const wrap = document.createElement("div");
    wrap.className = "stack";
    wrap.innerHTML = `
      <div class="field">
        <label for="dbs-host">SSH Host</label>
        <input type="text" id="dbs-host" value="${esc(db.remoteHost)}" spellcheck="false" placeholder="user@hostname or SSH alias">
        <small class="muted">The database server, reachable from the machine running OkBrainCC.</small>
      </div>
      <label class="check-row">
        <input type="checkbox" id="dbs-enabled"${db.schedule.isEnabled ? " checked" : ""}>
        <span>Automatic daily maintenance</span>
      </label>
      <div class="field">
        <label for="dbs-retention">Delete items older than (days, 1–365)</label>
        <input type="number" id="dbs-retention" min="1" max="365" value="${db.schedule.retentionDays}">
        <small class="muted">Code Project tool logs and images, plus web-search tool logs. All chat text is always kept.</small>
      </div>
      <details class="sub-disclosure">
        <summary>Advanced paths &amp; Vacuum services</summary>
        <div class="sub-body stack">
          <div class="field">
            <label for="dbs-database">Database path</label>
            <input type="text" id="dbs-database" value="${esc(db.safety.database)}" spellcheck="false">
          </div>
          <div class="field">
            <label for="dbs-uploads">Uploads directory</label>
            <input type="text" id="dbs-uploads" value="${esc(db.safety.uploadsDirectory)}" spellcheck="false">
          </div>
          <div class="field">
            <label for="dbs-writers">Writer services (Vacuum only)</label>
            <input type="text" id="dbs-writers" value="${esc(db.safety.writerServices)}" spellcheck="false">
            <small class="muted">Space-separated systemd services. Vacuum asks for downtime confirmation each time.</small>
          </div>
        </div>
      </details>
      <div class="callout" id="dbs-err" data-tone="red" hidden></div>
    `;

    openSheet({
      tag: "DB Maintenance",
      title: "DB Maintenance Settings",
      bodyEl: wrap,
      buttons: [
        { label: "Cancel", onClick: closeSheet },
        {
          label: "Save",
          variant: "primary",
          onClick: async () => {
            try {
              await api("POST", "./api/db-maintenance/settings", {
                remoteHost: $("dbs-host").value,
                isEnabled: $("dbs-enabled").checked,
                retentionDays: Math.min(365, Math.max(1, parseInt($("dbs-retention").value, 10) || 10)),
                database: $("dbs-database").value,
                uploadsDirectory: $("dbs-uploads").value,
                writerServices: $("dbs-writers").value
              });
              closeSheet();
              showToast("DB Maintenance settings saved", "green");
              refreshState();
            } catch (err) {
              const errEl = $("dbs-err");
              errEl.textContent = err.message;
              errEl.hidden = false;
            }
          }
        }
      ]
    });
  }

  function openVacuumConfirmSheet() {
    const db = state.dbMaintenance;
    const body = document.createElement("div");
    body.className = "stack";
    body.innerHTML = `
      <div class="callout" data-tone="amber">
        <strong>Offline Vacuum requires downtime</strong>
        <p>On <code>${esc(db.remoteHost)}</code>, this temporarily stops <code>${esc(db.safety.writerServices)}</code> and restores previously running services afterward.</p>
        <p>Confirm these services cover all database writers and downtime is OK. Vacuum reclaims disk space; it does not delete chats or run retention cleanup.</p>
      </div>
    `;

    openSheet({
      tag: "DB Maintenance",
      title: "Vacuum Database?",
      bodyEl: body,
      buttons: [
        { label: "Cancel", onClick: closeSheet },
        {
          label: "Run Vacuum",
          variant: "danger",
          onClick: async () => {
            try {
              const res = await api("POST", "./api/db-maintenance/vacuum", { confirmed: true });
              if (res.runId) selectedDBRunId = res.runId;
              closeSheet();
              showToast("Vacuum started", "green");
              refreshState();
            } catch (err) {
              showToast(err.message, "red");
            }
          }
        }
      ]
    });
  }

  // MARK: - 7. Local AI

  function renderLocalAI() {
    const ai = state.localAI;
    setBadge("ai-status-badge", "ai-status-text", ai.statusTitle, ai.statusTone || "muted");
    $("ai-status-message").textContent = ai.message || "";

    const showStop = ai.canStop || ai.activity === "stopping";
    $("ai-start-btn").hidden = showStop;
    $("ai-stop-btn").hidden = !showStop;
    $("ai-start-btn").disabled = ai.busy || ai.needsConfiguration || !ai.endpoint;
    $("ai-stop-btn").disabled = !ai.canStop;

    if (ai.endpoint) {
      $("ai-endpoint-box").hidden = false;
      $("ai-endpoint-error").hidden = true;
      $("ai-endpoint-url").value = ai.endpoint.baseURL;
      $("ai-loopback-note").hidden = !ai.endpoint.isLoopback;
      $("ai-network-warn").hidden = ai.endpoint.isLoopback;
      if (!ai.endpoint.isLoopback) $("ai-network-warn").textContent = ai.networkWarning;
    } else {
      $("ai-endpoint-box").hidden = true;
      $("ai-endpoint-error").hidden = !ai.endpointError;
      if (ai.endpointError) $("ai-endpoint-error").textContent = ai.endpointError;
    }

    $("ai-console-note").textContent = ai.isActive
      ? "Live · Request status only. No prompts or replies."
      : "Recent output stays here until you quit the app.";
    const follow = $("ai-console-follow").checked;
    updateConsoleText($("ai-server-console"), ai.serverConsole, "Start the server to see activity here.", follow);
    $("ai-console-copy-btn").disabled = !ai.serverConsole;

    $("ai-check-btn").disabled = ai.busy || !ai.supportsMLX;
    $("ai-runtime-summary").textContent = `Runtime · ${ai.runtimeReady ? "Ready" : "MLX"}`;
    $("ai-model-summary").textContent = ai.settings.modelPath ? "Chat Model · Selected" : "Chat Model · Not Selected";

    if (!disclosureInit.localAI) {
      disclosureInit.localAI = true;
      $("ai-runtime-details").open = !ai.runtimeReady;
      $("ai-model-details").open = ai.runtimeReady && !ai.settings.modelPath;
      $("ai-network-details").open = !ai.endpoint;
    }
    if (ai.activity === "setup") {
      $("ai-runtime-details").open = true;
    }

    const isSettingUp = ai.activity === "setup";
    $("ai-setup-btn").hidden = isSettingUp;
    $("ai-cancel-setup-btn").hidden = !isSettingUp;
    $("ai-setup-btn").textContent = ai.runtimeReady ? "Reinstall MLX" : "Set Up MLX";
    $("ai-setup-btn").disabled = ai.busy || !ai.supportsMLX;
    $("ai-cancel-setup-btn").disabled = ai.setupCancelling;

    $("ai-mlx-note").textContent = ai.supportsMLX
      ? "Setup downloads private Python and MLX packages. It does not request Touch ID, Keychain access, administrator privileges, or macOS permissions."
      : "MLX requires OkBrainCC to run natively on an Apple silicon Mac.";

    $("ai-setup-failure").hidden = !ai.setupFailure;
    if (ai.setupFailure) {
      $("ai-setup-failure-step").textContent = `MLX setup failed · Step: ${ai.setupFailure.step}`;
      $("ai-setup-failure-reason").textContent = ai.setupFailure.reason;
    }

    const hasSetupConsole = !!(ai.setupConsole && ai.setupConsole.length > 0);
    $("ai-setup-console-wrap").hidden = !hasSetupConsole;
    if (hasSetupConsole) updateConsoleText($("ai-setup-console"), ai.setupConsole, "Waiting for setup output…");

    $("ai-download-btn").disabled = ai.busy || !ai.runtimeReady;
    $("ai-choose-model-btn").disabled = ai.busy;
    $("ai-model-link").href = `https://huggingface.co/${ai.modelRepo}`;

    if (!dirty.aiModel) {
      $("ai-model-path").value = ai.settings.modelPath || "";
      $("ai-model-id").value = ai.settings.modelID || "";
    }
    $("ai-model-path").disabled = ai.busy;
    $("ai-model-id").disabled = ai.busy;
    $("ai-save-model-btn").disabled = ai.busy;

    if (!dirty.aiNetwork) {
      $("ai-bind-ip").value = ai.settings.bindIP || "";
      $("ai-port").value = ai.settings.port || "";
    }
    $("ai-bind-ip").disabled = ai.busy;
    $("ai-port").disabled = ai.busy;
    $("ai-save-network-btn").disabled = ai.busy;

    const hasDiag = !!(ai.logs && ai.logs.length > 0);
    $("ai-diag-details").hidden = !hasDiag;
    if (hasDiag) updateConsoleText($("ai-diag-logs"), ai.logs, "");
  }

  function openLocalAINetworkConfirm(baseURL, warning) {
    const body = document.createElement("div");
    body.className = "stack";
    body.innerHTML = `
      <div class="callout" data-tone="amber">
        <strong><code>${esc(baseURL)}</code></strong>
        <p>${esc(warning)}</p>
      </div>
    `;

    openSheet({
      tag: "Local AI",
      title: "Start Local AI on a network address?",
      bodyEl: body,
      buttons: [
        { label: "Cancel", onClick: closeSheet },
        {
          label: "Start on Trusted Network",
          variant: "primary",
          onClick: async () => {
            try {
              await api("POST", "./api/local-ai/start", {
                bindIP: $("ai-bind-ip").value,
                port: $("ai-port").value,
                modelID: $("ai-model-id").value,
                confirmNonLoopback: true,
                expectedBaseURL: baseURL
              });
              dirty.aiNetwork = false;
              dirty.aiModel = false;
              closeSheet();
              showToast("Starting Local AI…", "green");
              refreshState();
            } catch (err) {
              showToast(err.message, "red");
            }
          }
        }
      ]
    });
  }

  // MARK: - Event Wiring

  function wireEvents() {
    window.addEventListener("hashchange", () => selectSection(sectionFromHash(), false));

    for (const link of document.querySelectorAll(".nav-item")) {
      link.addEventListener("click", (e) => {
        e.preventDefault();
        selectSection(link.dataset.nav, true);
      });
    }

    $("global-refresh").addEventListener("click", () => {
      refreshState(true);
      if (activeSection === "observability") observability.refresh();
    });

    // Close modal sheet
    document.addEventListener("click", (e) => {
      if (e.target.closest("[data-close-sheet]")) closeSheet();
    });
    document.addEventListener("keydown", (e) => {
      if (e.key === "Escape" && !$("sheet").hidden) closeSheet();
    });

    // Generic copy buttons & open-dir buttons & backup delegated clicks
    document.addEventListener("click", async (e) => {
      const copyBtn = e.target.closest("[data-copy-from]");
      if (copyBtn) {
        const src = $(copyBtn.dataset.copyFrom);
        copyText(src ? src.textContent : "", "Copied output");
        return;
      }

      const openDirBtn = e.target.closest("[data-open-dir]");
      if (openDirBtn) {
        try {
          await api("POST", "./api/system/open-dir", { target: openDirBtn.dataset.openDir });
        } catch (err) {
          showToast(err.message, "red");
        }
        return;
      }

      const pickFileBtn = e.target.closest("[data-pick-file]");
      if (pickFileBtn) {
        const input = $(pickFileBtn.dataset.pickFile);
        try {
          const res = await api("POST", "./api/system/pick-path", { kind: "file", currentPath: input.value });
          if (!res.cancelled && res.path) {
            input.value = res.path;
            dirty.okproxy = true;
          }
        } catch (err) {
          showToast(err.message, "red");
        }
        return;
      }

      // Backup delegated actions
      const bSelect = e.target.closest("[data-backup-select]");
      if (bSelect) {
        const sys = bSelect.dataset.backupSelect;
        if (backupSelection[sys]) {
          backupSelection[sys].itemId = bSelect.dataset.itemId;
          backupSelection[sys].detail = null;
          backupSelection[sys].detailError = null;
        }
        renderBackupSystem(sys);
        maybeFetchBackupItemDetail(sys, true);
        return;
      }

      const bRun = e.target.closest("[data-backup-run]");
      if (bRun) {
        const sys = bRun.dataset.backupRun;
        try {
          const res = await api("POST", `./api/backups/${sys}/run`);
          if (backupSelection[sys]) {
            if (res.itemId) backupSelection[sys].itemId = res.itemId;
            backupSelection[sys].detail = null;
            backupSelection[sys].detailError = null;
          }
          showToast("Backup started", "green");
          refreshState();
        } catch (err) {
          showToast(err.message, "red");
        }
        return;
      }

      const bStop = e.target.closest("[data-backup-stop]");
      if (bStop) {
        const sys = bStop.dataset.backupStop;
        try {
          await api("POST", `./api/backups/${sys}/stop`);
          showToast("Stop requested");
          refreshState();
        } catch (err) {
          showToast(err.message, "red");
        }
        return;
      }

      const bRefresh = e.target.closest("[data-backup-refresh]");
      if (bRefresh) {
        const sys = bRefresh.dataset.backupRefresh;
        try {
          await api("POST", `./api/backups/${sys}/refresh`);
          if (backupSelection[sys]) {
            backupSelection[sys].detail = null;
            backupSelection[sys].detailError = null;
          }
          showToast("Refreshing backups…");
          refreshState();
        } catch (err) {
          showToast(err.message, "red");
        }
        return;
      }

      const bSettings = e.target.closest("[data-backup-settings]");
      if (bSettings) {
        openBackupSettingsSheet(bSettings.dataset.backupSettings);
        return;
      }

      const bRestore = e.target.closest("[data-backup-restore]");
      if (bRestore) {
        openBackupRestoreConfirm(bRestore.dataset.backupRestore);
        return;
      }

      const dbRunBtn = e.target.closest("[data-db-run]");
      if (dbRunBtn) {
        selectedDBRunId = dbRunBtn.dataset.dbRun;
        renderDBMaintenance();
        if (!dbRunLogCache[selectedDBRunId]) {
          api("GET", `./api/db-maintenance/runs/${selectedDBRunId}`)
            .then((run) => {
              if (typeof run.log === "string") dbRunLogCache[run.id] = run.log;
              renderDBMaintenance();
            })
            .catch(() => {});
        }
      }
    });

    document.addEventListener("change", (e) => {
      const scopeSel = e.target.closest("[data-backup-scope]");
      if (scopeSel) {
        backupSelection[scopeSel.dataset.backupScope].restoreOptionId = scopeSel.value;
      }
    });

    // 1. Start OKRun
    $("okrun-autorun").addEventListener("change", async (e) => {
      try {
        await api("POST", "./api/okrun/settings", { autorunEnabled: e.target.checked });
        showToast("Auto-start updated", "green");
        refreshState();
      } catch (err) {
        showToast(err.message, "red");
      }
    });
    $("okrun-path").addEventListener("input", () => { dirty.okrunPath = true; });
    $("okrun-save-btn").addEventListener("click", async () => {
      try {
        await api("POST", "./api/okrun/settings", { appPath: $("okrun-path").value });
        dirty.okrunPath = false;
        showToast("Application path saved", "green");
        refreshState();
      } catch (err) {
        showToast(err.message, "red");
      }
    });
    $("okrun-reset-btn").addEventListener("click", async () => {
      try {
        await api("POST", "./api/okrun/settings", { resetDefault: true });
        dirty.okrunPath = false;
        showToast("Reset to default path");
        refreshState();
      } catch (err) {
        showToast(err.message, "red");
      }
    });
    $("okrun-choose-btn").addEventListener("click", async () => {
      try {
        const res = await api("POST", "./api/system/pick-path", { kind: "okrun-app", currentPath: $("okrun-path").value });
        if (!res.cancelled && res.path) {
          $("okrun-path").value = res.path;
          await api("POST", "./api/okrun/settings", { appPath: res.path });
          dirty.okrunPath = false;
          showToast("Application selected", "green");
          refreshState();
        }
      } catch (err) {
        showToast(err.message, "red");
      }
    });
    $("okrun-start-btn").addEventListener("click", async () => {
      try {
        if (dirty.okrunPath) {
          await api("POST", "./api/okrun/settings", { appPath: $("okrun-path").value });
          dirty.okrunPath = false;
        }
        await api("POST", "./api/okrun/start");
        showToast("OkrunVM started", "green");
        refreshState();
      } catch (err) {
        showToast(err.message, "red");
        refreshState();
      }
    });

    // 2. OKProxy
    for (const id of ["okproxy-server-host", "okproxy-target-host", "okproxy-multipath", "okproxy-cert", "okproxy-key", "okproxy-ca"]) {
      $(id).addEventListener("input", () => { dirty.okproxy = true; renderOKProxy(); });
      $(id).addEventListener("change", () => { dirty.okproxy = true; renderOKProxy(); });
    }
    $("okproxy-config-form").addEventListener("submit", async (e) => {
      e.preventDefault();
      try {
        await api("POST", "./api/okproxy/settings", readOKProxyDraft());
        dirty.okproxy = false;
        showToast("OKProxy configuration saved", "green");
        refreshState();
      } catch (err) {
        showToast(err.message, "red");
      }
    });
    $("okproxy-enabled").addEventListener("change", async (e) => {
      try {
        const payload = { enabled: e.target.checked };
        if (e.target.checked) payload.settings = readOKProxyDraft();
        await api("POST", "./api/okproxy/enabled", payload);
        dirty.okproxy = false;
        refreshState();
      } catch (err) {
        showToast(err.message, "red");
        refreshState();
      }
    });
    $("okproxy-start-btn").addEventListener("click", async () => {
      try {
        await api("POST", "./api/okproxy/start", { settings: readOKProxyDraft() });
        dirty.okproxy = false;
        showToast("Starting OKProxy…", "green");
        refreshState();
      } catch (err) {
        showToast(err.message, "red");
      }
    });
    $("okproxy-stop-btn").addEventListener("click", async () => {
      try {
        await api("POST", "./api/okproxy/stop");
        showToast("Stopping OKProxy…");
        refreshState();
      } catch (err) {
        showToast(err.message, "red");
      }
    });
    $("okproxy-install-node-btn").addEventListener("click", () => api("POST", "./api/okproxy/install-node").then(() => refreshState()).catch((e) => showToast(e.message, "red")));
    $("okproxy-update-node-btn").addEventListener("click", () => api("POST", "./api/okproxy/update-node").then(() => refreshState()).catch((e) => showToast(e.message, "red")));
    $("okproxy-setup-btn").addEventListener("click", () => {
      const ep = state?.okproxy?.isInstalled ? "./api/okproxy/update" : "./api/okproxy/setup";
      api("POST", ep).then(() => refreshState()).catch((e) => showToast(e.message, "red"));
    });
    $("okproxy-refresh-btn").addEventListener("click", () => api("POST", "./api/okproxy/refresh").then(() => refreshState(true)).catch((e) => showToast(e.message, "red")));
    $("okproxy-log-refresh-btn").addEventListener("click", () => api("POST", "./api/okproxy/refresh").then(() => refreshState(true)).catch((e) => showToast(e.message, "red")));
    $("okproxy-open-install-btn").addEventListener("click", () => api("POST", "./api/system/open-dir", { target: "okproxy-install" }).catch((e) => showToast(e.message, "red")));
    $("okproxy-open-logs-btn").addEventListener("click", () => api("POST", "./api/system/open-dir", { target: "okproxy-logs" }).catch((e) => showToast(e.message, "red")));

    // 3. Local Switch
    for (const id of ["switch-host", "switch-port", "switch-status-port"]) {
      $(id).addEventListener("input", () => { dirty.localSwitch = true; renderSwitch(); });
    }
    $("switch-config-form").addEventListener("submit", async (e) => {
      e.preventDefault();
      try {
        await api("POST", "./api/switch/settings", readSwitchDraft());
        dirty.localSwitch = false;
        showToast("Local Switch configuration saved", "green");
        refreshState();
      } catch (err) {
        showToast(err.message, "red");
      }
    });
    $("switch-enabled").addEventListener("change", async (e) => {
      try {
        const payload = { enabled: e.target.checked };
        if (e.target.checked) payload.settings = readSwitchDraft();
        await api("POST", "./api/switch/enabled", payload);
        dirty.localSwitch = false;
        refreshState();
      } catch (err) {
        showToast(err.message, "red");
        refreshState();
      }
    });
    $("switch-start-btn").addEventListener("click", async () => {
      try {
        await api("POST", "./api/switch/start", { settings: readSwitchDraft() });
        dirty.localSwitch = false;
        showToast("Starting Local Switch…", "green");
        refreshState();
      } catch (err) {
        showToast(err.message, "red");
      }
    });
    $("switch-stop-btn").addEventListener("click", async () => {
      try {
        await api("POST", "./api/switch/stop");
        showToast("Stopping Local Switch…");
        refreshState();
      } catch (err) {
        showToast(err.message, "red");
      }
    });
    $("switch-install-node-btn").addEventListener("click", () => api("POST", "./api/switch/install-node").then(() => refreshState()).catch((e) => showToast(e.message, "red")));
    $("switch-update-node-btn").addEventListener("click", () => api("POST", "./api/switch/update-node").then(() => refreshState()).catch((e) => showToast(e.message, "red")));
    $("switch-setup-btn").addEventListener("click", () => {
      const ep = state?.localSwitch?.isInstalled ? "./api/switch/update" : "./api/switch/setup";
      api("POST", ep).then(() => refreshState()).catch((e) => showToast(e.message, "red"));
    });
    $("switch-refresh-btn").addEventListener("click", () => api("POST", "./api/switch/refresh").then(() => refreshState(true)).catch((e) => showToast(e.message, "red")));
    $("switch-log-refresh-btn").addEventListener("click", () => api("POST", "./api/switch/refresh").then(() => refreshState(true)).catch((e) => showToast(e.message, "red")));
    $("switch-open-install-btn").addEventListener("click", () => api("POST", "./api/system/open-dir", { target: "switch-install" }).catch((e) => showToast(e.message, "red")));
    $("switch-open-logs-btn").addEventListener("click", () => api("POST", "./api/system/open-dir", { target: "switch-logs" }).catch((e) => showToast(e.message, "red")));

    // 6. DB Maintenance
    $("db-settings-btn").addEventListener("click", () => openDBSettingsSheet());
    $("db-cleanup-btn").addEventListener("click", async () => {
      const db = state?.dbMaintenance;
      const cleanupRunning = db?.isRunning && db.activeRunType !== "vacuum";
      try {
        if (cleanupRunning) {
          await api("POST", "./api/db-maintenance/stop");
          showToast("Stop requested");
        } else {
          const res = await api("POST", "./api/db-maintenance/cleanup");
          if (res.runId) selectedDBRunId = res.runId;
          showToast("DB cleanup started", "green");
        }
        refreshState();
      } catch (err) {
        showToast(err.message, "red");
      }
    });
    $("db-vacuum-btn").addEventListener("click", async () => {
      const db = state?.dbMaintenance;
      if (db?.activeRunType === "vacuum") {
        try {
          await api("POST", "./api/db-maintenance/stop");
          showToast("Stop requested");
          refreshState();
        } catch (err) {
          showToast(err.message, "red");
        }
      } else {
        openVacuumConfirmSheet();
      }
    });
    $("db-refresh-btn").addEventListener("click", () => api("POST", "./api/db-maintenance/refresh").then(() => refreshState(true)).catch((e) => showToast(e.message, "red")));

    // 7. Local AI
    $("ai-copy-url-btn").addEventListener("click", () => copyText($("ai-endpoint-url").value, "API Base URL copied"));
    $("ai-console-copy-btn").addEventListener("click", () => copyText(state?.localAI?.serverConsole || "", "Server output copied"));
    $("ai-server-console").addEventListener("scroll", () => {
      const el = $("ai-server-console");
      const atBottom = el.scrollHeight - el.scrollTop - el.clientHeight < 24;
      if (!atBottom && $("ai-console-follow").checked) {
        $("ai-console-follow").checked = false;
      }
    });
    $("ai-console-follow").addEventListener("change", () => {
      if ($("ai-console-follow").checked) {
        const el = $("ai-server-console");
        el.scrollTop = el.scrollHeight;
      }
    });

    $("ai-check-btn").addEventListener("click", () => api("POST", "./api/local-ai/check").then(() => refreshState()).catch((e) => showToast(e.message, "red")));
    $("ai-setup-btn").addEventListener("click", () => api("POST", "./api/local-ai/setup").then(() => refreshState()).catch((e) => showToast(e.message, "red")));
    $("ai-cancel-setup-btn").addEventListener("click", () => api("POST", "./api/local-ai/cancel-setup").then(() => refreshState()).catch((e) => showToast(e.message, "red")));
    $("ai-download-btn").addEventListener("click", () => api("POST", "./api/local-ai/download").then(() => refreshState()).catch((e) => showToast(e.message, "red")));

    $("ai-choose-model-btn").addEventListener("click", async () => {
      try {
        const res = await api("POST", "./api/system/pick-path", { kind: "directory", currentPath: $("ai-model-path").value });
        if (!res.cancelled && res.path) {
          await api("POST", "./api/local-ai/select-model", { path: res.path });
          dirty.aiModel = false;
          showToast("Model folder selected", "green");
          refreshState();
        }
      } catch (err) {
        showToast(err.message, "red");
      }
    });

    $("ai-model-path").addEventListener("input", () => { dirty.aiModel = true; });
    $("ai-model-id").addEventListener("input", () => { dirty.aiModel = true; });
    $("ai-save-model-btn").addEventListener("click", async () => {
      try {
        await api("POST", "./api/local-ai/settings", {
          modelPath: $("ai-model-path").value,
          modelID: $("ai-model-id").value
        });
        dirty.aiModel = false;
        showToast("Model settings saved", "green");
        refreshState();
      } catch (err) {
        showToast(err.message, "red");
      }
    });

    $("ai-bind-ip").addEventListener("input", () => { dirty.aiNetwork = true; });
    $("ai-port").addEventListener("input", () => { dirty.aiNetwork = true; });
    $("ai-network-form").addEventListener("submit", async (e) => {
      e.preventDefault();
      try {
        await api("POST", "./api/local-ai/settings", {
          bindIP: $("ai-bind-ip").value,
          port: $("ai-port").value
        });
        dirty.aiNetwork = false;
        showToast("Network settings saved", "green");
        refreshState();
      } catch (err) {
        showToast(err.message, "red");
      }
    });

    $("ai-start-btn").addEventListener("click", async () => {
      try {
        await api("POST", "./api/local-ai/start", {
          bindIP: $("ai-bind-ip").value,
          port: $("ai-port").value,
          modelID: $("ai-model-id").value
        });
        dirty.aiNetwork = false;
        dirty.aiModel = false;
        showToast("Starting Local AI…", "green");
        refreshState();
      } catch (err) {
        if (err.status === 409 && err.data?.requiresConfirmation) {
          openLocalAINetworkConfirm(err.data.baseURL, err.data.warning);
        } else {
          showToast(err.message, "red");
        }
      }
    });

    $("ai-stop-btn").addEventListener("click", async () => {
      try {
        await api("POST", "./api/local-ai/stop");
        showToast("Stopping Local AI…");
        refreshState();
      } catch (err) {
        showToast(err.message, "red");
      }
    });

    document.addEventListener("visibilitychange", () => {
      if (!document.hidden) refreshState();
    });
  }

  function start() {
    wireEvents();
    selectSection(sectionFromHash(), true);
    refreshState();
    pollTimer = setInterval(() => {
      if (!document.hidden) refreshState();
    }, 1500);
  }

  start();
})();
