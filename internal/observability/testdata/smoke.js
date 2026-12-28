// Run from repo root with macOS JavaScriptCore (jsc). No browser, network or clipboard.
checkSyntax("Resources/WebUI/app.js");
load("Resources/WebUI/observability.js");
const html = read("Resources/WebUI/index.html");
const snapshot = JSON.parse(read("internal/observability/testdata/obs-example.json"));
function assert(value, message) { if (!value) throw Error(message); }
const elements = {}, listeners = {}, timers = new Set();
const noop = () => {};
const document = {
  hidden: false,
  getElementById(id) {
    assert(html.includes(`id="${id}"`), `missing ${id}`);
    return elements[id] ??= {value: "", dataset: {}, replaceChildren: noop, setAttribute: noop,
      addEventListener(name, fn) { this[name] = fn; }};
  },
  querySelector: () => ({dataset: {}, scrollIntoView: noop}),
  addEventListener(name, fn) { listeners[name] = fn; }
};
const window = {addEventListener: noop};
class AbortController {
  constructor() { this.signal = {}; }
  abort() { this.signal.aborted = true; }
}
function setTimeout(fn) { timers.add(fn); return fn; }
function clearTimeout(fn) { timers.delete(fn); }
const el = name => document.getElementById(`obs-${name}`);
el("range").value = "15";
let reads = 0, copied, badge, failure;
const dashboard = createObservability({
  setBadge: (_, __, state) => { badge = state; }, showToast: noop, esc: String,
  copyText: text => { copied = text; },
  async api(method, path, body) {
    if (path.endsWith("settings")) return {host: "private.example", enabled: method === "POST", revision: method === "POST" ? 2 : 1};
    assert(method === "POST" && body.revision === 2, "unexpected read");
    reads++;
    if (failure) throw {status: failure, message: "private failure"};
    return {snapshot, status: "stale"};
  }
});
dashboard.select(true);
drainMicrotasks();
assert(reads === 0 && !timers.size && badge === "Off", "default opt-out");
el("enabled").checked = true;
el("form").submit({preventDefault: noop});
drainMicrotasks();
assert(reads === 1 && timers.size === 1 && badge === "Stale", `polling: ${badge}`);
assert(el("plots").innerHTML.match(/<svg/g).length === 9, "charts");
el("cursor").value = 2;
el("cursor").oninput();
assert(el("plots").innerHTML.includes("150.1%"), "multicore CPU");
el("level").value = "error";
el("level").onchange();
assert(el("count").textContent === "2 / 11 events", "severity");
el("query").value = "private search";
el("query").oninput();
assert(el("log").innerHTML.includes("No matching"), "filter");
el("copy").onclick();
assert(copied === el("preview").textContent && copied.includes("150.1%") && !/private|POST|chat|tools/.test(copied), "copy privacy");
failure = 502;
dashboard.refresh();
drainMicrotasks();
assert(badge === "Offline" && !el("message").textContent.includes("private failure"), "offline");
document.hidden = true;
listeners.visibilitychange();
dashboard.refresh();
dashboard.select(false);
document.hidden = false;
listeners.visibilitychange();
drainMicrotasks();
assert(reads === 2 && !timers.size, "hidden polling");
print("Observability UI smoke passed");
