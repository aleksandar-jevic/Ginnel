// The right side: one request with its answer.

import { call, clock, copy, duration, el, outcome, size, toast } from "./page.js";

// The values of these headers are hidden until someone asks for them, because
// consoles end up in screenshots and shared screens.
const secret = /^(authorization|proxy-authorization|cookie|set-cookie)$|token|secret|api-?key|password/i;

export async function showDetail(box, id, { edit, stale }) {
  let e, comparison;
  try {
    e = await call(`/api/exchanges/${id}`);
    if (e.replayOf && !e.open) comparison = await call(`/api/exchanges/${id}/comparison`).catch(() => undefined);
  } catch (problem) {
    if (!stale()) box.replaceChildren(back(), el("p.empty", {}, problem.message));
    return;
  }
  if (stale()) return;

  // A refresh must not close what was opened or lose the place.
  const scroll = box.dataset.id === String(id) ? box.scrollTop : 0;
  const opened = new Set([...box.querySelectorAll("details[open]")].map((d) => d.dataset.name));
  const first = box.dataset.id === undefined;
  box.dataset.id = id;

  box.replaceChildren(
    ...[
      back(),
      head(e, edit),
      e.failed && el("p.failed", {}, e.failed),
      phases(e),
      again(e),
      comparison && compare(comparison),
      el("div.sides", {}, side("Answer", "answer", e, e.answer), side("Request", "request", e, e.request)),
    ].filter(Boolean),
  );
  if (!first) for (const d of box.querySelectorAll("details")) d.open = opened.has(d.dataset.name);
  box.scrollTop = scroll;
}

const back = () => el("a.back", { href: "#/" }, "All requests");

function head(e, edit) {
  const { tone } = outcome(e);
  const status = e.status ? `${e.status} ${e.statusText}` : "No answer yet";
  const kind = { events: ", an event stream", websocket: ", a WebSocket" }[e.kind] ?? "";
  const facts = [
    e.open ? `Open since ${clock(e.started)}` : `Took ${duration(e.times.ended)} at ${clock(e.started)}`,
    e.replayOf ? (e.edited ? "sent from here, edited" : "sent from here") : e.client && `from ${e.client}`,
  ].filter(Boolean);
  const sendAgain = async (event) => {
    event.target.disabled = true;
    try {
      const { id } = await call(`/api/exchanges/${e.id}/replay`, { method: "POST" });
      location.hash = `#/${id}`;
    } catch (problem) {
      toast(problem.message);
      event.target.disabled = false;
    }
  };
  return el("div.head", {},
    el("div", {},
      el("h2", {}, el("span", {}, e.method), e.path),
      el("p.outcome", {}, el(`span.status.${tone}`, {}, status), kind),
      el("p.facts", {}, facts.join(", ")),
    ),
    el("div.actions", {},
      e.kind !== "websocket" && el("button.main", { type: "button", onclick: sendAgain }, "Send again"),
      e.kind !== "websocket" && el("button", { type: "button", onclick: () => edit(e) }, "Edit and send"),
      el("button", { type: "button", onclick: () => copy(e.curl, "curl command") }, "Copy as curl"),
      el("button", { type: "button", onclick: () => copy(e.goTest, "Go test") }, "Copy as Go test"),
    ),
  );
}

// Where the time went.
function phases(e) {
  const t = e.times;
  if (e.open || !e.status || e.failed || e.kind === "websocket") return undefined;
  const sent = Math.min(Math.max(t.sent, t.connected), t.answered);
  const parts = [
    ["Connect", t.connected],
    ["Send", sent - t.connected],
    ["App works", t.answered - sent, "app"],
    ["Receive", Math.max(0, t.ended - t.answered)],
  ];
  const track = el("div.track", { "aria-hidden": "true" });
  for (const [, ms, kind] of parts) {
    const part = el(kind ? "i.app" : "i");
    part.style.flex = `${Math.max(ms, t.ended / 500)} 0 0`;
    track.append(part);
  }
  return el("section.phases", { "aria-label": "Where the time went" }, track,
    el("dl", {}, parts.map(([name, ms, kind]) =>
      el(kind ? "div.app" : "div", {}, el("dt", {}, name), el("dd", {}, duration(ms))))),
  );
}

function again(e) {
  if (!e.replays?.length) return undefined;
  return el("section.again", {}, el("h3", {}, "Sent again"),
    el("ul", {}, e.replays.map((r) => {
      const { text, tone } = outcome(r);
      return el("li", {}, el("a", { href: `#/${r.id}` }, `at ${clock(r.started)}`), " ", el(`span.status.${tone}`, {}, text));
    })));
}

function compare({ before, after, lines }) {
  const changed = lines?.some((line) => line.op !== "same");
  const sign = { same: "  ", removed: "- ", added: "+ " };
  return el("section.compare", {},
    el("h3", {}, "Compared with the first time"),
    el("p", {},
      "Status ", el("b", {}, before.status === after.status ? `${after.status} again` : `${before.status}, now ${after.status}`),
      ". Took ", el("b", {}, duration(before.took)), ", now ", el("b", {}, duration(after.took)), ". ",
      el("a", { href: `#/${before.id}` }, "Show the first one"),
    ),
    !lines ? undefined : changed
      ? el("pre.diff.wrap", {}, lines.map((line) => el(`span.${line.op}`, {}, sign[line.op] + line.text)))
      : el("p.empty", {}, "The body of the answer is the same."),
  );
}

function side(title, name, e, message) {
  const { body, header } = message;
  const facts = [body.type, body.size ? size(body.size) : "", body.encoding].filter(Boolean).join(", ");
  return el("section", {},
    el("header", {}, el("h3", {}, title), el("p", {}, facts)),
    bodyView(name, e, body),
    el("details.headers", { open: true, "data-name": name },
      el("summary", {}, `${header.length} ${header.length === 1 ? "header" : "headers"}`),
      el("dl", {}, header.flatMap(([key, value]) => [el("dt", {}, key), headerValue(key, value)])),
    ),
  );
}

function headerValue(key, value) {
  if (!secret.test(key)) return el("dd", {}, value);
  const dd = el("dd");
  dd.append(el("button", { type: "button", "aria-label": `Show the value of ${key}`, onclick: () => dd.replaceChildren(value) }, "Show value"));
  return dd;
}

function bodyView(name, e, body) {
  const url = `/api/exchanges/${e.id}/${name}/body`;
  const download = (text) => el("a", { href: url, download: "" }, text);
  if (e.kind === "websocket") return el("p.empty", {}, `${size(body.size)} so far. The messages of a WebSocket are counted but not kept.`);
  if (!body.size) return el("p.empty", {}, name === "answer" && e.open ? "Nothing yet." : "No body.");
  if (body.form === "picture") return el("img.picture", { src: url, alt: `The picture in the ${name}` });
  if (body.form === "binary") {
    const why = body.unknown ? `This body is compressed with ${body.encoding}, which can't be shown here. ` : "This body is not text. ";
    return el("p.empty", {}, why, download("Download it"));
  }
  const pre = el("pre.wrap", { tabindex: "0" });
  if (body.form === "json") paint(pre, body.text);
  else pre.textContent = body.text;
  const notes = [];
  if (body.recorded < body.size) notes.push(el("p.facts", {}, `Only the first ${size(body.recorded)} were recorded.`));
  if (body.cut) notes.push(el("p.facts", {}, "This is only the beginning. ", download("Download the rest")));
  return el("div", {}, pre, notes);
}

// paint colors JSON. The text is valid, so a simple pattern finds the tokens.
function paint(pre, text) {
  let end = 0;
  for (const match of text.matchAll(/("(?:[^"\\]|\\.)*")(\s*:)?|-?\d[\d.eE+-]*|\b(?:true|false|null)\b/g)) {
    pre.append(text.slice(end, match.index));
    const kind = match[1] ? (match[2] ? "key" : "string") : "number";
    const token = match[2] ? match[1] : match[0];
    pre.append(el(`span.${kind}`, {}, token));
    end = match.index + token.length;
  }
  pre.append(text.slice(end));
}
