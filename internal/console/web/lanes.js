// The traffic of the last minute. Every request is a bar from its start to its
// end. Requests that overlap are in different lanes, so the height shows how
// many there were at once. Open requests grow at the right edge.

import { duration, outcome } from "./page.js";

const seconds = 60;
const laneCount = 8;

export class Lanes {
  #canvas;
  #tip;
  #bars = new Map(); // id -> { e, lane }
  #colors = {};
  #width = 0;
  #height = 0;
  #open;
  #selected = 0;

  constructor(canvas, tip, open) {
    this.#canvas = canvas;
    this.#tip = tip;
    this.#open = open;
    const readColors = () => {
      const style = getComputedStyle(document.documentElement);
      for (const name of ["ink", "line", "fine", "warn", "bad", "accent", "warn-ink", "bad-ink"]) {
        this.#colors[name] = style.getPropertyValue(`--${name}`).trim();
      }
    };
    readColors();
    matchMedia("(prefers-color-scheme: dark)").addEventListener("change", readColors);
    new ResizeObserver(() => this.#resize()).observe(canvas);

    canvas.addEventListener("pointermove", (event) => this.#point(event));
    canvas.addEventListener("pointerleave", () => (tip.hidden = true));
    canvas.addEventListener("click", (event) => {
      const bar = this.#at(event);
      if (bar) this.#open(bar.e.id);
    });

    const calm = matchMedia("(prefers-reduced-motion: reduce)");
    let last = 0;
    const tick = (time) => {
      if (!calm.matches || time - last > 1000) {
        last = time;
        this.#draw();
      }
      requestAnimationFrame(tick);
    };
    requestAnimationFrame(tick);
  }

  reset(exchanges) {
    this.#bars.clear();
    for (const e of exchanges) this.put(e);
  }

  put(e) {
    const known = this.#bars.get(e.id);
    if (known) {
      known.e = { ...e, seen: Date.now() };
    } else if (e.open || e.started + e.took > Date.now() - seconds * 1000) {
      this.#bars.set(e.id, { e: { ...e, seen: Date.now() }, lane: this.#freeLane(e.started) });
    }
  }

  forgetBefore(id) {
    for (const key of this.#bars.keys()) if (key < id) this.#bars.delete(key);
  }

  select(id) {
    this.#selected = id;
  }

  #perMs() {
    return this.#width / (seconds * 1000);
  }

  #end(e) {
    return e.open ? Date.now() : e.started + e.took;
  }

  // The lowest lane that is free at the time, with some room between the bars.
  // Failed requests also need room for the status behind the bar.
  #freeLane(start) {
    const busyUntil = new Array(laneCount).fill(0);
    for (const { e, lane } of this.#bars.values()) {
      const room = (outcome(e).tone === "fine" || e.open ? 7 : 32) / (this.#perMs() || 0.02);
      const end = e.open ? Infinity : this.#end(e) + room;
      busyUntil[lane] = Math.max(busyUntil[lane], end);
    }
    const free = busyUntil.findIndex((until) => until <= start);
    return free >= 0 ? free : busyUntil.indexOf(Math.min(...busyUntil));
  }

  #resize() {
    const box = this.#canvas.getBoundingClientRect();
    const ratio = devicePixelRatio || 1;
    this.#width = box.width;
    this.#height = box.height;
    this.#canvas.width = Math.round(box.width * ratio);
    this.#canvas.height = Math.round(box.height * ratio);
    this.#canvas.getContext("2d").setTransform(ratio, 0, 0, ratio, 0, 0);
    this.reset([...this.#bars.values()].map((bar) => bar.e));
    this.#draw();
  }

  #place({ e, lane }) {
    const left = Date.now() - seconds * 1000;
    const step = this.#height / laneCount;
    const x = (e.started - left) * this.#perMs();
    const width = Math.max(4, (this.#end(e) - e.started) * this.#perMs());
    return { x: Math.min(x, this.#width - 4), y: this.#height - (lane + 1) * step + step * 0.2, width, height: step * 0.6 };
  }

  #draw() {
    const g = this.#canvas.getContext("2d");
    const colors = this.#colors;
    g.clearRect(0, 0, this.#width, this.#height);

    g.fillStyle = colors.line;
    const now = Date.now();
    for (let mark = Math.floor(now / 10_000) * 10_000; mark > now - seconds * 1000; mark -= 10_000) {
      g.fillRect(Math.round(this.#width - (now - mark) * this.#perMs()), 0, 1, this.#height);
    }

    g.font = "600 11px Archivo, sans-serif";
    g.textBaseline = "middle";
    for (const [id, bar] of this.#bars) {
      const { x, y, width, height } = this.#place(bar);
      if (x + width < -40) {
        this.#bars.delete(id);
        continue;
      }
      const { tone, text } = outcome(bar.e);
      g.fillStyle = colors[tone === "open" ? "accent" : tone];
      g.beginPath();
      g.roundRect(x, y, width, height, Math.min(height / 2, 4));
      g.fill();
      if (id === this.#selected) {
        g.strokeStyle = colors.ink;
        g.lineWidth = 1.5;
        g.beginPath();
        g.roundRect(x - 2.5, y - 2.5, width + 5, height + 5, 5);
        g.stroke();
      }
      if (tone === "bad" || tone === "warn") {
        g.fillStyle = colors[`${tone}-ink`];
        if (x + width + 4 + g.measureText(text).width < this.#width) g.fillText(text, x + width + 4, y + height / 2 + 0.5);
      }
    }
  }

  // The bar under the pointer, or a near one: many are only a few pixels wide.
  #at(event) {
    const px = event.offsetX;
    const py = event.offsetY;
    let best;
    let nearest = 8;
    for (const bar of this.#bars.values()) {
      const { x, y, width, height } = this.#place(bar);
      const away = Math.max(x - px, px - x - width, 0) + Math.max(y - py, py - y - height, 0);
      if (away < nearest) {
        nearest = away;
        best = bar;
      }
    }
    return best;
  }

  #point(event) {
    const bar = this.#at(event);
    this.#canvas.style.cursor = bar ? "pointer" : "";
    this.#tip.hidden = !bar;
    if (!bar) return;
    const { e } = bar;
    const title = document.createElement("b");
    title.textContent = `${e.method} ${e.path}`;
    const took = duration(this.#end(e) - e.started);
    this.#tip.replaceChildren(title, e.open ? `Open for ${took}` : `${outcome(e).text}, took ${took}`);
    const area = this.#canvas.parentElement.getBoundingClientRect();
    const x = event.clientX - area.left + 14;
    const left = Math.min(x, area.width - this.#tip.offsetWidth - 12);
    this.#tip.style.transform = `translate(${Math.max(8, left)}px, ${event.clientY - area.top + 16}px)`;
  }
}
