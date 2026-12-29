import { showDetail } from "./detail.js";
import { Lanes } from "./lanes.js";
import { call, copy, duration, el, outcome, toast } from "./page.js";

const $ = (selector) => document.querySelector(selector);
const list = $("#list");
const detail = $("#detail");

const exchanges = new Map(); // id -> summary, in order
const rows = new Map(); // id -> <li>
let tunnel;
let selected = 0;
let found; // the ids that match the search, or undefined

const lanes = new Lanes($("#lanes"), $("#tip"), (id) => (location.hash = `#/${id}`));
$("#scale-start").textContent = "1 minute ago";

// The stream of what happens. After an interruption, the browser connects
// again by itself and gets a new start.
const live = new EventSource("/api/live");
live.addEventListener("start", (event) => {
  const data = JSON.parse(event.data);
  exchanges.clear();
  rows.clear();
  list.replaceChildren();
  for (const e of data.exchanges) put(e);
  lanes.reset(data.exchanges);
  showTunnel(data.tunnel);
  route();
  refreshSearch();
});
live.addEventListener("change", (event) => {
  const { exchange, oldest } = JSON.parse(event.data);
  for (const id of exchanges.keys()) {
    if (id >= oldest) break;
    exchanges.delete(id);
    rows.get(id).remove();
    rows.delete(id);
  }
  lanes.forgetBefore(oldest);
  if (exchange) {
    put(exchange);
    lanes.put(exchange);
    if (exchange.id === selected || exchange.replayOf === selected) refreshDetail();
    if (found) refreshSearch();
  } else if (selected && !exchanges.has(selected)) {
    location.hash = "#/";
  }
  showNothing();
});
live.addEventListener("tunnel", (event) => showTunnel(JSON.parse(event.data)));
live.addEventListener("error", () => showTunnel({ ...tunnel, state: "stopped", problem: "The agent does not answer." }));

function showTunnel(t) {
  tunnel = t;
  const names = { connecting: "Connecting", online: "Online", offline: "Connection lost, trying again", stopped: "Stopped" };
  const state = $("#state");
  state.className = `state ${t.state}`;
  if (state.textContent !== names[t.state]) state.textContent = names[t.state];
  state.title = t.problem ?? "";
  const line = $("#route");
  line.replaceChildren();
  if (t.url) {
    line.append(el("a", { href: t.url, target: "_blank", rel: "noreferrer" }, t.url), " goes to ", el("b", {}, t.target));
    if (t.state === "online" && t.rtt) line.append(`, ${duration(t.rtt)} to the server and back`);
  }
  if (t.problem && t.state !== "online") line.append(t.url ? ". " : "", t.problem);
  $("#copy-url").hidden = !t.url;
  document.title = t.url ? `${new URL(t.url).host} in Ginnel` : "Ginnel";
  showNothing();
}

function put(e) {
  exchanges.set(e.id, e);
  const { text, tone } = outcome(e);
  const link = el("a", { href: `#/${e.id}`, "aria-current": e.id === selected && "true" },
    el(`span.status.${tone}`, {}, text),
    el("span.method", {}, e.method),
    el("span.path", { title: e.path }, e.path),
    el("span.tag", {}, e.replayOf ? (e.edited ? "edited" : "again") : { events: "events", websocket: "socket" }[e.kind] ?? ""),
    el("span.took", {}, duration(e.took)),
  );
  const old = rows.get(e.id);
  const row = old ?? el("li");
  const focused = old?.contains(document.activeElement);
  row.replaceChildren(link);
  if (focused) link.focus();
  rows.set(e.id, row);
  row.hidden = !visible(e);
  if (!old) {
    // New rows go on top. Keep still what the reader is looking at or about to
    // click.
    const above = list.scrollTop;
    list.prepend(row);
    if (above > 0 || list.matches(":hover")) {
      if (above === held) held += row.offsetHeight;
      list.scrollTop = above + row.offsetHeight;
    }
  }
}

// How far the list was moved only to keep it still. If the reader hasn't
// scrolled, it returns to the top when the pointer leaves.
let held = 0;
list.addEventListener("pointerleave", () => {
  if (held && list.scrollTop === held) list.scrollTop = 0;
  held = 0;
});

// How long open requests have been open.
setInterval(() => {
  for (const [id, e] of exchanges) {
    if (e.open) rows.get(id).querySelector(".took").textContent = duration(Date.now() - e.started);
  }
}, 1000);

function visible(e) {
  if ($("#only-failed").checked && !["bad", "warn"].includes(outcome(e).tone)) return false;
  return !found || found.has(e.id);
}

function filter() {
  for (const [id, e] of exchanges) rows.get(id).hidden = !visible(e);
  showNothing();
}

let searching;
function refreshSearch() {
  clearTimeout(searching);
  searching = setTimeout(async () => {
    const text = $("#search").value.trim();
    try {
      const ids = text ? await call(`/api/search?q=${encodeURIComponent(text)}`) : undefined;
      if (text !== $("#search").value.trim()) return; // typed on meanwhile
      found = ids && new Set(ids);
      filter();
    } catch (problem) {
      toast(problem.message);
    }
  }, 150);
}

function showNothing() {
  const box = $("#nothing");
  const some = [...rows.values()].some((row) => !row.hidden);
  box.hidden = some;
  list.hidden = !some;
  if (some) return;
  if (exchanges.size) {
    box.replaceChildren(el("h2", {}, "No match"), el("p", {}, "None of the recorded requests fits the search and the filter."));
  } else {
    box.replaceChildren(
      el("h2", {}, "No requests yet"),
      el("p", {}, tunnel?.url ? "Open the public address in a browser, or give it to the service that should call your app. Everything that arrives appears here." : "The tunnel is not open yet."),
    );
  }
}

function route() {
  selected = Number(location.hash.slice(2)) || 0;
  lanes.select(selected);
  for (const [id, row] of rows) row.firstChild.toggleAttribute("aria-current", id === selected);
  rows.get(selected)?.querySelector("a").setAttribute("aria-current", "true");
  $("#main").classList.toggle("showing", selected > 0);
  if (selected) {
    refreshDetail(true);
    rows.get(selected)?.scrollIntoView({ block: "nearest" });
  } else {
    delete detail.dataset.id;
    detail.replaceChildren(el("div.nothing", {},
      el("h2", {}, "Choose a request"),
      el("p", {}, "Its answer, its headers and where the time went appear here. You can then send it again, as it was or changed, without waiting for the sender."),
    ));
  }
}
addEventListener("hashchange", route);

// Open requests change often. One refresh at a time is enough.
let refreshing;
function refreshDetail(now = false) {
  if (refreshing && !now) return;
  clearTimeout(refreshing);
  refreshing = setTimeout(async () => {
    refreshing = undefined;
    const id = selected;
    if (id) await showDetail(detail, id, { edit, stale: () => id !== selected });
  }, now ? 0 : 200);
}

// Changing a request before it is sent again.
const editor = $("#editor");
function edit(e) {
  $("#edit-method").value = e.method;
  $("#edit-path").value = e.path;
  $("#edit-header").value = e.request.header.map(([name, value]) => `${name}: ${value}`).join("\n");
  const body = e.request.body;
  const field = $("#edit-body");
  field.value = "";
  field.disabled = body.size > 0 && !["json", "text", "form"].includes(body.form) || Boolean(body.cut) || body.recorded < body.size;
  field.placeholder = field.disabled ? "This body can't be edited here. It is sent as it was." : "";
  if (!field.disabled) field.value = body.raw ?? body.text ?? "";
  field.dataset.before = field.value;
  $("#edit-problem").hidden = true;
  editor.dataset.id = e.id;
  editor.showModal();
}
$("#edit-cancel").addEventListener("click", () => editor.close());
$("#editor-form").addEventListener("submit", async (event) => {
  event.preventDefault();
  const problem = $("#edit-problem");
  const header = {};
  for (const line of $("#edit-header").value.split("\n")) {
    if (!line.trim()) continue;
    const colon = line.indexOf(":");
    if (colon < 1) {
      problem.textContent = `A header needs a name, a colon and a value. This line has no name: ${line}`;
      problem.hidden = false;
      return;
    }
    (header[line.slice(0, colon).trim()] ??= []).push(line.slice(colon + 1).trim());
  }
  const change = { method: $("#edit-method").value.trim(), path: $("#edit-path").value.trim(), header };
  const body = $("#edit-body");
  // The body is shown indented. If nobody touched it, it goes out byte by byte
  // as it came, which signatures depend on.
  if (!body.disabled && body.value !== body.dataset.before) change.body = body.value;
  try {
    const { id } = await call(`/api/exchanges/${editor.dataset.id}/replay`, {
      method: "POST",
      headers: { "Content-Type": "application/json" },
      body: JSON.stringify(change),
    });
    editor.close();
    location.hash = `#/${id}`;
  } catch (trouble) {
    problem.textContent = trouble.message;
    problem.hidden = false;
  }
});

$("#filter").addEventListener("submit", (event) => event.preventDefault());
$("#search").addEventListener("input", refreshSearch);
$("#only-failed").addEventListener("change", filter);
$("#copy-url").addEventListener("click", () => copy(tunnel.url, "Address"));
$("#clear").addEventListener("click", () => call("/api/exchanges", { method: "DELETE" }).catch((problem) => toast(problem.message)));

// Up and down walk through the list.
list.addEventListener("keydown", (event) => {
  const step = { ArrowDown: "nextElementSibling", ArrowUp: "previousElementSibling" }[event.key];
  if (!step) return;
  event.preventDefault();
  let row = document.activeElement.closest("li")?.[step];
  while (row?.hidden) row = row[step];
  const link = row?.querySelector("a");
  if (link) {
    link.focus();
    location.replace(link.hash);
  }
});
