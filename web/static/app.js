"use strict";
const $ = (s, el = document) => el.querySelector(s);
const $$ = (s, el = document) => [...el.querySelectorAll(s)];
const csrf = $("meta[name=csrf]")?.content || "";

function h(tag, props = {}, ...kids) {
  const el = document.createElement(tag);
  for (const [k, v] of Object.entries(props)) {
    if (v == null || v === false) continue;
    if (k === "class") el.className = v;
    else if (k.startsWith("on")) el.addEventListener(k.slice(2), v);
    else if (k === "style") el.style.cssText = v;
    else if (k in el && typeof v !== "string") el[k] = v;
    else el.setAttribute(k, v);
  }
  el.append(...kids.flat().filter((k) => k != null && k !== false));
  return el;
}

function toast(msg) {
  $(".toast")?.remove();
  const t = h("div", { class: "toast", role: "status" }, msg);
  document.body.append(t);
  setTimeout(() => t.remove(), Math.max(3000, msg.length * 60));
}

async function api(url, body) {
  const o = { headers: { Accept: "application/json" } };
  if (body !== undefined) {
    o.method = "POST";
    o.headers["X-CSRF-Token"] = csrf;
    if (body instanceof URLSearchParams) o.body = body;
    else { o.headers["Content-Type"] = "application/json"; o.body = JSON.stringify(body); }
  }
  const r = await fetch(url, o);
  const d = await r.json().catch(() => ({}));
  if (!r.ok) throw new Error(d.error || "The server didn't answer properly. Try again.");
  return d;
}

function upload(url, file, onprogress) {
  return new Promise((ok, bad) => {
    const x = new XMLHttpRequest(), f = new FormData();
    f.append("file", file);
    x.open("POST", url);
    x.setRequestHeader("X-CSRF-Token", csrf);
    x.setRequestHeader("Accept", "application/json");
    x.upload.onprogress = (e) => e.lengthComputable && onprogress?.(e.loaded / e.total);
    x.onload = () => {
      let d = {};
      try { d = JSON.parse(x.responseText); } catch { }
      x.status < 300 ? ok(d) : bad(new Error(d.error || "Upload failed (HTTP " + x.status + "). The file may be larger than your server or proxy allows."));
    };
    x.onerror = () => bad(new Error("Upload failed. Check your connection."));
    x.send(f);
  });
}

const FILES = "image/jpeg,image/png,image/gif,image/webp,video/mp4,video/quicktime,video/webm";
const thumbOf = (m, cls = "img") => m.thumb || m.type.startsWith("image/") ? h("img", { class: cls, src: m.thumb || m.url, alt: m.alt || m.name, loading: "lazy" }) : h("span", { class: cls }, "Video");

function pickMedia(base, { many = true, images = false } = {}) {
  return new Promise((done) => {
    let page = 1;
    const chosen = new Map(), grid = h("div", { class: "lib" }), more = h("button", { class: "btn", type: "button", onclick: () => load() }, "Load more");
    const use = h("button", { class: "btn primary", type: "button", disabled: true, onclick: () => finish([...chosen.values()]) }, "Use selected");
    const input = h("input", { type: "file", accept: images ? "image/*" : FILES, multiple: many, class: "sr" });
    const drop = h("label", { class: "drop" }, input, "Drop files here or click to upload");
    const d = h("dialog", {}, h("header", {}, h("h2", {}, "Media library"), h("span", { class: "right row" }, use, h("button", { class: "btn plain", type: "button", onclick: () => finish([]) }, "Close"))),
      h("div", { class: "body" }, drop, grid, h("div", { class: "pager" }, more)));
    const finish = (v) => { d.close(); d.remove(); done(v); };
    d.addEventListener("cancel", () => { d.remove(); done([]); });
    const item = (m) => h("button", {
      class: "item", type: "button", onclick: (e) => {
        if (!many) return finish([m]);
        const on = !chosen.has(m.id);
        on ? chosen.set(m.id, m) : chosen.delete(m.id);
        e.currentTarget.classList.toggle("on", on);
        use.disabled = !chosen.size;
      }
    }, thumbOf(m), h("div", { class: "info ellipsis" }, m.name));
    async function load() {
      try {
        const { media } = await api(`${base}/media.json?page=${page++}`);
        grid.append(...media.filter((m) => !images || m.type.startsWith("image/")).map(item));
        more.hidden = media.length < 30;
      } catch (e) { toast(e.message); }
    }
    async function send(files) {
      const got = [];
      for (const f of files) {
        drop.lastChild.textContent = "Uploading " + f.name;
        try { got.push(await upload(base + "/media", f, (p) => (drop.lastChild.textContent = `Uploading ${f.name} ${Math.round(p * 100)}%`))); } catch (e) { toast(e.message); }
      }
      drop.lastChild.textContent = "Drop files here or click to upload";
      if (got.length) finish([...chosen.values(), ...got]);
    }
    input.onchange = () => send(input.files);
    dropTarget(drop, send);
    document.body.append(d);
    d.showModal();
    load();
  });
}

function dropTarget(el, fn) {
  el.addEventListener("dragover", (e) => { if (e.dataTransfer.types.includes("Files")) { e.preventDefault(); el.classList.add("drag"); } });
  el.addEventListener("dragleave", () => el.classList.remove("drag"));
  el.addEventListener("drop", (e) => { if (e.dataTransfer.files.length) { e.preventDefault(); el.classList.remove("drag"); fn(e.dataTransfer.files); } });
}

document.addEventListener("click", (e) => $$("details.menu[open]").forEach((d) => d.contains(e.target) || d.removeAttribute("open")));
document.addEventListener("keydown", (e) => {
  if (e.key === "Escape") $$("details.menu[open]").forEach((d) => { d.removeAttribute("open"); $("summary", d).focus(); });
  if (e.target.closest("input, textarea, select, dialog") || e.metaKey || e.ctrlKey || e.altKey) return;
  const to = { c: "compose", g: "calendar" }[e.key] && $(`[data-key="${e.key}"]`);
  if (to) location.href = to.href;
});
document.addEventListener("submit", (e) => { const m = e.target.dataset.confirm; if (m && !confirm(m)) e.preventDefault(); }, true);
document.addEventListener("error", (e) => { if (e.target.matches?.(".av > img")) e.target.remove(); }, true);
$$(".av > img").forEach((i) => i.complete && !i.naturalWidth && i.remove());
$$("[data-theme-toggle]").forEach((b) => b.addEventListener("click", () => {
  localStorage.setItem("roost-theme", { auto: "light", light: "dark", dark: "auto" }[applyTheme()]);
  toast("Theme: " + applyTheme());
}));
$$("[data-copy]").forEach((b) => b.addEventListener("click", async () => {
  try { await navigator.clipboard.writeText(b.dataset.copy); toast("Copied"); } catch { toast("Your browser blocked copying"); }
}));
$$("[data-auto]").forEach((s) => s.addEventListener("change", () => s.form.requestSubmit()));
$$("input[name=timezone][data-guess]").forEach((i) => { i.value = Intl.DateTimeFormat().resolvedOptions().timeZone || "UTC"; });

const tip = h("div", { id: "tip", hidden: true });
document.body.append(tip);
$$("[data-tip]").forEach((el) => {
  const show = (x, y) => { tip.textContent = el.dataset.tip; tip.hidden = false; tip.style.left = Math.min(x + 12, innerWidth - tip.offsetWidth - 8) + "px"; tip.style.top = y - 34 + "px"; };
  el.addEventListener("pointermove", (e) => show(e.clientX, e.clientY));
  el.addEventListener("pointerleave", () => (tip.hidden = true));
});

const lib = $("#upload");
if (lib) {
  const label = $("span", lib), send = async (files) => {
    let ok = 0;
    for (const f of files) {
      try { await upload(lib.dataset.url, f, (p) => (label.textContent = `Uploading ${f.name} ${Math.round(p * 100)}%`)); ok++; } catch (e) { toast(f.name + ": " + e.message); }
    }
    label.textContent = "Drop files here or click to upload";
    if (ok) setTimeout(() => location.reload(), ok < files.length ? 3000 : 0);
  };
  $("input", lib).onchange = (e) => send(e.target.files);
  dropTarget(lib, send);
}

/* calendar */
const cal = $(".cal[data-base]");
if (cal) {
  let ev = null;
  cal.addEventListener("dragstart", (e) => { ev = e.target.closest(".ev"); if (ev) { e.dataTransfer.effectAllowed = "move"; e.dataTransfer.setData("text/plain", ev.dataset.id); ev.classList.add("dragging"); } });
  cal.addEventListener("dragend", () => { ev?.classList.remove("dragging"); ev = null; $$(".drop", cal).forEach((c) => c.classList.remove("drop")); });
  $$(".cell", cal).forEach((c) => {
    c.addEventListener("dragover", (e) => { if (ev) { e.preventDefault(); c.classList.add("drop"); } });
    c.addEventListener("dragleave", (e) => { if (!c.contains(e.relatedTarget)) c.classList.remove("drop"); });
    c.addEventListener("drop", async (e) => {
      if (!ev) return;
      e.preventDefault();
      const [hh, mm] = ev.dataset.time.split(":");
      const at = `${c.dataset.date}T${c.dataset.hour || hh}:${mm}`;
      try { const r = await api(`${cal.dataset.base}/posts/${ev.dataset.id}/move`, new URLSearchParams({ at })); toast(r.message); setTimeout(() => location.reload(), 500); } catch (err) { toast(err.message); }
    });
  });
  if (cal.classList.contains("week")) { const c = $('[data-hour="08"]', cal); if (c) cal.scrollTop = c.offsetTop - 40; }
}

const brand = $("#brand");
if (brand) {
  const base = brand.dataset.base;
  $$("[data-pick]").forEach((b) => b.addEventListener("click", async () => {
    const [m] = await pickMedia(base, { many: false, images: true });
    if (!m) return;
    brand.elements[b.dataset.pick].value = m.id;
    $("#pv-" + b.dataset.pick).style.backgroundImage = `url("${m.thumb || m.url}")`;
  }));
  $$("[data-unpick]").forEach((b) => b.addEventListener("click", () => { brand.elements[b.dataset.unpick].value = ""; $("#pv-" + b.dataset.unpick).style.backgroundImage = ""; }));
  const live = () => { $("#pv-name").textContent = brand.elements.name.value || "Your name"; $("#pv-bio").textContent = brand.elements.bio.value || "Your bio"; $("#pv-site").textContent = brand.elements.website.value; $("#bio-count").textContent = [...brand.elements.bio.value].length; };
  brand.addEventListener("input", () => { live(); const a = $("#apply"); if (a) { a.disabled = true; a.textContent = "Save the brand first"; } });
  live();
  $("#apply")?.addEventListener("click", async (e) => {
    const rows = $$("[data-sync]").filter((r) => $("input", r).checked), parts = $$("[name=part]:checked").map((p) => p.value).join(",");
    if (!rows.length || !parts) return toast("Pick some channels and what to update");
    if (!confirm(`This replaces the public profile on ${rows.length} channel${rows.length > 1 ? "s" : ""}. The old details aren't kept. Continue?`)) return;
    e.target.disabled = true;
    for (const r of rows) {
      const out = $(".result", r);
      out.className = "result loz blue"; out.textContent = "Updating";
      try { await api(`${base}/brand/${r.dataset.sync}/sync`, new URLSearchParams({ parts })); out.className = "result loz ok"; out.textContent = "Updated"; $(".why", r).textContent = ""; }
      catch (err) { out.className = "result loz failed"; out.textContent = "Failed"; $(".why", r).textContent = err.message; }
    }
    e.target.disabled = false;
  });
}
