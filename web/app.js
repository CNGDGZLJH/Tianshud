// 天枢观测面板（规划书 8.7 节）。订阅 /api/events（SSE），收到 snapshot 就整页重画，
// 收到 event 就记下来（时间线上的模型调用、工具调用刻度）。不依赖外部库。
"use strict";

const STATE_COLOR = {
  NEW: "--new", READY: "--ready", THINKING: "--thinking", ACTING: "--acting", WAITING: "--waiting",
  SUSPENDED: "--suspended", FAILED: "--failed", EXITED: "--exited",
  PENDING: "--pending", RUNNING: "--running", DONE: "--done",
};
const STATE_NAME = {
  NEW: "新建", READY: "就绪", THINKING: "思考", ACTING: "执行工具", WAITING: "等待",
  SUSPENDED: "挂起", FAILED: "失败", EXITED: "已退出",
  PENDING: "等依赖", RUNNING: "运行中", DONE: "完成",
};
const DARK_TEXT = new Set(["NEW", "READY", "EXITED", "PENDING"]);
const css = (v) => getComputedStyle(document.documentElement).getPropertyValue(v).trim();
const color = (s) => css(STATE_COLOR[s] || "--new");
const $ = (sel) => document.querySelector(sel);
const SVG = "http://www.w3.org/2000/svg";

let snap = null;
let clockSkew = 0; // 服务器时间 − 本机时间（秒）
const events = []; // 最近收到的事件
const seenEvent = new Set();
const lastState = {};

function el(tag, attrs = {}, text) {
  const e = tag.startsWith("svg:") ? document.createElementNS(SVG, tag.slice(4)) : document.createElement(tag);
  for (const [k, v] of Object.entries(attrs)) e.setAttribute(k, v);
  if (text !== undefined) e.textContent = text;
  return e;
}
const now = () => Date.now() / 1000 + clockSkew;
const fmtInt = (n) => (n || 0).toLocaleString("zh-CN");
function fmtBytes(n) {
  if (!n) return "—";
  const u = ["B", "KB", "MB", "GB"];
  let i = 0;
  while (n >= 1024 && i < u.length - 1) { n /= 1024; i++; }
  return `${n.toFixed(i ? 1 : 0)} ${u[i]}`;
}
// 节点里放不下的文字截断，完整内容在悬停提示里
const clip = (t, n) => (t.length > n ? `${t.slice(0, n - 1)}…` : t);
const fmtUsec = (u) => (u ? `${(u / 1e6).toFixed(2)} s` : "—");
function fmtClock(t) {
  const d = new Date(t * 1000);
  return d.toLocaleTimeString("zh-CN", { hour12: false });
}
const parseTime = (s) => (s ? Date.parse(s) / 1000 : NaN);
function stateTag(s) {
  const span = el("span", { class: "state" }, STATE_NAME[s] ? `${STATE_NAME[s]}` : s || "—");
  span.style.background = color(s);
  span.style.color = DARK_TEXT.has(s) ? "#1f2328" : "#fff";
  span.title = s;
  return span;
}

// ---------------------------------------------------------------- 提示框
const tip = $("#tip");
function showTip(ev, text) {
  tip.textContent = text;
  tip.hidden = false;
  const pad = 14;
  let x = ev.clientX + pad;
  let y = ev.clientY + pad;
  const r = tip.getBoundingClientRect();
  if (x + r.width > innerWidth - 4) x = ev.clientX - r.width - pad;
  if (y + r.height > innerHeight - 4) y = ev.clientY - r.height - pad;
  tip.style.left = `${Math.max(4, x)}px`;
  tip.style.top = `${Math.max(4, y)}px`;
}
function hoverable(node, text) {
  node.addEventListener("mousemove", (e) => showTip(e, typeof text === "function" ? text() : text));
  node.addEventListener("mouseleave", () => { tip.hidden = true; });
  node.style.cursor = "default";
}

// ---------------------------------------------------------------- 头部
function renderHeader() {
  const mode = $("#mode");
  mode.textContent = snap.mode === "demo" ? "演示数据" : "实时";
  mode.className = `badge ${snap.mode}`;
  const ul = $("#missing");
  ul.replaceChildren(...(snap.missing || []).map((m) => el("li", {}, m)));
  const counts = {};
  for (const a of snap.agents) counts[a.state] = (counts[a.state] || 0) + 1;
  const tokens = snap.agents.reduce((s, a) => s + ((a.usage || {}).prompt_tokens || 0) + ((a.usage || {}).output_tokens || 0), 0);
  const parts = Object.entries(counts).map(([k, v]) => `${STATE_NAME[k] || k} ${v}`);
  $("#summary").textContent = `${snap.agents.length} 个 Agent（${parts.join("，") || "无"}） · ${fmtInt(tokens)} token`;
}

// ---------------------------------------------------------------- Agent 列表
function renderAgents() {
  const body = $("#agents tbody");
  if (!snap.agents.length) {
    const tr = el("tr");
    tr.append(el("td", { colspan: 15, class: "empty" }, "还没有 Agent。"));
    body.replaceChildren(tr);
    return;
  }
  const rows = snap.agents.map((a) => {
    const u = a.usage || {};
    const q = a.quota || {};
    const tr = el("tr");
    if (lastState[a.id] && lastState[a.id] !== a.state) tr.className = "flash";
    lastState[a.id] = a.state;
    const cells = [
      a.id, a.role || "—", null, a.priority ?? "—", a.task_id || "—", `L${(a.sandbox || {}).level ?? 0}`,
      q.cpu_weight || "—", fmtUsec(u.cpu_usec), fmtBytes(u.mem_peak),
      fmtInt(u.prompt_tokens), u.prompt_tokens ? `${Math.round((100 * (u.cached_tokens || 0)) / u.prompt_tokens)}%` : "—",
      fmtInt(u.output_tokens), fmtInt(u.llm_calls), fmtInt(u.tool_calls), a.restarts || 0,
    ];
    cells.forEach((c, i) => {
      const td = el("td", i >= 6 ? { class: "num" } : {});
      if (i === 2) td.append(stateTag(a.state));
      else td.textContent = c;
      tr.append(td);
    });
    if (a.exit_reason) tr.title = `退出原因：${a.exit_reason}`;
    return tr;
  });
  body.replaceChildren(...rows);
}

// ---------------------------------------------------------------- 任务 DAG
function renderDag() {
  const svg = $("#dag");
  const { nodes, edges, critical } = snap.dag;
  svg.replaceChildren();
  if (!nodes.length) {
    svg.setAttribute("width", 300);
    svg.setAttribute("height", 40);
    svg.append(el("svg:text", { x: 4, y: 24, fill: css("--muted"), "font-size": 13 }, "还没有任务。"));
    return;
  }
  const W = 108, H = 44, GX = 38, GY = 14, PAD = 10;
  const spawns = edges.filter((e) => e.kind === "spawn");
  const TOPPAD = spawns.length ? 34 : PAD; // 派生关系画成上方的弧线，留出空间
  const byLevel = {};
  for (const n of nodes) (byLevel[n.level] ||= []).push(n);
  const pos = {};
  let maxRows = 0;
  const levels = Object.keys(byLevel).map(Number).sort((a, b) => a - b);
  levels.forEach((lv, li) => {
    const col = byLevel[lv].sort((a, b) => a.id.localeCompare(b.id, "zh-CN", { numeric: true }));
    maxRows = Math.max(maxRows, col.length);
    col.forEach((n, i) => { pos[n.id] = { x: PAD + li * (W + GX), y: TOPPAD + i * (H + GY) }; });
  });
  const width = PAD * 2 + levels.length * W + (levels.length - 1) * GX;
  const height = TOPPAD + PAD + maxRows * H + (maxRows - 1) * GY;
  // 比面板宽时整体缩小到放得下（最多缩到 0.6），再宽就横向滚动
  const avail = svg.parentElement.clientWidth || width;
  const scale = Math.max(0.6, Math.min(1, avail / width));
  svg.setAttribute("width", Math.round(width * scale));
  svg.setAttribute("height", Math.round(height * scale));
  svg.setAttribute("viewBox", `0 0 ${width} ${height}`);
  const crit = new Set(critical);
  const critEdge = new Set(critical.slice(1).map((id, i) => `${critical[i]}>${id}`));
  const defs = el("svg:defs");
  for (const [id, c] of [["arr", css("--muted")], ["arr-crit", css("--text")]]) {
    const m = el("svg:marker", { id, viewBox: "0 0 10 10", refX: 9, refY: 5, markerWidth: 7, markerHeight: 7, orient: "auto" });
    m.append(el("svg:path", { d: "M0,0 L10,5 L0,10 z", fill: c }));
    defs.append(m);
  }
  svg.append(defs);
  const depPairs = new Set(edges.filter((e) => e.kind === "dep").map((e) => `${e.from}>${e.to}`));
  for (const e of edges) {
    const a = pos[e.from], b = pos[e.to];
    if (!a || !b) continue;
    if (e.kind === "spawn") {
      if (depPairs.has(`${e.from}>${e.to}`)) continue; // 已经有依赖边了
      const x1 = a.x + W / 2, x2 = b.x + W / 2, y1 = a.y, y2 = b.y;
      const lift = Math.min(TOPPAD - 6, 14 + Math.abs(x2 - x1) / 40);
      svg.append(el("svg:path", {
        d: `M${x1},${y1} C${x1},${Math.min(y1, y2) - lift} ${x2},${Math.min(y1, y2) - lift} ${x2},${y2 - 2}`,
        fill: "none", stroke: css("--muted"), "stroke-width": 1, "stroke-dasharray": "4 4", opacity: 0.6,
        "marker-end": "url(#arr)",
      }));
      continue;
    }
    const isCrit = critEdge.has(`${e.from}>${e.to}`);
    const x1 = a.x + W, y1 = a.y + H / 2, x2 = b.x, y2 = b.y + H / 2;
    const mx = (x1 + x2) / 2;
    svg.append(el("svg:path", {
      d: x2 > x1 ? `M${x1},${y1} C${mx},${y1} ${mx},${y2} ${x2 - 2},${y2}` : `M${a.x + W / 2},${a.y + H} L${b.x + W / 2},${b.y - 2}`,
      fill: "none",
      stroke: isCrit ? css("--text") : css("--muted"),
      "stroke-width": isCrit ? 3 : 1.2,
      "marker-end": `url(#${isCrit ? "arr-crit" : "arr"})`,
    }));
  }
  for (const n of nodes) {
    const p = pos[n.id];
    const g = el("svg:g");
    const fill = color(n.state);
    g.append(el("svg:rect", {
      x: p.x, y: p.y, width: W, height: H, rx: 8, fill,
      stroke: crit.has(n.id) ? css("--text") : "#fff", "stroke-width": crit.has(n.id) ? 3 : 1,
    }));
    const tc = DARK_TEXT.has(n.state) ? css("--text") : "#fff";
    g.append(el("svg:text", { x: p.x + 10, y: p.y + 19, fill: tc, "font-size": 13, "font-weight": 600 }, clip(n.id, 12)));
    g.append(el("svg:text", { x: p.x + 10, y: p.y + 36, fill: tc, "font-size": 11 }, clip(`${n.role}${n.agent ? " · " + n.agent : ""}`, 16)));
    hoverable(g, `${n.id}（${n.role}）\n状态：${STATE_NAME[n.state] || n.state}\nAgent：${n.agent || "—"}\n估计时长：${n.est} s${crit.has(n.id) ? "\n在关键路径上" : ""}`);
    svg.append(g);
  }
  const legend = ["PENDING", "READY", "RUNNING", "DONE", "FAILED"].map((s) => {
    const sp = el("span");
    const i = el("i");
    i.style.background = color(s);
    sp.append(i, STATE_NAME[s]);
    return sp;
  });
  $("#dag-legend").replaceChildren(...legend);
}

// ---------------------------------------------------------------- 时间线
function renderTimeline() {
  const svg = $("#timeline");
  const rows = snap.timeline;
  svg.replaceChildren();
  const wrap = $("#timeline-wrap");
  const width = Math.max(wrap.clientWidth, 560);
  const LEFT = 110, RIGHT = 14, TOP = 22, ROW = 30, BAR = 18;
  const height = TOP + Math.max(rows.length, 1) * ROW + 8;
  svg.setAttribute("width", width);
  svg.setAttribute("height", height);
  svg.setAttribute("viewBox", `0 0 ${width} ${height}`);
  if (!rows.length) {
    svg.append(el("svg:text", { x: 4, y: 40, fill: css("--muted"), "font-size": 13 }, "还没有状态记录。"));
    return;
  }
  const t1 = now();
  const t0 = Math.min(snap.t0, t1 - 5);
  const span = Math.max(t1 - t0, 1);
  const X = (t) => LEFT + ((t - t0) / span) * (width - LEFT - RIGHT);
  // 刻度
  const step = [1, 2, 5, 10, 15, 30, 60, 120, 300, 600, 1800, 3600].find((s) => span / s <= 8) || 7200;
  for (let s = 0; s <= span; s += step) {
    const x = X(t0 + s);
    svg.append(el("svg:line", { x1: x, x2: x, y1: TOP - 4, y2: height - 4, stroke: css("--line") }));
    svg.append(el("svg:text", { x: x + 2, y: 12, fill: css("--muted"), "font-size": 11 }, s >= 60 ? `${Math.floor(s / 60)}m${s % 60 ? (s % 60) + "s" : ""}` : `${s}s`));
  }
  const rowOf = {};
  rows.forEach((r, i) => {
    rowOf[r.agent] = i;
    const y = TOP + i * ROW;
    svg.append(el("svg:text", { x: 4, y: y + BAR - 4, fill: css("--text"), "font-size": 12 }, `${r.agent} ${r.role}`));
    for (const s of r.spans) {
      const end = s.end == null ? t1 : s.end;
      const x1 = X(s.start), x2 = Math.max(X(end), x1 + 1);
      const rect = el("svg:rect", { x: x1, y: y + 2, width: x2 - x1, height: BAR, fill: color(s.state), rx: 2 });
      hoverable(rect, () => `${r.agent} ${STATE_NAME[s.state] || s.state}\n${fmtClock(s.start)} 起，${((s.end == null ? now() : s.end) - s.start).toFixed(1)} s${s.reason ? "\n原因：" + s.reason : ""}`);
      svg.append(rect);
    }
  });
  // 模型调用、工具调用、拦截的刻度
  for (const e of events) {
    const i = rowOf[e.agent];
    const t = parseTime(e.time);
    if (i === undefined || Number.isNaN(t) || t < t0) continue;
    const y = TOP + i * ROW;
    const x = X(t);
    const d = e.data || {};
    let mark;
    if (e.kind === "llm.call") {
      mark = el("svg:circle", { cx: x, cy: y + 2 + BAR / 2, r: 3.2, fill: "#fff", stroke: css("--text"), "stroke-width": 1.2 });
      hoverable(mark, `模型调用 ${fmtClock(t)}\n后端：${d.backend || "—"}\n输入 ${fmtInt(d.prompt_tokens)}（命中 ${fmtInt(d.cached_tokens)}），输出 ${fmtInt(d.output_tokens)}\n延迟 ${d.latency_ms ?? "—"} ms，排队 ${d.queue_ms ?? "—"} ms${d.error ? "\n错误：" + d.error : ""}`);
    } else if (e.kind === "tool.call" || e.kind === "policy.deny") {
      const bad = d.outcome && d.outcome !== "ok";
      mark = el("svg:path", { d: `M${x},${y} l5,8 l-5,8 l-5,-8 z`, transform: `translate(0,${1 + BAR / 2 - 8})`, fill: bad ? css("--failed") : css("--text") });
      hoverable(mark, `工具调用 ${fmtClock(t)}\n工具：${d.tool || "—"}（${d.role || ""}）\n结果：${d.outcome || "—"}${d.reason ? "\n原因：" + d.reason : ""}`);
    } else continue;
    svg.append(mark);
  }
  const legend = ["READY", "THINKING", "ACTING", "WAITING", "SUSPENDED", "FAILED"].map((s) => {
    const sp = el("span");
    const i = el("i");
    i.style.background = color(s);
    sp.append(i, STATE_NAME[s]);
    return sp;
  });
  legend.push(el("span", {}, "○ 模型调用"), el("span", {}, "◆ 工具调用（红色是被拒或失败）"));
  $("#tl-legend").replaceChildren(...legend);
}

// ---------------------------------------------------------------- 安全面板
async function decide(id, decision, buttons) {
  buttons.forEach((b) => { b.disabled = true; });
  try {
    const r = await fetch(`/api/approvals/${encodeURIComponent(id)}`, {
      method: "POST", headers: { "Content-Type": "application/json" }, body: JSON.stringify({ decision }),
    });
    if (!r.ok) {
      const j = await r.json().catch(() => ({}));
      alert(j.error || `HTTP ${r.status}`);
      buttons.forEach((b) => { b.disabled = false; });
    }
  } catch (e) {
    alert(String(e));
    buttons.forEach((b) => { b.disabled = false; });
  }
}
function renderSecurity() {
  const { denials, approvals } = snap.security;
  const box = $("#approvals");
  if (!approvals.length) {
    box.replaceChildren(el("div", { class: "empty" }, snap.mode === "live" ? "没有待审批的请求（tianshud 还没有审批接口）。" : "没有待审批的请求。"));
  } else {
    box.replaceChildren(...approvals.map((a) => {
      const d = a.data || {};
      const div = el("div", { class: "approval" });
      const ok = el("button", { class: "ok" }, "同意");
      const no = el("button", { class: "no" }, "拒绝");
      ok.onclick = () => decide(d.id, "approve", [ok, no]);
      no.onclick = () => decide(d.id, "reject", [ok, no]);
      div.append(el("b", {}, a.agent || "—"), el("span", { class: "grow" }, `${d.role || ""} 想调用 ${d.tool || "?"}：${d.reason || ""}`), ok, no);
      return div;
    }));
  }
  const body = $("#denials tbody");
  if (!denials.length) {
    const tr = el("tr");
    tr.append(el("td", { colspan: 5, class: "empty" }, "没有拦截记录。"));
    body.replaceChildren(tr);
    return;
  }
  body.replaceChildren(...denials.slice().reverse().map((e) => {
    const d = e.data || {};
    const tr = el("tr");
    tr.append(
      el("td", {}, fmtClock(parseTime(e.time))), el("td", {}, e.agent || "—"), el("td", {}, d.role || "—"),
      el("td", {}, d.tool || "—"), el("td", { class: "reason" }, d.reason || d.outcome || "—"),
    );
    return tr;
  }));
}

// ---------------------------------------------------------------- 数据进来
function renderAll() {
  if (!snap) return;
  renderHeader();
  renderAgents();
  renderDag();
  renderTimeline();
  renderSecurity();
}
function takeEvent(e) {
  const key = `${e.seq}|${e.kind}|${e.agent}|${e.time}`;
  if (seenEvent.has(key)) return;
  seenEvent.add(key);
  events.push(e);
  if (events.length > 2000) {
    const old = events.splice(0, 500);
    old.forEach((o) => seenEvent.delete(`${o.seq}|${o.kind}|${o.agent}|${o.time}`));
  }
}
let pendingDraw = false;
function scheduleDraw() {
  if (pendingDraw) return;
  pendingDraw = true;
  requestAnimationFrame(() => { pendingDraw = false; renderAll(); });
}
function connect() {
  const conn = $("#conn");
  const es = new EventSource("/api/events");
  es.addEventListener("open", () => { conn.className = "conn ok"; conn.querySelector("b").textContent = "实时连接"; });
  es.addEventListener("error", () => { conn.className = "conn down"; conn.querySelector("b").textContent = "重连中"; });
  es.addEventListener("snapshot", (m) => {
    const s = JSON.parse(m.data);
    if (!s || !s.agents) return;
    if (snap && snap.t0 !== s.t0 && s.mode === "demo") { events.length = 0; seenEvent.clear(); } // 演示从头播放
    snap = s;
    clockSkew = s.now - Date.now() / 1000;
    scheduleDraw();
  });
  es.addEventListener("event", (m) => { takeEvent(JSON.parse(m.data)); scheduleDraw(); });
}
connect();
// 没有新数据时时间线也要往前走
setInterval(() => { if (snap) renderTimeline(); }, 1000);
addEventListener("resize", () => { if (snap) { renderDag(); renderTimeline(); } });
