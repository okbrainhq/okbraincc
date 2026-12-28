// Separate from the fast local /state poll: a snapshot request may open SSH.
"use strict";
function createObservability({ api, copyText, setBadge, esc, showToast }) {
  const $ = name => document.getElementById(`obs-${name}`);
  const base = "./api/observability/";
  const visible = () => active && !document.hidden;
  let active = false, timer, expiry, request, saving = false;
  let settings, snapshot, pinned, samples = [], events = [];
  let status = "Loading";

  const states = {
    loading: ["Loading", "blue", "Reading snapshot…"],
    disabled: ["Off", "muted", "Enable reads and save the connection to see history. Nothing is read while off."],
    live: ["Live", "green", ""],
    stale: ["Stale", "amber", "Snapshot time differs by more than 45 seconds. Check the collector and both clocks. Showing saved history."],
    stopped: ["Stopped", "red", "The service has stopped. Showing final history."],
    stopping: ["Stopping", "amber", "Service shutdown in progress. These readings are not live."],
    empty: ["No samples", "muted", "Waiting for the first sample. The producer samples every 10 seconds."],
    offline: ["Offline", "red", "Cannot read the snapshot. Verify direct SSH access, the known host key and private file permissions."],
    timeout: ["Timeout", "red", "Snapshot read timed out. Check connectivity."],
    invalid: ["Invalid snapshot", "red", "Expected OKBrain snapshot v1, up to 512 KiB. Check the standalone Go collector."],
    changed: ["Settings changed", "amber", "Refresh to load the new connection settings."],
    busy: ["Busy", "amber", "Another read is in progress. Retrying automatically."],
    error: ["Error", "red", "Control Center unavailable. Refresh or reopen the page."]
  };

  function present(key) {
    const [label, tone, note] = states[key];
    status = label;
    setBadge("obs-badge", "obs-state", settings?.mock && key === "live" ? "Demo" : label, tone);
    document.querySelector('[data-nav-dot="observability"]').dataset.tone = tone;
    $("message").hidden = !note;
    $("message").dataset.tone = tone;
    $("message").textContent = note + (snapshot && ["offline", "timeout", "invalid", "busy", "error"].includes(key) ? " Showing last successful read." : "");
    render();
  }

  function clearData() {
    snapshot = pinned = null;
    samples = events = [];
    $("plots").replaceChildren();
    $("log").replaceChildren();
    $("data").hidden = true;
    $("stamp").textContent = "Read-only server and application history";
  }

  function stop() {
    clearTimeout(timer);
    clearTimeout(expiry);
    request?.abort();
    request = null;
    $("refresh").disabled = false;
    $("refresh").textContent = "Refresh";
  }

  function configure(value) {
    if (settings?.revision !== value.revision) {
      clearData();
      $("host").value = value.host;
      $("enabled").checked = value.enabled;
      $("settings").open = !value.enabled;
    }
    settings = value;
    $("settings").hidden = false;
    $("demo").hidden = !value.mock;
    if (value.mock) $("help").textContent = "Mock mode · Enable and save to preview synthetic history. No SSH or disk writes.";
  }

  async function refresh() {
    if (!visible() || request || saving) return;
    clearTimeout(timer);
    const controller = request = new AbortController();
    const { signal } = controller;
    $("refresh").disabled = true;
    $("refresh").textContent = "Reading…";
    if (!snapshot || (status === "Live" && Date.now() - Date.parse(snapshot.generated_at) > 45000)) present("loading");
    try {
      if (!settings) {
        const value = await api("GET", base + "settings", undefined, signal);
        if (signal.aborted || !visible()) return;
        configure(value);
      }
      if (!settings.enabled) return present("disabled");
      const result = await api("POST", base + "snapshot", { revision: settings.revision }, signal);
      if (signal.aborted || !visible()) return;
      clearTimeout(expiry);
      snapshot = result.snapshot;
      present(result.status);
      if (["live", "empty"].includes(result.status)) {
        expiry = setTimeout(() => present("stale"), Math.max(1, Date.parse(snapshot.generated_at) + 45001 - Date.now()));
      }
    } catch (err) {
      if (signal.aborted) return;
      clearTimeout(expiry);
      if (err.status === 409) {
        settings = null;
        clearData();
        $("settings").hidden = true;
      }
      present(({409: "changed", 422: "invalid", 429: "busy", 502: "offline", 504: "timeout"})[err.status] || "error");
    } finally {
      if (request === controller) {
        request = null;
        $("refresh").disabled = false;
        $("refresh").textContent = "Refresh";
        if (visible() && settings?.enabled) timer = setTimeout(refresh, 10000);
      }
    }
  }

  $("form").addEventListener("submit", async e => {
    e.preventDefault();
    if (!visible() || saving || !settings) return;
    stop();
    saving = true;
    $("save").disabled = true;
    $("save-note").textContent = "Saving…";
    try {
      configure(await api("POST", base + "settings", { host: $("host").value.trim(), enabled: $("enabled").checked }));
      $("save-note").textContent = "Saved";
      showToast(settings.enabled ? "Snapshot reads enabled" : "Snapshot reads disabled", "green");
    } catch (err) {
      $("save-note").textContent = err.status === 400 ? "Enter a valid alias or hostname without a user or port." : "Save failed. Check Control Center.";
      clearData();
      present("error");
      return;
    } finally {
      saving = false;
      $("save").disabled = false;
    }
    refresh();
  });

  const clock = at => new Date(at).toISOString().slice(11, 19);
  const stamp = at => new Date(at).toISOString().slice(0, 19).replace("T", " ") + " UTC";
  function format(key, value) {
    if (!Number.isFinite(value)) return "—";
    if (key.endsWith("_bytes") || key.endsWith("_bps")) {
      const units = ["B", "KiB", "MiB", "GiB", "TiB", "PiB"];
      const i = Math.min(units.length - 1, Math.floor(Math.log2(Math.max(1, value)) / 10));
      return `${+(value / 1024 ** i).toFixed(1)} ${units[i]}${key.endsWith("_bps") ? "/s" : ""}`;
    }
    if (key === "cpu_pct") return `${value.toFixed(1)}%`;
    return key === "load1" ? value.toFixed(2) : String(value);
  }

  // Single source of metric names for chart legends, readouts and the copy allowlist.
  const sections = [
    { scope: "host", title: "Server", note: "Linux · aggregate CPU · non-loopback traffic, including virtual interfaces",
      charts: [["CPU", {cpu_pct: "Used"}], ["Memory", {mem_used_bytes: "Used"}], ["Network", {rx_bps: "In", tx_bps: "Out"}]],
      facts: {cpu_count: "CPUs", load1: "Load 1m", mem_total_bytes: "RAM total", disk_free_bytes: "Disk free", disk_total_bytes: "Disk total"} },
    { scope: "app", title: "OKBrain application", note: "Go process · 100% per CPU · network covers accepted HTTP sockets only",
      charts: [["CPU", {cpu_pct: "Used"}], ["Memory", {rss_bytes: "RSS", heap_bytes: "Heap"}], ["HTTP traffic", {rx_bps: "In", tx_bps: "Out"}]],
      facts: {requests_total: "Requests", errors_total: "5xx / panic", in_flight: "In flight", goroutines: "Goroutines", gc_total: "GC cycles"} },
    { scope: "jobs", title: "Jobs & Super Agents", note: "Separate gauges · scheduled = enabled profiles with a next run · excludes inline jobs",
      charts: [["Job queue", {running: "Running", queued: "Queued"}], ["Super Agents", {scheduled: "Scheduled", active_runs: "Active runs"}], ["Wake queue", {pending_wakes: "Pending wakes"}]],
      facts: {} }
  ];

  function chart(scope, title, labels, index) {
    const keys = Object.keys(labels);
    const values = keys.map(k => samples.map(s => s[scope]?.[k]));
    const all = values.flat().filter(Number.isFinite);
    const max = Math.max(1, ...all);
    const times = samples.map(s => Date.parse(s.at));
    const span = times.at(-1) - times[0];
    const x = i => span ? (300 * (times[i] - times[0]) / span).toFixed(2) : 150;
    const y = v => (76 - 72 * v / max).toFixed(2);
    const paths = values.map((series, j) => {
      let d = "";
      series.forEach((v, i) => {
        if (!Number.isFinite(v)) return;
        const connect = Number.isFinite(series[i - 1]) && times[i] - times[i - 1] < 20000;
        d += `${connect ? "L" : "M"}${x(i)},${y(v)}${connect ? "" : "h0"}`;
      });
      const point = Number.isFinite(series[index]) ? `<circle cx="${x(index)}" cy="${y(series[index])}" r="3"/>` : "";
      return `<g class="obs-series-${j}"><path d="${d}" vector-effect="non-scaling-stroke"/>${point}</g>`;
    }).join("");
    const legend = keys.map((k,j) => `<span class="obs-series-${j}">${labels[k]} <b>${format(k,values[j][index])}</b></span>`).join("");
    const bounds = `0 – ${format(keys[0],max)}`;
    const from = clock(samples[0].at), to = clock(samples.at(-1).at);
    return `<div class="obs-chart"><div class="split"><strong>${title}</strong><small>${all.length ? bounds : ""}</small></div>
      <div class="obs-legend">${legend}</div>
      ${all.length ? `<svg viewBox="0 0 300 80" preserveAspectRatio="none" role="img" aria-label="${title}, ${from} to ${to} UTC, scale ${bounds}">
        <path class="obs-grid" d="M0 4H300 M0 40H300 M0 76H300"/><path class="obs-marker" d="M${x(index)} 0V80"/>${paths}</svg>` : '<div class="obs-missing">No readings</div>'}
      <small class="split"><span>${from}</span><span>${to}</span></small></div>`;
  }

  function plots() {
    $("history").hidden = !samples.length;
    if (!samples.length) return;
    let index = samples.findIndex(s => s.at === pinned);
    if (index < 0) { index = samples.length - 1; pinned = null; }
    const sample = samples[index];
    $("cursor").max = samples.length - 1;
    $("cursor").value = index;
    $("cursor").disabled = samples.length < 2;
    $("latest").disabled = !pinned;
    const time = `${pinned ? "Pinned" : "Latest"} · ${clock(sample.at)} UTC`;
    $("time").textContent = time;
    $("cursor").setAttribute("aria-valuetext", time);
    $("plots").innerHTML = sections.map(({scope,title,note,charts,facts}) => {
      const info = Object.entries(facts).map(([k,label]) => `<div><dt>${label}</dt><dd>${format(k,sample[scope]?.[k])}</dd></div>`).join("");
      const missing = scope === "jobs" && !sample.jobs ? " · Gauges unavailable at this sample" : "";
      return `<section class="card"><div class="panel-head"><h3>${title}</h3><small>${note}${missing}</small></div>
        <div class="obs-charts">${charts.map(([name,labels]) => chart(scope,name,labels,index)).join("")}</div>
        ${info ? `<dl class="obs-facts">${info}</dl>` : ""}</section>`;
    }).join("");
  }

  function logs() {
    const query = $("query").value.trim().toLowerCase();
    const rows = [];
    for (const e of events) {
      const source = e.code.startsWith("http_") ? "http" : e.code.startsWith("job_") ? "job" : "server";
      const detail = [e.method, e.route_group, e.job_group, e.status, e.duration_ms != null ? `${e.duration_ms} ms` : null].filter(Boolean).join(" · ");
      const name = e.code.replaceAll("_", " ");
      if (($("level").value && e.level !== $("level").value) || ($("source").value && source !== $("source").value) ||
          !`${name} ${e.code} ${detail}`.toLowerCase().includes(query)) continue;
      rows.push(`<li><time title="${stamp(e.at)}">${clock(e.at)}Z</time><b data-level="${esc(e.level)}">${esc(e.level)}</b><span>${esc(name)}</span><span>${esc(detail)}</span></li>`);
    }
    $("count").textContent = `${rows.length} / ${events.length} events`;
    $("log").innerHTML = rows.reverse().join("") || `<li>${events.length ? "No matching events. Try Reset." : "No events in this range."}</li>`;
  }

  function diagnostics() {
    // Never serialize state, settings, raw events, query text, exceptions or DOM content.
    const lines = [`OKBrain v1 · ${settings?.mock ? "synthetic · " : ""}${status}`];
    if (!snapshot) return lines.join("\n");
    lines.push(`Snapshot ${stamp(snapshot.generated_at)} · started ${stamp(snapshot.started_at)}`,
      `Last ${Number($("range").value)} min · ${samples.length} samples · latest / peak · — unavailable`);
    if (samples.length) {
      lines.push(`Latest sample ${stamp(samples.at(-1).at)}`);
      for (const {scope,title,charts,facts} of sections) {
        const fields = Object.assign({}, ...charts.map(c => c[1]), facts);
        lines.push(title + ": " + Object.keys(fields).map(k => {
          const values = samples.map(s => s[scope]?.[k]);
          return `${k} ${format(k,values.at(-1))} / ${format(k,Math.max(...values.filter(Number.isFinite)))}`;
        }).join(", "));
      }
    }
    const counts = ["info", "warn", "error"].map(level => `${level} ${events.filter(e => e.level === level).length}`);
    lines.push(`Retained events (partial): ${counts.join(", ")}`);
    for (const code of ["http_panic", "http_aborted", "job_failed", "job_save_failed", "job_poll_failed", "job_recovery_failed", "jobs_unavailable", "snapshot_write_failed"]) {
      const n = events.filter(e => e.code === code).length;
      if (n) lines.push(`${code}: ${n}`);
    }
    for (const n of [4,5]) lines.push(`HTTP ${n}xx: ${events.filter(e => Math.floor(e.status / 100) === n).length}`);
    return lines.join("\n");
  }

  function render() {
    $("data").hidden = !snapshot;
    $("range").disabled = !snapshot;
    if (snapshot) {
      const cutoff = Date.parse(snapshot.generated_at) - Number($("range").value) * 60000;
      const recent = entry => Date.parse(entry.at) >= cutoff;
      samples = snapshot.samples.filter(recent);
      events = snapshot.events.filter(recent);
      $("stamp").textContent = `Snapshot ${stamp(snapshot.generated_at)} · ${samples.length ? `${samples.length} samples` : "No samples in range"} · 10s interval`;
      plots();
      logs();
    }
    $("preview").textContent = diagnostics();
  }

  $("range").onchange = () => { pinned = null; render(); };
  $("cursor").oninput = () => { pinned = samples[$("cursor").value]?.at; plots(); };
  $("latest").onclick = () => { pinned = null; plots(); };
  $("level").onchange = $("source").onchange = $("query").oninput = logs;
  $("reset").onclick = () => { $("level").value = $("source").value = $("query").value = ""; logs(); };
  $("copy").onclick = () => copyText(diagnostics(), "Diagnostics copied");
  $("refresh").onclick = refresh;

  function visibility() {
    if (visible()) refresh();
    else {
      stop();
      document.querySelector('[data-nav-dot="observability"]').dataset.tone = "muted";
    }
  }
  document.addEventListener("visibilitychange", visibility);
  window.addEventListener("pagehide", stop);
  window.addEventListener("pageshow", e => { if (e.persisted) visibility(); });
  return { refresh, select(selected) {
    if (active === selected) return;
    active = selected;
    if (selected) document.querySelector('[data-nav="observability"]').scrollIntoView({ block: "nearest", inline: "nearest" });
    visibility();
  }};
}
