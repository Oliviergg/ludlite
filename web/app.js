"use strict";

const app = document.getElementById("app");
const crumb = document.getElementById("crumb");
const css = (name) => getComputedStyle(document.body).getPropertyValue(name).trim();
const NUMERIC = new Set(["int2", "int4", "int8", "float4", "float8", "numeric", "oid"]);
const TEMPORAL = new Set(["date", "timestamp", "timestamptz"]);
const nf = new Intl.NumberFormat("fr-FR", { maximumFractionDigits: 2 });
const FR_LOCALE = { decimal: ",", thousands: "\u202f", grouping: [3], currency: ["", "\u00a0€"] };

function el(tag, attrs = {}, ...kids) {
  const e = document.createElement(tag);
  for (const [k, v] of Object.entries(attrs)) {
    if (k === "class") e.className = v;
    else if (k.startsWith("on")) e.addEventListener(k.slice(2), v);
    else if (v !== undefined && v !== null) e.setAttribute(k, v);
  }
  for (const k of kids.flat()) if (k !== null && k !== undefined) e.append(k);
  return e;
}

async function api(path) {
  const r = await fetch(path, { credentials: "same-origin" });
  const body = await r.json().catch(() => ({ error: r.statusText }));
  if (!r.ok) throw new Error(body.error || r.statusText);
  return body;
}

// ---------- routing ----------

let poll = null;
function route() {
  clearInterval(poll);
  const m = location.pathname.match(/^\/d\/([^/]+)/);
  if (m) showDashboard(decodeURIComponent(m[1]));
  else showList();
}
window.addEventListener("popstate", route);

async function showList() {
  crumb.textContent = "";
  document.title = "ludlite";
  app.replaceChildren(el("p", { class: "loading" }, "Chargement…"));
  try {
    const ds = await api("/api/dashboards");
    app.replaceChildren(
      el("h1", {}, "Dashboards"),
      ds.length
        ? el("div", { class: "list" }, ds.map((d) =>
            el("a", { class: "card", href: `/d/${d.id}` },
              el("b", {}, d.title),
              el("span", { class: "muted" }, d.description || `${d.tiles.length} tuile(s)`))))
        : el("p", { class: "lede" },
            "Aucun dashboard. Demande à ton agent (via le MCP) d'en créer un : « fais-moi un dashboard des ventes par mois »."),
    );
  } catch (e) {
    app.replaceChildren(el("p", { class: "error" }, e.message));
  }
}

// ---------- dashboard ----------

function currentValues(d) {
  const q = new URLSearchParams(location.search);
  const vals = {};
  for (const f of d.filters || []) {
    vals[f.name] = q.has("f." + f.name) ? q.get("f." + f.name) : f.default ?? "";
  }
  return vals;
}

function tileQuery(d) {
  const q = new URLSearchParams(location.search);
  const out = new URLSearchParams();
  for (const f of d.filters || []) if (q.has("f." + f.name)) out.set("f." + f.name, q.get("f." + f.name));
  return out.toString();
}

async function showDashboard(id) {
  app.replaceChildren(el("p", { class: "loading" }, "Chargement…"));
  let d;
  try {
    d = await api(`/api/dashboards/${encodeURIComponent(id)}`);
  } catch (e) {
    app.replaceChildren(el("p", { class: "error" }, e.message));
    return;
  }
  renderDashboard(d);
  // The agent edits dashboards through MCP: reload when the file changes.
  poll = setInterval(async () => {
    try {
      const n = await api(`/api/dashboards/${encodeURIComponent(id)}`);
      if (n.version !== d.version) { d = n; renderDashboard(d); }
    } catch {}
  }, 3000);
}

function renderDashboard(d) {
  document.title = `${d.title} · ludlite`;
  crumb.textContent = "/ " + d.title;
  const grid = el("div", { class: "grid" });
  app.replaceChildren(
    el("h1", {}, d.title),
    d.description ? el("p", { class: "lede" }, d.description) : null,
    renderFilters(d, () => loadTiles(d, grid)),
    grid,
  );
  loadTiles(d, grid);
}

function renderFilters(d, onChange) {
  if (!d.filters || !d.filters.length) return null;
  const vals = currentValues(d);
  const set = (name, value) => {
    const q = new URLSearchParams(location.search);
    q.set("f." + name, value);
    history.replaceState(null, "", `${location.pathname}?${q}`);
    onChange();
  };
  return el("div", { class: "filters" }, d.filters.map((f) => {
    let input;
    if (f.type === "bool") {
      input = el("select", {}, el("option", { value: "" }, "Tous"), el("option", { value: "true" }, "Oui"), el("option", { value: "false" }, "Non"));
    } else if (f.options_sql) {
      input = el("select", {}, el("option", { value: "" }, "Tous"));
      api(`/api/dashboards/${d.id}/filters/${f.name}/options`).then((opts) => {
        for (const o of opts) input.append(el("option", { value: String(o) }, String(o)));
        input.value = String(vals[f.name] ?? "");
      }).catch(() => {});
    } else {
      const type = { int: "number", number: "number", date: "date" }[f.type] || "search";
      input = el("input", { type, placeholder: "Tous", step: f.type === "number" ? "any" : undefined });
    }
    input.value = String(vals[f.name] ?? "");
    input.addEventListener("change", () => set(f.name, input.value));
    return el("label", {}, f.label || f.name, input);
  }));
}

function loadTiles(d, grid) {
  const qs = tileQuery(d);
  grid.replaceChildren(...d.tiles.map((t) => {
    const body = el("div", { class: "body" }, el("span", { class: "loading" }, "…"));
    const foot = el("div", { class: "foot" });
    let showTable = false, last = null;
    const toggle = ["kpi", "table"].includes(t.viz.type) ? null :
      el("button", { class: "toggle", type: "button", title: "Basculer graphique / tableau", onclick: () => {
        showTable = !showTable;
        toggle.textContent = showTable ? "Graphique" : "Tableau";
        if (last) draw(t, last, body, showTable);
      } }, "Tableau");
    const tile = el("section", { class: "tile", style: `grid-column: span ${t.width || 6}` },
      el("header", {}, el("h2", {}, t.title), toggle),
      t.description ? el("p", { class: "desc" }, t.description) : null,
      body, foot);
    api(`/api/dashboards/${d.id}/tiles/${t.id}${qs ? "?" + qs : ""}`).then((res) => {
      last = res;
      draw(t, res, body, showTable);
      foot.textContent = `${res.row_count}${res.truncated ? "+" : ""} ligne(s) · ${res.elapsed_ms} ms`;
    }).catch((e) => body.replaceChildren(el("p", { class: "error" }, e.message)));
    return tile;
  }));
}

// ---------- rendering ----------

function toObjects(res) {
  return res.rows.map((r) => Object.fromEntries(res.columns.map((c, i) => [c.name, r[i]])));
}

function fieldType(res, name) {
  const c = res.columns.find((c) => c.name === name);
  if (!c) return "nominal";
  if (NUMERIC.has(c.type)) return "quantitative";
  if (TEMPORAL.has(c.type)) return "temporal";
  return "nominal";
}

function draw(t, res, body, asTable) {
  if (t.viz.type === "table" || asTable) return body.replaceChildren(renderTable(res));
  if (t.viz.type === "kpi") return body.replaceChildren(renderKPI(t, res));
  const div = el("div", { class: "chart" });
  body.replaceChildren(div);
  if (!res.rows.length) return body.replaceChildren(el("p", { class: "muted" }, "Aucune donnée."));
  vegaEmbed(div, vlSpec(t, res), { actions: { export: true, source: false, compiled: false, editor: false }, renderer: "svg", formatLocale: FR_LOCALE })
    .catch((e) => body.replaceChildren(el("p", { class: "error" }, e.message)));
}

function renderKPI(t, res) {
  const col = t.viz.y || res.columns[0]?.name;
  const v = res.rows[0]?.[res.columns.findIndex((c) => c.name === col)];
  const txt = v === null || v === undefined ? "—" : typeof v === "number" || !isNaN(Number(v)) ? nf.format(Number(v)) : String(v);
  return el("div", { class: "kpi" }, txt, t.viz.unit ? el("small", {}, t.viz.unit) : null);
}

function renderTable(res) {
  const numeric = res.columns.map((c) => NUMERIC.has(c.type));
  return el("div", { class: "table-wrap" }, el("table", {},
    el("thead", {}, el("tr", {}, res.columns.map((c) => el("th", { class: NUMERIC.has(c.type) ? "num" : "" }, c.name)))),
    el("tbody", {}, res.rows.map((r) => el("tr", {}, r.map((v, i) => {
      if (v === null) return el("td", { class: "null" }, "null");
      const s = typeof v === "object" ? JSON.stringify(v) : numeric[i] ? nf.format(Number(v)) : String(v);
      return el("td", { class: numeric[i] ? "num" : "" }, s);
    }))))));
}

function vlSpec(t, res) {
  const v = t.viz;
  const data = toObjects(res);
  const series = css("--series").split(",").map((s) => s.trim());
  const ink = css("--text-secondary"), grid = css("--grid"), text = css("--text-primary");
  const enc = (name, extra = {}) => ({ field: name, type: fieldType(res, name), ...extra });
  const tooltip = res.columns.map((c) => ({ field: c.name, type: fieldType(res, c.name) }));
  const color = v.color ? { color: enc(v.color, { type: "nominal", scale: { range: series }, legend: { orient: "top", title: null } }) } : {};
  let mark, encoding;

  switch (v.type) {
    case "pie":
      mark = { type: "arc", innerRadius: 50, stroke: css("--surface-1"), strokeWidth: 2 };
      encoding = {
        theta: enc(v.y, { type: "quantitative", stack: true }),
        color: enc(v.x, { type: "nominal", scale: { range: series }, legend: { orient: "right", title: null } }),
        tooltip,
      };
      break;
    case "scatter":
      mark = { type: "point", filled: true, size: 70, opacity: 0.85 };
      encoding = { x: enc(v.x, { scale: { zero: false } }), y: enc(v.y, { scale: { zero: false } }), tooltip, ...color };
      break;
    case "line":
    case "area":
      mark = v.type === "line"
        ? { type: "line", strokeWidth: 2, point: { size: 64, filled: true } }
        : { type: "area", line: { strokeWidth: 2 }, opacity: 0.85 };
      encoding = { x: enc(v.x), y: enc(v.y, { type: "quantitative" }), tooltip, ...color };
      if (!v.color) mark.color = series[0];
      break;
    default: { // bar
      const xt = fieldType(res, v.x);
      const horizontal = xt === "nominal" && (new Set(data.map((r) => r[v.x])).size > 8 || data.some((r) => String(r[v.x]).length > 14));
      const cat = enc(v.x, xt === "temporal" ? { timeUnit: "yearmonthdate", title: v.x } : { sort: v.color ? null : (horizontal ? "-x" : null), axis: { labelLimit: 180 } });
      const val = enc(v.y, { type: "quantitative" });
      mark = { type: "bar", cornerRadiusEnd: 4, stroke: css("--surface-1"), strokeWidth: v.color ? 2 : 0 };
      if (!v.color) mark.color = series[0];
      encoding = horizontal ? { y: cat, x: val, tooltip, ...color } : { x: cat, y: val, tooltip, ...color };
    }
  }

  const base = {
    $schema: "https://vega.github.io/schema/vega-lite/v5.json",
    data: { values: data },
    width: "container",
    height: v.type === "pie" ? 220 : Math.max(220, v.type === "bar" && encoding.y?.type === "nominal" ? new Set(data.map((r) => r[v.x])).size * 22 : 0),
    autosize: { type: "fit-x", contains: "padding" },
    background: null,
    mark, encoding,
    config: {
      view: { stroke: null },
      font: "system-ui, sans-serif",
      axis: { labelColor: ink, titleColor: ink, gridColor: grid, domainColor: grid, tickColor: grid, labelFontSize: 11, titleFontSize: 11, titleFontWeight: 500 },
      legend: { labelColor: text, titleColor: ink, labelFontSize: 11, symbolType: "circle" },
      range: { category: series },
    },
  };
  return v.spec ? { ...base, ...v.spec, data: { values: data } } : base;
}

route();
