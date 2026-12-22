// The dashboard page. It asks the server for new data once per second. All text
// is added with textContent, never as HTML.

const WINDOW = 300; // seconds shown in the charts
const $ = (id) => document.getElementById(id);

let points = [];
let token = ""; // kept only in memory, so closing the page logs you out

function element(tag, props = {}, ...children) {
  const node = Object.assign(document.createElement(tag), props);
  node.append(...children);
  return node;
}

function svg(tag, attrs, text) {
  const node = document.createElementNS("http://www.w3.org/2000/svg", tag);
  for (const [name, value] of Object.entries(attrs)) node.setAttribute(name, value);
  if (text !== undefined) node.textContent = text;
  return node;
}

const clock = (date) => date.toLocaleTimeString([], { hour12: false });
const count = (n) => n.toLocaleString("en-US");
const milliseconds = (v) => (v === null ? "–" : v < 10 ? v.toFixed(1) : count(Math.round(v)));

// ---- Charts ----

// niceTop rounds a maximum up to 1, 2 or 5 times a power of ten.
function niceTop(max) {
  const power = 10 ** Math.floor(Math.log10(max));
  return [1, 2, 5, 10].map((m) => m * power).find((v) => v >= max);
}

class Chart {
  constructor(figure, { format, unit, whole }) {
    this.figure = figure;
    this.key = figure.dataset.chart;
    this.format = format;
    this.unit = unit;
    this.whole = whole; // whole numbers, drawn as steps
    this.hover = null; // the time under the pointer
    this.svg = svg("svg", { role: "img", tabindex: "0", "aria-label": figure.querySelector("figcaption").textContent });
    this.tooltip = element("div", { className: "tooltip", hidden: true });
    figure.append(this.svg, this.tooltip);

    this.svg.addEventListener("pointermove", (e) => {
      const x = e.clientX - this.svg.getBoundingClientRect().left;
      this.show(this.end - WINDOW + ((x - this.left) / this.plotWidth) * WINDOW);
    });
    for (const type of ["pointerleave", "blur"]) this.svg.addEventListener(type, () => this.show(null));
    this.svg.addEventListener("focus", () => this.show(this.end));
    this.svg.addEventListener("keydown", (e) => {
      const step = { ArrowLeft: -1, ArrowRight: 1 }[e.key];
      if (!step || !points.length) return;
      e.preventDefault();
      this.show((this.hover ?? this.end) + step);
    });
    new ResizeObserver(() => this.draw()).observe(figure);
  }

  // show moves the crosshair to the data point nearest to a time.
  show(time) {
    if (time === null || !points.length) {
      this.hover = null;
    } else {
      this.hover = points.reduce((a, b) => (Math.abs(b.t - time) < Math.abs(a.t - time) ? b : a)).t;
    }
    this.draw();
  }

  draw() {
    const width = this.svg.clientWidth;
    const height = 180;
    if (!width) return;
    this.left = 44;
    this.plotWidth = width - this.left - 10;
    const top = 8;
    const bottom = height - 24;
    this.end = points.at(-1)?.t ?? Math.floor(Date.now() / 1000);

    const value = (p) => p[this.key];
    const max = Math.max(0, ...points.map((p) => value(p) ?? 0));
    const yMax = this.whole ? Math.max(4, Math.ceil(max / 4) * 4) : niceTop(Math.max(10, max));
    const x = (t) => this.left + ((t - this.end + WINDOW) / WINDOW) * this.plotWidth;
    const y = (v) => bottom - (v / yMax) * (bottom - top);

    const parts = [];
    for (const share of [0, 0.5, 1]) {
      const at = y(yMax * share);
      parts.push(svg("line", { class: share ? "gridline" : "baseline", x1: this.left, x2: width - 10, y1: at, y2: at }));
      parts.push(svg("text", { class: "tick", x: this.left - 6, y: at + 4, "text-anchor": "end" }, count(yMax * share)));
    }
    parts.push(svg("text", { class: "tick", x: this.left, y: height - 6 }, "5 min ago"));
    parts.push(svg("text", { class: "tick", x: width - 10, y: height - 6, "text-anchor": "end" }, "now"));

    // A second without requests has no latency, so the line has a gap there.
    let path = "";
    let previous = null;
    for (const p of points) {
      const v = value(p);
      if (v === null) {
        previous = null;
        continue;
      }
      const px = x(p.t).toFixed(1);
      if (previous === null) path += `M${px} ${y(v).toFixed(1)}`;
      else path += this.whole ? `H${px}V${y(v).toFixed(1)}` : `L${px} ${y(v).toFixed(1)}`;
      previous = v;
    }
    if (path) parts.push(svg("path", { class: "line", d: path }));

    const focus = points.find((p) => p.t === this.hover);
    const marked = focus ?? points.at(-1);
    if (focus) parts.push(svg("line", { class: "crosshair", x1: x(focus.t), x2: x(focus.t), y1: top, y2: bottom }));
    if (marked && value(marked) !== null) {
      parts.push(svg("circle", { class: "dot", cx: x(marked.t), cy: y(value(marked)), r: 5 }));
    }
    this.svg.replaceChildren(...parts);

    this.tooltip.hidden = !focus;
    if (focus) {
      const text = value(focus) === null ? "No requests" : `${this.format(value(focus))} ${this.unit}`;
      this.tooltip.replaceChildren(element("strong", { textContent: text }), clock(new Date(focus.t * 1000)));
      const px = 16 + x(focus.t);
      const flip = px > width / 2;
      this.tooltip.style.left = flip ? "auto" : `${px + 10}px`;
      this.tooltip.style.right = flip ? `${width + 32 - px + 10}px` : "auto";
    }
  }
}

const formats = {
  requests: { format: count, unit: "requests/s" },
  p95_ms: { format: milliseconds, unit: "ms" },
  healthy: { format: count, unit: "healthy", whole: true },
};
const charts = [...document.querySelectorAll("[data-chart]")].map((f) => new Chart(f, formats[f.dataset.chart]));

// ---- The rest of the page ----

// Each state has a symbol and a word, so color is never the only clue.
const states = { healthy: ["✓", "good"], unhealthy: ["✕", "bad"], draining: ["↓", "wait"], starting: ["…", "wait"] };
const kinds = { good: ["✓", "good"], bad: ["!", "bad"], info: ["·", "wait"] };

function mark([symbol, look]) {
  const node = element("span", { className: `mark ${look}`, textContent: symbol });
  node.setAttribute("aria-hidden", "true");
  return node;
}

const cell = (text) => element("td", { className: "num", textContent: text });

// update avoids rebuilding a part of the page that has not changed, which would
// drop keyboard focus and text selection once per second.
const shown = new Map();
function update(id, data, build) {
  const key = JSON.stringify(data);
  if (shown.get(id) === key) return;
  shown.set(id, key);
  $(id).replaceChildren(...build());
}

function render(data) {
  const { options, servers, events } = data;
  const range = options.autoscale ? `autoscaling between ${options.min_servers} and ${options.max_servers} servers` : "autoscaling off";
  $("summary").textContent = `${options.algorithm.replaceAll("_", " ")}, ${range}`;
  $("load").hidden = $("kill").hidden = !options.demo;
  $("load").title = `${options.load_workers} clients for ${data.load_seconds} seconds`;
  $("login").hidden = !data.admin;
  $("login").textContent = token ? "Log out" : "Admin login";
  $("add").hidden = $("actions-head").hidden = !token;

  const latest = points.at(-1);
  if (latest) {
    $("rps").textContent = count(latest.requests);
    $("p95").textContent = latest.p95_ms === null ? "–" : `${milliseconds(latest.p95_ms)} ms`;
    const failed = points.filter((p) => p.t > latest.t - 60).reduce((sum, p) => sum + p.errors, 0);
    $("failed").textContent = count(failed);
  }
  const healthy = servers.filter((s) => s.state === "healthy").length;
  $("healthy").textContent = `${healthy} of ${servers.length}`;

  update("servers", [servers, token !== ""], () =>
    servers.map((s) => {
      const row = element("tr", {},
        element("td", { textContent: s.id }),
        element("td", {}, mark(states[s.state] ?? states.starting), s.state),
        cell(count(s.in_flight)), cell(count(s.requests)), cell(count(s.errors)));
      if (token) {
        const remove = element("button", { className: "small", textContent: "Remove", disabled: s.state === "draining" });
        remove.setAttribute("aria-label", `Remove ${s.id}`);
        remove.dataset.server = s.id;
        row.append(element("td", {}, remove));
      }
      return row;
    }));
  if (events.length) {
    update("events", events, () =>
      events.map((e) => element("li", {},
        element("time", { textContent: clock(new Date(e.time)), dateTime: e.time }),
        element("span", {}, mark(kinds[e.kind] ?? kinds.info), e.text))));
  }
  update("points", points.slice(-60), () =>
    points.slice(-60).reverse().map((p) => element("tr", {},
      element("td", { textContent: clock(new Date(p.t * 1000)) }),
      cell(count(p.requests)), cell(count(p.errors)), cell(milliseconds(p.p95_ms)), cell(count(p.healthy)))));
  for (const chart of charts) chart.draw();
}

async function refresh() {
  if (document.hidden) return; // do not use bandwidth for a page nobody sees
  try {
    const since = points.at(-1)?.t ?? 0;
    const res = await fetch(`api/state?since=${since}`);
    if (!res.ok) throw new Error(`status ${res.status}`);
    const data = await res.json();
    points = [...points, ...data.points.filter((p) => p.t > since)].slice(-WINDOW);
    render(data);
  } catch {
    $("summary").textContent = "Connection lost. Trying again…";
  }
}

async function loop() {
  await refresh();
  setTimeout(loop, 1000);
}

// ---- Buttons ----

let messageTimer;
function say(text) {
  $("message").textContent = text;
  clearTimeout(messageTimer);
  messageTimer = setTimeout(() => { $("message").textContent = ""; }, 8000);
}

async function call(method, path, success) {
  try {
    const res = await fetch(path, { method, headers: token ? { Authorization: `Bearer ${token}` } : {} });
    say(res.ok ? success : (await res.json()).error);
  } catch {
    say("The load balancer did not answer.");
  }
  refresh();
}

async function press(button, method, path, success) {
  button.disabled = true;
  await call(method, path, success);
  button.disabled = false;
}

$("load").addEventListener("click", (e) => press(e.target, "POST", "api/demo/load", "Load is on its way."));
$("kill").addEventListener("click", (e) => press(e.target, "POST", "api/demo/kill", "A server was killed. Watch it get replaced."));
$("add").addEventListener("click", (e) => press(e.target, "POST", "api/servers", "Server added."));
$("servers").addEventListener("click", (e) => {
  const id = e.target.dataset.server;
  if (id) call("DELETE", `api/servers/${encodeURIComponent(id)}`, `${id} is draining.`);
});

$("login").addEventListener("click", () => {
  if (token) {
    token = "";
    refresh();
    return;
  }
  $("login-error").textContent = "";
  $("login-dialog").showModal();
});
$("login-cancel").addEventListener("click", () => $("login-dialog").close());
$("login-dialog").addEventListener("close", () => { $("token").value = ""; });
$("login-dialog").querySelector("form").addEventListener("submit", async (e) => {
  e.preventDefault();
  const attempt = $("token").value;
  try {
    const res = await fetch("api/admin", { headers: { Authorization: `Bearer ${attempt}` } });
    if (!res.ok) {
      $("login-error").textContent = (await res.json()).error;
      return;
    }
    token = attempt;
    $("login-dialog").close();
    refresh();
  } catch {
    $("login-error").textContent = "Login failed. Check the token and the connection.";
  }
});

document.addEventListener("visibilitychange", refresh);
loop();
