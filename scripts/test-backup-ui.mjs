#!/usr/bin/env node
// Isolated behavioral tests for Resources/WebUI/app.js backup destination chooser.
// Minimal stub DOM (matching internal/observability/testdata/smoke.js) + mock fetch in Node.
// No live services, network, SSH, installs, or real user files.

import assert from "node:assert/strict";
import fs from "node:fs";
import path from "node:path";
import { test } from "node:test";
import vm from "node:vm";

const APP_JS = fs.readFileSync(path.resolve(import.meta.dirname, "../Resources/WebUI/app.js"), "utf8");
const TOKEN = "test-csrf-token";
const noop = () => {};
const flush = async () => { for (let i = 0; i < 6; i++) await new Promise((r) => setImmediate(r)); };

function makeBackup(id, overrides = {}) {
  const sb = id === "prodboxSandbox";
  return {
    id, title: sb ? "Prodbox Sandbox" : "Prodbox",
    remoteHost: sb ? "user@sandbox.local" : "user@prodbox.local",
    storageType: "local", backupDirectoryPath: sb ? "/mock/backups/sandbox" : "/mock/backups/prodbox",
    status: { loaded: true, requiredComponentsAreCurrent: true, recentErrors: [] },
    schedule: { isEnabled: true, intervalHoursComponent: 24, intervalMinuteComponent: 0, intervalLabel: "24h", retentionCount: 14 },
    restoreOptions: [{ id: "full", title: "Full Restore" }, { id: "db", title: "Database" }],
    items: [{ id: "snap-1", title: "2026-12-28-0330", subtitle: "Snapshot", date: "2026-12-28-0330", operation: "backup", status: "success", canRestore: true }],
    ...overrides
  };
}

function makeState(backups = {}) {
  const proxy = { status: { kind: "disabled", title: "Disabled" }, nodeStatus: { isUsable: true }, paths: {}, settings: {} };
  return {
    app: { name: "OkBrainCC Dev", env: "dev", envDisplay: "Dev", address: "127.0.0.1:4772" },
    okrun: { appExists: true }, okproxy: proxy, localSwitch: proxy,
    backups: { prodbox: makeBackup("prodbox", backups.prodbox), prodboxSandbox: makeBackup("prodboxSandbox", backups.prodboxSandbox) },
    dbMaintenance: { schedule: { retentionDays: 10 }, safety: {}, runs: [] },
    localAI: { statusTitle: "Stopped", settings: {}, supportsMLX: true }
  };
}

async function createHarness({ hash = "#backup-prodbox", backups, browse, settings, restore, item } = {}) {
  const elements = {};
  const docListeners = {};
  const intervals = [];
  const calls = [];
  const state = makeState(backups);

  function registerIds(html) {
    for (const [, tag, attrs, id] of html.matchAll(/<([a-z]+)([^>]*\bid="([^"]+)"[^>]*)>/gi)) {
      const el = (elements[id] = makeEl(id));
      el.hidden = /\bhidden\b/.test(attrs);
      el.checked = /\bchecked\b/.test(attrs);
      const val = attrs.match(/\bvalue="([^"]*)"/);
      if (val) el.value = val[1].replace(/&quot;/g, '"').replace(/&amp;/g, "&");
      if (tag.toLowerCase() === "select") {
        const i = html.indexOf(`id="${id}"`);
        const body = html.slice(i, html.indexOf("</select>", i));
        const opt = body.match(/<option[^>]*\bvalue="([^"]*)"[^>]*\bselected\b/) || body.match(/<option[^>]*\bvalue="([^"]*)"/);
        if (opt) el.value = opt[1];
      }
    }
  }

  function makeEl(id = "") {
    return {
      id, value: "", checked: false, hidden: false, disabled: false, inert: false, isConnected: false,
      textContent: "", dataset: {}, children: [], _html: "", _listeners: {},
      classList: { add: noop, remove: noop },
      addEventListener(type, fn) { (this._listeners[type] ??= []).push(fn); },
      focus: noop, scrollIntoView: noop, querySelector: () => null,
      appendChild(child) {
        child.isConnected = true;
        if (child.id) elements[child.id] = child;
        this.children.push(child);
        return child;
      },
      replaceChildren(...nodes) {
        this.children = nodes;
        this.textContent = nodes.map((n) => n.textContent ?? String(n)).join("");
      },
      click() {
        if (this.disabled) return;
        this.onclick?.();
        for (const fn of this._listeners.click || []) fn({ target: this, preventDefault: noop });
      },
      get innerHTML() { return this._html; },
      set innerHTML(html) {
        for (const c of this.children) c.isConnected = false;
        this.children = [];
        this._html = String(html ?? "");
        registerIds(this._html);
      }
    };
  }

  const document = {
    hidden: false, body: makeEl("body"), createElement: () => makeEl(),
    getElementById: (id) => (elements[id] ??= makeEl(id)),
    querySelector: (sel) => (sel.includes("okbraincc-token") ? { content: TOKEN } : null),
    querySelectorAll: () => [],
    addEventListener(type, fn) { (docListeners[type] ??= []).push(fn); }
  };

  async function mockFetch(url, init = {}) {
    const body = init.body ? JSON.parse(init.body) : undefined;
    calls.push({ method: init.method || "GET", url, body, signal: init.signal });
    const respond = (r) => ({ ok: (r.status ?? 200) < 300, status: r.status ?? 200, async json() { return r.data ?? r; } });

    if (url.startsWith("./api/state")) return respond(structuredClone(state));
    const m = url.match(/^\.\/api\/backups\/([^/]+)\/(item|browse|settings|restore)(?:\?(.*))?$/);
    if (!m) throw new Error(`Unexpected fetch: ${url}`);

    const [, sys, action, qs = ""] = m;
    if (action !== "item") assert.equal(init.headers?.["X-OkBrainCC-Token"], TOKEN);
    if (action === "item") {
      const q = new URLSearchParams(qs);
      if (item) return respond(await item(sys, q));
      const b = state.backups[sys];
      return respond({ itemId: q.get("itemId"), date: q.get("date"), log: `log:${b.storageType}:${b.backupDirectoryPath}`, components: [] });
    }
    if (action === "browse") return respond(await browse(sys, body, init.signal));
    if (action === "restore") return respond(restore ? await restore(sys, body) : { ok: true, itemId: "run-1" });
    if (settings) return respond(await settings(sys, body, state));

    const b = state.backups[sys];
    b.storageType = body.storageType;
    b.okDiskURL = body.storageType === "okdisk" ? body.okDiskURL : "";
    b.backupDirectoryPath = body.storageType === "okdisk" ? `${body.okDiskURL}/okbraincc/${sys}` : `/mock/backups/${sys}`;
    b.remoteHost = body.remoteHost;
    return respond({ ok: true });
  }

  const location = { hash };
  vm.runInContext(APP_JS, vm.createContext({
    document, location, console, fetch: mockFetch, AbortController, URLSearchParams,
    window: { addEventListener: noop },
    history: { replaceState(_, __, next) { location.hash = next; } },
    createObservability: () => ({ select: noop, refresh: noop }),
    setTimeout: () => 1, clearTimeout: noop, clearInterval: noop,
    setInterval(fn) { intervals.push(fn); return intervals.length; }
  }), { filename: "app.js" });

  await flush();
  const $ = (id) => document.getElementById(id);
  const fire = (type, selector, dataset, value) => {
    const target = { dataset, value, closest: (s) => (s === selector ? target : null) };
    for (const fn of docListeners[type] || []) fn({ target, preventDefault: noop });
  };
  return {
    calls, state, $, fire,
    openSettings: (sys) => fire("click", "[data-backup-settings]", { backupSettings: sys }),
    openRestore(sys, scope) { if (scope) fire("change", "[data-backup-scope]", { backupScope: sys }, scope); fire("click", "[data-backup-restore]", { backupRestore: sys }); },
    setStorage(val) { $("bs-storage").value = val; $("bs-storage").onchange(); },
    startConnect(url) { $("bs-url").value = url; $("bs-url").oninput(); $("bs-connect").click(); },
    async connect(url) { this.startConnect(url); await flush(); },
    async click(target) { (typeof target === "string" ? $(target) : target).click(); await flush(); },
    async clickSheetBtn(label) { await this.click($("sheet-foot").children.find((b) => b.textContent === label)); },
    async poll() { for (const fn of intervals) fn(); await flush(); }
  };
}

for (const [sys, hash] of [["prodbox", "#backup-prodbox"], ["prodboxSandbox", "#backup-sandbox"]]) {
  test(`${sys}: browse shares/nested/up, select folder, save payload, and refresh UI`, async () => {
    const root = "okdisk://nas.local:8773";
    const share = `${root}/Backups`;
    const nested = `${share}/${sys}`;
    const h = await createHarness({
      hash,
      browse(_, { url }) {
        if (url === "okdisk://nas.local" || url === root) return { url: root, parentURL: "", selectable: false, folders: [{ name: "Backups", url: share }] };
        if (url === share) return { url: share, parentURL: root, selectable: true, folders: [{ name: sys, url: nested }] };
        return { url: nested, parentURL: share, selectable: true, folders: [] };
      }
    });
    assert.match(h.$(`backup-root-${sys}`).innerHTML, /data-open-dir=/);

    h.openSettings(sys);
    h.setStorage("okdisk");
    await h.connect("okdisk://nas.local");
    assert.equal(h.$("bs-up").disabled, true);
    assert.equal(h.$("bs-save").disabled, true);

    await h.click(h.$("bs-folders").children[0]); // share -> selectable
    assert.equal(h.$("bs-up").disabled, false);
    assert.equal(h.$("bs-selected").textContent, share);
    assert.equal(h.$("bs-selected-box").dataset.tone, "green");

    await h.click(h.$("bs-folders").children[0]); // nested -> Up -> nested
    assert.equal(h.$("bs-selected").textContent, nested);
    await h.click("bs-up");
    assert.equal(h.$("bs-selected").textContent, share);
    await h.click(h.$("bs-folders").children[0]);

    // Editing URL clears selection until reconnected.
    h.$("bs-url").value = nested;
    h.$("bs-url").oninput();
    assert.equal(h.$("bs-save").disabled, true);
    await h.click("bs-connect");

    h.$("bs-hours").value = "6";
    h.$("bs-mins").value = "30";
    h.$("bs-retention").value = "21";
    await h.click("bs-save");

    const save = h.calls.find((c) => c.url === `./api/backups/${sys}/settings`);
    assert.deepEqual(save.body, {
      storageType: "okdisk", okDiskURL: nested, remoteHost: h.state.backups[sys].remoteHost,
      isEnabled: true, intervalMinutes: 390, retentionCount: 21
    });
    const html = h.$(`backup-root-${sys}`).innerHTML;
    assert.doesNotMatch(html, /data-open-dir=/);
    assert.match(html, /Storage: <strong>OkDisk<\/strong>.*Restore source: <strong>OkDisk<\/strong>.*log:okdisk:/s);
  });
}

test("failed browse, null folders, failed save, and late/aborted browse responses", async () => {
  let resolveSlow, slowSignal;
  const h = await createHarness({
    browse(_, { url }, signal) {
      if (url === "okdisk://fail.local") return { status: 502, data: { error: "Host unreachable" } };
      if (url === "okdisk://slow.local/A") { slowSignal = signal; return new Promise((r) => { resolveSlow = r; }); }
      return { url, parentURL: "okdisk://fast.local:8773", selectable: true, folders: null };
    },
    settings: () => ({ status: 500, data: { error: "Disk write failed" } })
  });

  h.openSettings("prodbox");
  h.setStorage("okdisk");
  await h.connect("okdisk://fail.local");
  assert.equal(h.$("bs-err").textContent, "Host unreachable");
  assert.equal(h.$("bs-save").disabled, true);

  // Slow browse A is aborted when B starts; late resolution of A is ignored.
  h.startConnect("okdisk://slow.local/A");
  await h.connect("okdisk://fast.local/B");
  assert.equal(slowSignal.aborted, true);
  assert.equal(h.$("bs-selected").textContent, "okdisk://fast.local/B");
  assert.equal(h.$("bs-folders").textContent, "No subfolders");

  resolveSlow({ url: "okdisk://slow.local/A", parentURL: "okdisk://slow.local:8773", selectable: true, folders: [] });
  await flush();
  assert.equal(h.$("bs-selected").textContent, "okdisk://fast.local/B");

  // Failed save keeps sheet open and interactive; closing sheet aborts in-flight browse.
  await h.click("bs-save");
  assert.equal(h.$("sheet").hidden, false);
  assert.equal(h.$("sheet-body").children[0].inert, false);
  assert.equal(h.$("bs-err").textContent, "Disk write failed");

  h.startConnect("okdisk://slow.local/A");
  h.fire("click", "[data-close-sheet]", {});
  assert.equal(slowSignal.aborted, true);
});

const OKDISK_PRODBOX = {
  storageType: "okdisk",
  okDiskURL: "okdisk://nas.local:8773/Backups",
  backupDirectoryPath: "okdisk://nas.local:8773/Backups/prodbox"
};

test("switching from OkDisk back to Local Disk clears okDiskURL and restores Open Folder", async () => {
  const h = await createHarness({ backups: { prodbox: OKDISK_PRODBOX } });
  h.openSettings("prodbox");
  assert.equal(h.$("bs-storage").value, "okdisk");
  h.setStorage("local");
  await h.click("bs-save");

  const save = h.calls.find((c) => c.url === "./api/backups/prodbox/settings");
  assert.equal(save.body.storageType, "local");
  assert.equal(save.body.okDiskURL, "");
  assert.match(h.$("backup-root-prodbox").innerHTML, /data-open-dir="backup-prodbox".*Storage: <strong>Local Disk<\/strong>/s);
});

test("restore confirmation shows source, blocks stale destination changes, and surfaces errors", async () => {
  const h = await createHarness({
    backups: { prodbox: { ...OKDISK_PRODBOX, status: { loaded: true, requiredComponentsAreCurrent: false, recentErrors: ["OkDisk share timed out"] } } },
    item: () => ({ status: 502, data: { error: "Could not read OkDisk snapshot" } })
  });
  assert.match(h.$("backup-root-prodbox").innerHTML, /OkDisk share timed out.*Could not read OkDisk snapshot/s);

  h.openRestore("prodbox", "db");
  assert.match(h.$("sheet-body").children[0].innerHTML, /Restore source: <strong>OkDisk<\/strong>.*okdisk:\/\/nas\.local:8773\/Backups\/prodbox.*database/s);

  // Storage changes on poll before confirm: restore is aborted and no POST is sent.
  Object.assign(h.state.backups.prodbox, { storageType: "local", backupDirectoryPath: "/mock/backups/prodbox" });
  await h.poll();
  await h.clickSheetBtn("Restore");
  assert.equal(h.calls.filter((c) => c.url.endsWith("/restore")).length, 0);
  assert.match(h.$("toast").textContent, /changed/i);

  // Re-select scope on current destination and confirm restore.
  h.openRestore("prodbox", "db");
  await h.clickSheetBtn("Restore");
  const restore = h.calls.find((c) => c.url === "./api/backups/prodbox/restore");
  assert.deepEqual(restore.body, { date: "2026-12-28-0330", optionId: "db", confirmed: true });
});
