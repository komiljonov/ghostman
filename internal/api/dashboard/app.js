// Ghostman admin dashboard. No dependencies, no inline script (the page's CSP
// allows only this file). User-supplied text is only ever set through
// textContent, never parsed as HTML.
"use strict";

(() => {
  const API = "/api/v1";
  const TOKEN_KEY = "ghostman.dashboard.token";
  const PAGE = 50;

  const COLORS = { accent: "#7b83ff", second: "#4fb3c8" };

  const $ = (id) => document.getElementById(id);
  const state = {
    token: sessionStorage.getItem(TOKEN_KEY) || "",
    stats: null,
    tab: "overview",
    users: { q: "", sort: "last_active", offset: 0, total: 0, loaded: false },
    projects: { q: "", sort: "last_active", offset: 0, total: 0, loaded: false },
  };

  // --- DOM helpers ---------------------------------------------------------

  function el(tag, attrs, ...children) {
    const node = document.createElement(tag);
    for (const [k, v] of Object.entries(attrs || {})) {
      if (v === undefined || v === null) continue;
      if (k === "class") node.className = v;
      else if (k === "text") node.textContent = v;
      else node.setAttribute(k, v);
    }
    for (const child of children) {
      if (child === null || child === undefined) continue;
      node.append(child instanceof Node ? child : document.createTextNode(String(child)));
    }
    return node;
  }

  const SVG_NS = "http://www.w3.org/2000/svg";
  function svg(tag, attrs) {
    const node = document.createElementNS(SVG_NS, tag);
    for (const [k, v] of Object.entries(attrs || {})) node.setAttribute(k, v);
    return node;
  }

  const nf = new Intl.NumberFormat();
  const fmt = (n) => nf.format(n);

  function relTime(iso) {
    const diff = (Date.now() - new Date(iso).getTime()) / 1000;
    if (diff < 60) return "just now";
    const units = [
      [60, "min"], [3600, "h"], [86400, "d"], [86400 * 30, "mo"], [86400 * 365, "y"],
    ];
    let label = "";
    for (let i = units.length - 1; i >= 0; i--) {
      if (diff >= units[i][0]) { label = Math.floor(diff / units[i][0]) + " " + units[i][1]; break; }
    }
    return label + " ago";
  }

  function absTime(iso) {
    return new Date(iso).toLocaleString(undefined, { dateStyle: "medium", timeStyle: "short" });
  }

  function shortDate(iso) {
    return new Date(iso).toLocaleDateString(undefined, { day: "numeric", month: "short", year: "numeric" });
  }

  // --- API -----------------------------------------------------------------

  class ApiError extends Error {
    constructor(status, message) { super(message); this.status = status; }
  }

  async function api(path, opts = {}) {
    const headers = { Accept: "application/json" };
    if (opts.body) headers["Content-Type"] = "application/json";
    if (state.token) headers.Authorization = "Bearer " + state.token;
    const res = await fetch(API + path, {
      method: opts.method || "GET",
      headers,
      body: opts.body ? JSON.stringify(opts.body) : undefined,
      cache: "no-store",
    });
    if (res.status === 204) return null;
    let data = null;
    try { data = await res.json(); } catch { /* not JSON */ }
    if (!res.ok) {
      const msg = (data && data.error && data.error.message) || res.statusText || "request failed";
      throw new ApiError(res.status, msg);
    }
    return data;
  }

  // --- auth ----------------------------------------------------------------

  function showLogin(message) {
    $("app").hidden = true;
    $("login").hidden = false;
    $("login-error").hidden = !message;
    $("login-error").textContent = message || "";
    $("login-email").focus();
  }

  function forgetSession() {
    state.token = "";
    sessionStorage.removeItem(TOKEN_KEY);
  }

  $("login-form").addEventListener("submit", async (event) => {
    event.preventDefault();
    const button = $("login-submit");
    button.disabled = true;
    $("login-error").hidden = true;
    try {
      const data = await api("/auth/login", {
        method: "POST",
        body: { email: $("login-email").value.trim(), password: $("login-password").value },
      });
      state.token = data.token;
      sessionStorage.setItem(TOKEN_KEY, data.token);
      $("login-password").value = "";
      await start();
    } catch (err) {
      showLogin(err.status === 429 ? "Too many attempts. Wait a minute and try again." : err.message);
    } finally {
      button.disabled = false;
    }
  });

  $("logout").addEventListener("click", async () => {
    try { await api("/auth/logout", { method: "POST" }); } catch { /* already gone */ }
    forgetSession();
    showLogin("");
  });

  // Any 401 sends the user back to the login form; a 404 from an admin route
  // means the account is not in ADMIN_EMAILS.
  function handleError(err) {
    if (err.status === 401) {
      forgetSession();
      showLogin("Your session has ended. Sign in again.");
      return;
    }
    if (err.status === 404) {
      api("/auth/logout", { method: "POST" }).catch(() => {});
      forgetSession();
      showLogin("This account does not have dashboard access.");
      return;
    }
    $("app-error").hidden = false;
    $("app-error").textContent = err.message;
  }

  async function start() {
    if (!state.token) { showLogin(""); return; }
    try {
      const [me] = await Promise.all([api("/me"), loadStats()]);
      $("whoami").textContent = me.email || "";
      $("login").hidden = true;
      $("app").hidden = false;
      renderOverview();
      if (state.tab !== "overview") loadTab(state.tab);
    } catch (err) {
      handleError(err);
    }
  }

  // --- tabs ----------------------------------------------------------------

  document.querySelectorAll(".tab").forEach((button) => {
    button.addEventListener("click", () => selectTab(button.dataset.tab));
  });

  function selectTab(tab) {
    state.tab = tab;
    document.querySelectorAll(".tab").forEach((b) => b.setAttribute("aria-selected", String(b.dataset.tab === tab)));
    for (const name of ["overview", "users", "projects"]) $("tab-" + name).hidden = name !== tab;
    if (tab === "overview") renderOverview();
    else if (!state[tab].loaded) loadTab(tab);
  }

  $("refresh").addEventListener("click", async () => {
    $("app-error").hidden = true;
    try {
      if (state.tab === "overview") { await loadStats(); renderOverview(); }
      else await loadTab(state.tab);
    } catch (err) { handleError(err); }
  });

  // --- overview ------------------------------------------------------------

  async function loadStats() {
    const days = $("range").value;
    state.stats = await api("/admin/stats?days=" + encodeURIComponent(days) + "&months=12");
  }

  $("range").addEventListener("change", async () => {
    try { await loadStats(); renderOverview(); } catch (err) { handleError(err); }
  });

  function kpi(label, value, sub) {
    return el("div", { class: "kpi" },
      el("div", { class: "label", text: label }),
      el("div", { class: "value", text: value }),
      sub ? el("div", { class: "sub" }, ...sub) : null);
  }

  function pct(part, whole) {
    if (!whole) return "0%";
    return Math.round((part / whole) * 100) + "%";
  }

  function renderOverview() {
    const s = state.stats;
    if (!s) return;
    $("generated").textContent = "Updated " + absTime(s.generated_at) + " · days in " + s.timezone;

    const up = (n) => el("span", { class: "up", text: "+" + fmt(n) });
    $("kpis").replaceChildren(
      kpi("Users", fmt(s.totals.users), [up(s.users.new_7d), " this week · ", up(s.users.new_30d), " in 30 days"]),
      kpi("Active today", fmt(s.users.active_1d), [pct(s.users.active_1d, s.totals.users) + " of users, last 24 h"]),
      kpi("Active this week", fmt(s.users.active_7d), [pct(s.users.active_7d, s.totals.users) + " of users, last 7 days"]),
      kpi("Active this month", fmt(s.users.active_30d), [pct(s.users.active_30d, s.totals.users) + " of users, last 30 days"]),
      kpi("Activated", fmt(s.users.with_requests), [pct(s.users.with_requests, s.totals.users) + " own a project with requests"]),
      kpi("Projects", fmt(s.totals.projects), [fmt(s.projects.active_7d) + " active this week · ", up(s.projects.new_30d), " in 30 days"]),
      kpi("Requests", fmt(s.totals.requests), [fmt(s.totals.folders) + " folders"]),
      kpi("Live tunnels", fmt(s.totals.live_tunnels), ["connected right now"]),
    );

    const totals = [
      ["Teams", s.totals.teams], ["Environments", s.totals.environments], ["Webhooks", s.totals.webhooks],
      ["Captures", s.totals.captures], ["Examples", s.totals.examples], ["Proxies", s.totals.proxies],
      ["Projects active today", s.projects.active_1d], ["Projects active 30 d", s.projects.active_30d],
      ["New users today", s.users.new_1d],
    ];
    $("totals").replaceChildren(...totals.map(([label, n]) => el("span", null, label + " ", el("b", { text: fmt(n) }))));

    const dayLabels = s.daily.map((d) => d.day);
    const monthLabels = s.monthly.map((m) => m.month);

    lineChart($("chart-active"), $("legend-active"), dayLabels, [
      { name: "Daily active", color: COLORS.accent, values: s.daily.map((d) => d.active_users) },
      { name: "Weekly active", color: COLORS.second, values: s.daily.map((d) => d.weekly_active_users) },
    ], dayTick);
    barChart($("chart-registrations"), dayLabels, s.daily.map((d) => d.registrations), "Registrations", COLORS.accent, dayTick);
    lineChart($("chart-content"), $("legend-content"), dayLabels, [
      { name: "Projects", color: COLORS.accent, values: s.daily.map((d) => d.new_projects) },
      { name: "Requests", color: COLORS.second, values: s.daily.map((d) => d.new_requests) },
    ], dayTick);
    comboChart($("chart-growth"), $("legend-growth"), monthLabels,
      { name: "New users", color: COLORS.second, values: s.monthly.map((m) => m.registrations) },
      { name: "Total users", color: COLORS.accent, values: s.monthly.map((m) => m.total_users) },
      monthTick);
    barChart($("chart-mau"), monthLabels, s.monthly.map((m) => m.active_users), "Active users", COLORS.accent, monthTick);
  }

  function dayTick(label) {
    return new Date(label + "T00:00:00").toLocaleDateString(undefined, { day: "numeric", month: "short" });
  }

  function monthTick(label) {
    return new Date(label + "-01T00:00:00").toLocaleDateString(undefined, { month: "short", year: "numeric" });
  }

  // --- charts --------------------------------------------------------------

  const PAD = { top: 10, right: 12, bottom: 24, left: 40 };

  // niceMax rounds the axis top up so its four gridlines land on whole
  // numbers from the 1-2-5 sequence: every series here is a count.
  function niceMax(max) {
    const raw = Math.max(max, 1) / 4;
    const exp = Math.pow(10, Math.floor(Math.log10(raw)));
    for (const m of [1, 2, 5, 10]) {
      const step = Math.max(1, m * exp);
      if (step >= raw) return step * 4;
    }
    return Math.ceil(raw) * 4;
  }

  // frame draws the grid and axes and returns the plot geometry.
  function frame(container, labels, maxValue, tick) {
    container.replaceChildren();
    const width = Math.max(container.clientWidth, 200);
    const height = container.clientHeight || 220;
    const root = svg("svg", { viewBox: `0 0 ${width} ${height}`, role: "img" });
    const plotW = width - PAD.left - PAD.right;
    const plotH = height - PAD.top - PAD.bottom;
    const max = niceMax(maxValue);
    const y = (v) => PAD.top + plotH - (v / max) * plotH;

    for (let i = 0; i <= 4; i++) {
      const v = (max / 4) * i;
      const yy = y(v);
      root.append(svg("line", { class: "gridline", x1: PAD.left, x2: width - PAD.right, y1: yy, y2: yy }));
      const t = svg("text", { x: PAD.left - 8, y: yy + 4, "text-anchor": "end" });
      t.textContent = Number.isInteger(v) ? fmt(v) : v.toFixed(1);
      root.append(t);
    }

    const n = labels.length;
    const step = plotW / Math.max(n, 1);
    const xCenter = (i) => PAD.left + step * i + step / 2;
    const every = Math.max(1, Math.ceil(n / Math.floor(plotW / 70)));
    for (let i = 0; i < n; i += every) {
      const t = svg("text", { x: xCenter(i), y: height - 6, "text-anchor": "middle" });
      t.textContent = tick(labels[i]);
      root.append(t);
    }

    container.append(root);
    return { root, width, height, plotW, plotH, step, xCenter, y, n };
  }

  // hover wires the shared tooltip to the plot: nearest index under the cursor.
  function hover(geo, labels, rows, tick) {
    const tooltip = $("tooltip");
    const line = svg("line", { class: "hover-line", y1: PAD.top, y2: PAD.top + geo.plotH, visibility: "hidden" });
    geo.root.append(line);
    const overlay = svg("rect", {
      x: PAD.left, y: PAD.top, width: geo.plotW, height: geo.plotH, fill: "transparent",
    });
    geo.root.append(overlay);

    overlay.addEventListener("mousemove", (event) => {
      const box = geo.root.getBoundingClientRect();
      const scale = geo.width / box.width;
      const x = (event.clientX - box.left) * scale - PAD.left;
      const i = Math.min(geo.n - 1, Math.max(0, Math.floor(x / geo.step)));
      line.setAttribute("x1", geo.xCenter(i));
      line.setAttribute("x2", geo.xCenter(i));
      line.setAttribute("visibility", "visible");

      tooltip.replaceChildren(el("div", { class: "t-title", text: tick(labels[i], true) }));
      for (const row of rows) {
        const swatch = el("i");
        swatch.style.background = row.color;
        tooltip.append(el("div", { class: "t-row" },
          el("span", null, swatch, row.name), el("b", { text: fmt(row.values[i]) })));
      }
      tooltip.hidden = false;
      const left = Math.min(event.clientX + 14, window.innerWidth - tooltip.offsetWidth - 8);
      tooltip.style.left = left + "px";
      tooltip.style.top = (event.clientY + 14) + "px";
    });
    overlay.addEventListener("mouseleave", () => {
      tooltip.hidden = true;
      line.setAttribute("visibility", "hidden");
    });
  }

  function legend(container, entries) {
    if (!container) return;
    container.replaceChildren(...entries.map((e) => {
      const swatch = el("i", { class: e.bar ? "bar" : "" });
      swatch.style.background = e.color;
      return el("span", null, swatch, e.name);
    }));
  }

  function empty(container, values) {
    if (values.some((v) => v > 0)) return false;
    container.replaceChildren(el("div", { class: "empty", text: "No data in this range yet" }));
    return true;
  }

  function linePath(geo, values) {
    return values.map((v, i) => (i ? "L" : "M") + geo.xCenter(i).toFixed(1) + " " + geo.y(v).toFixed(1)).join(" ");
  }

  function lineChart(container, legendEl, labels, series, tick) {
    legend(legendEl, series);
    if (empty(container, series.flatMap((s) => s.values))) return;
    const geo = frame(container, labels, Math.max(...series.flatMap((s) => s.values)), tick);
    series.forEach((s, idx) => {
      if (idx === 0) {
        const area = linePath(geo, s.values) +
          ` L ${geo.xCenter(geo.n - 1).toFixed(1)} ${geo.y(0)} L ${geo.xCenter(0).toFixed(1)} ${geo.y(0)} Z`;
        geo.root.append(svg("path", { d: area, fill: s.color, opacity: 0.08 }));
      }
      geo.root.append(svg("path", {
        d: linePath(geo, s.values), fill: "none", stroke: s.color, "stroke-width": 2,
        "stroke-linejoin": "round", "stroke-linecap": "round",
      }));
    });
    hover(geo, labels, series, tick);
  }

  function bars(geo, values, color, opacity) {
    const w = Math.max(1, Math.min(geo.step * 0.7, 28));
    values.forEach((v, i) => {
      if (v <= 0) return;
      const top = geo.y(v);
      geo.root.append(svg("rect", {
        x: geo.xCenter(i) - w / 2, y: top, width: w, height: Math.max(1, geo.y(0) - top),
        rx: Math.min(3, w / 3), fill: color, opacity: opacity ?? 1,
      }));
    });
  }

  function barChart(container, labels, values, name, color, tick) {
    if (empty(container, values)) return;
    const geo = frame(container, labels, Math.max(...values), tick);
    bars(geo, values, color);
    hover(geo, labels, [{ name, color, values }], tick);
  }

  // comboChart: bars (left series) and a line (right series) on one scale.
  function comboChart(container, legendEl, labels, barSeries, lineSeries, tick) {
    legend(legendEl, [{ ...barSeries, bar: true }, lineSeries]);
    if (empty(container, lineSeries.values.concat(barSeries.values))) return;
    const geo = frame(container, labels, Math.max(...lineSeries.values, ...barSeries.values), tick);
    bars(geo, barSeries.values, barSeries.color, 0.8);
    geo.root.append(svg("path", {
      d: linePath(geo, lineSeries.values), fill: "none", stroke: lineSeries.color, "stroke-width": 2,
      "stroke-linejoin": "round",
    }));
    lineSeries.values.forEach((v, i) => geo.root.append(svg("circle", {
      cx: geo.xCenter(i), cy: geo.y(v), r: 2.5, fill: lineSeries.color,
    })));
    hover(geo, labels, [lineSeries, barSeries], tick);
  }

  let resizeTimer = 0;
  window.addEventListener("resize", () => {
    clearTimeout(resizeTimer);
    resizeTimer = setTimeout(() => { if (state.tab === "overview") renderOverview(); }, 150);
  });

  // --- lists ---------------------------------------------------------------

  function activityDot(iso) {
    const age = Date.now() - new Date(iso).getTime();
    const cls = age < 86400e3 ? "dot live" : age < 7 * 86400e3 ? "dot week" : "dot";
    return el("span", { class: cls });
  }

  function timeCell(iso, withDot) {
    return el("td", { title: absTime(iso) }, withDot ? activityDot(iso) : null, relTime(iso));
  }

  const listConfig = {
    users: {
      path: "/admin/users",
      key: "users",
      columns: 7,
      row: (u) => el("tr", null,
        el("td", { class: "truncate", text: u.email, title: u.email }),
        el("td", { class: "truncate" + (u.name ? "" : " dim"), text: u.name || "—" }),
        el("td", { title: absTime(u.created_at), text: shortDate(u.created_at) }),
        timeCell(u.last_active_at, true),
        el("td", { class: "num", text: fmt(u.teams) }),
        el("td", { class: "num", text: fmt(u.projects) }),
        el("td", { class: "num", text: fmt(u.requests) })),
    },
    projects: {
      path: "/admin/projects",
      key: "projects",
      columns: 8,
      row: (p) => el("tr", null,
        el("td", { class: "truncate", text: p.name, title: p.name }),
        el("td", { class: "truncate", text: p.team, title: p.team }),
        el("td", { class: "truncate", text: p.owner_email, title: p.owner_email }),
        el("td", { title: absTime(p.created_at), text: shortDate(p.created_at) }),
        timeCell(p.last_active_at, true),
        el("td", { class: "num", text: fmt(p.members) }),
        el("td", { class: "num", text: fmt(p.folders) }),
        el("td", { class: "num", text: fmt(p.requests) })),
    },
  };

  async function loadTab(tab) {
    const cfg = listConfig[tab];
    const s = state[tab];
    const params = new URLSearchParams({ sort: s.sort, limit: String(PAGE), offset: String(s.offset) });
    if (s.q) params.set("q", s.q);
    try {
      const data = await api(cfg.path + "?" + params);
      s.total = data.total;
      s.loaded = true;
      const rows = data[cfg.key];
      const body = $(tab + "-body");
      if (!rows.length) {
        body.replaceChildren(el("tr", { class: "empty-row" }, el("td", { colspan: cfg.columns, text: s.q ? "No matches" : "Nothing here yet" })));
      } else {
        body.replaceChildren(...rows.map(cfg.row));
      }
      const from = rows.length ? s.offset + 1 : 0;
      $(tab + "-range").textContent = `${fmt(from)}–${fmt(s.offset + rows.length)} of ${fmt(s.total)}`;
      $(tab + "-prev").disabled = s.offset === 0;
      $(tab + "-next").disabled = s.offset + rows.length >= s.total;
    } catch (err) {
      handleError(err);
    }
  }

  for (const tab of ["users", "projects"]) {
    const s = state[tab];
    let debounce = 0;
    $(tab + "-q").addEventListener("input", (event) => {
      clearTimeout(debounce);
      debounce = setTimeout(() => { s.q = event.target.value.trim(); s.offset = 0; loadTab(tab); }, 250);
    });
    $(tab + "-sort").addEventListener("change", (event) => { s.sort = event.target.value; s.offset = 0; loadTab(tab); });
    $(tab + "-prev").addEventListener("click", () => { s.offset = Math.max(0, s.offset - PAGE); loadTab(tab); });
    $(tab + "-next").addEventListener("click", () => { s.offset += PAGE; loadTab(tab); });
  }

  start();
})();
