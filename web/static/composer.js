"use strict";
(() => {
  const root = $("#composer");
  if (!root) return;
  const S = JSON.parse(root.dataset.state), P = S.platforms, text = $("#text"), strip = $("#strip");
  const byId = new Map(S.channels.map((c) => [c.id, c]));
  const picked = new Map((S.post.targets || []).map((t) => [t.channel, { text: t.text || "", options: t.options || {} }]));
  let media = S.post.media || [], busy = 0, dirty = false;
  if (!S.post.id) picked.forEach((t, id) => { if (byId.get(id)?.platform === "tiktok") t.options = {}; });
  text.value = S.post.text;

  const creators = new Map(), panels = new Map();
  const DISCLOSE = "You need to indicate if your content promotes yourself, a third party, or both.", PRIVATE = "Branded content visibility cannot be set to private.";
  const undisclosed = (t) => !!t.options.disclose && !t.options.own_brand && !t.options.paid;
  let blocked = "", saving = false;

  const count = (p, s) => {
    if (p !== "x") return [...s].length;
    let n = 0;
    s = s.replace(/https?:\/\/[^\s<>"]+[^\s<>".,;:!?)\]'}]/g, () => { n += 23; return ""; });
    for (const ch of s) { const r = ch.codePointAt(0); n += r <= 4351 || (r >= 8192 && r <= 8205) || (r >= 8208 && r <= 8223) || (r >= 8242 && r <= 8247) ? 1 : 2; }
    return n;
  };
  const parts = (i, s) => { const a = s.split(/^[ \t]*---[ \t]*$/m).map((x) => x.trim()).filter(Boolean); return !a.length ? [""] : i.threads ? a : [a.join("\n\n")]; };
  const problems = (c) => {
    const i = P[c.platform], t = picked.get(c.id), max = c.max || i.max_chars, ps = parts(i, t.text || text.value), out = [];
    ps.forEach((s, n) => { const over = count(i.id, s) - max; if (over > 0) out.push(`${ps.length > 1 ? "Part " + (n + 1) : "The text"} is ${over} over the limit of ${max}`); });
    const v = media.filter((m) => m.type.startsWith("video/")).length, im = media.length - v;
    if (i.need_video && !v) out.push("A video is required");
    else if (i.need_media && !media.length) out.push("An image or video is required");
    if (im > i.max_images) out.push(i.max_images ? `At most ${i.max_images} images` : "Images are not supported");
    if (v > i.max_videos) out.push(i.max_videos ? `At most ${i.max_videos} video${i.max_videos > 1 ? "s" : ""}` : "Videos are not supported");
    if (v && im && !i.mixed) out.push("Images and video can't be mixed");
    if (v && im && i.mixed && media.length > i.max_images) out.push(`At most ${i.max_images} attachments`);
    (i.options || []).forEach((o) => { if (o.required && !t.options[o.name]) out.push(o.label + " is required"); });
    if (i.id === "tiktok") {
      const info = creators.get(c.id)?.info, long = info?.max_seconds && media.some((m) => m.type.startsWith("video/") && m.duration > info.max_seconds);
      if (long) out.push(`The video is longer than the ${info.max_seconds} seconds this account can post`);
      if (undisclosed(t)) out.push(DISCLOSE);
    }
    return out;
  };

  const pi = (id) => { const e = $(`#icons [data-p="${id}"]`); return e ? e.cloneNode(true) : ""; };
  const avatar = (c, sm) => h("span", { class: "av" + (sm ? " sm" : "") }, h("span", { class: "in", style: `--h:${[...c.name].reduce((a, x) => (a * 31 + x.codePointAt(0)) % 360, 7)}` }, (c.name.replace(/^@/, "")[0] || "?").toUpperCase()), c.avatar && h("img", { src: c.avatar, alt: "", referrerpolicy: "no-referrer" }), pi(c.platform));
  const label = (c) => (c.handle && S.channels.some((o) => o !== c && o.platform === c.platform && o.name === c.name) ? c.handle : c.name);
  const rich = (s) => s.split(/(https?:\/\/\S+|(?<=^|\s)[#@][^\s#@.,;:!?]+)/g).map((x, i) => (i % 2 ? h("a", {}, x) : x));

  function drawChips() {
    $("#chips").replaceChildren(...S.channels.map((c) => h("button", {
      type: "button", class: "chip", "aria-pressed": String(picked.has(c.id)), disabled: !c.enabled && !picked.has(c.id), title: c.enabled ? P[c.platform].name : "This channel is paused", onclick: () => {
        picked.has(c.id) ? picked.delete(c.id) : picked.set(c.id, { text: "", options: {} });
        changed(); drawChips(); drawCustom();
      }
    }, avatar(c, true), h("span", { class: "ellipsis" }, label(c)))));
  }

  function field(c, o) {
    const t = picked.get(c.id), id = `o-${c.id}-${o.name}`, set = (v) => { v ? (t.options[o.name] = v) : delete t.options[o.name]; changed(); };
    if (o.type === "bool") return h("label", { class: "check" }, h("input", { type: "checkbox", checked: !!t.options[o.name], onchange: (e) => set(e.target.checked ? "1" : "") }), o.label);
    let input;
    if (o.type === "select" || o.type === "choice") {
      const fill = (list) => input.replaceChildren(...list.map(([v, l]) => h("option", { value: v, selected: v === (t.options[o.name] || "") }, l)));
      input = h("select", { id, onchange: (e) => set(e.target.value) });
      if (o.type === "select") fill(o.choices);
      else {
        fill([[t.options[o.name] || "", "Loading…"]]);
        api(`${S.base}/channels/${c.id}/choices/${o.name}`).then((r) => fill([["", o.required ? "Choose…" : "Default"], ...(r.choices || [])])).catch((e) => fill([[t.options[o.name] || "", e.message]]));
      }
    } else input = h("input", { type: "text", id, value: t.options[o.name] || "", oninput: (e) => set(e.target.value.trim()) });
    return h("div", { class: "field" }, h("label", { for: id }, o.label + (o.required ? " (required)" : "")), input, o.help && h("p", { class: "help" }, o.help));
  }

  function loadCreator(c) {
    const s = { info: null, error: "" };
    creators.set(c.id, s);
    api(`${S.base}/channels/${c.id}/creator`).then((r) => (s.info = r), (e) => (s.error = e.message)).then(() => { panels.get(c.id)?.(); changed(true); });
  }

  function tiktokPanel(c) {
    const o = picked.get(c.id).options, id = `tt-${c.id}`;
    const set = (k, v) => { v ? (o[k] = v) : delete o[k]; update(); changed(); };
    const box = (k, name) => { const input = h("input", { type: "checkbox", onchange: (e) => set(k, e.target.checked ? "1" : "") }); return { k, input, el: h("label", { class: "check" }, input, name) }; };
    const who = h("div", {}), privacy = h("select", { id, onchange: (e) => set("privacy", e.target.value) }), privacyNote = h("p", { class: "help" });
    const comments = box("comments", "Allow comments"), duet = box("duet", "Allow duets"), stitch = box("stitch", "Allow stitches");
    const disclose = box("disclose", "Disclose promotional content"), own = box("own_brand", "Your brand"), paid = box("paid", "Branded content");
    const label = h("p", { class: "help" }), brands = h("div", { style: "margin-left:24px" }, own.el, h("p", { class: "help" }, "You are promoting yourself or your own business."), paid.el, h("p", { class: "help" }, "You are promoting another brand or a third party."), label);

    function update() {
      const s = creators.get(c.id), info = s.info, video = media.some((m) => m.type.startsWith("video/")), photo = media.length > 0 && !video;
      if (o.own_brand || o.paid) o.disclose = "1";
      if (info) {
        if (o.privacy && !info.privacy?.some(([v]) => v === o.privacy)) delete o.privacy;
        if (info.no_comments) delete o.comments;
        if (info.no_duet) delete o.duet;
        if (info.no_stitch) delete o.stitch;
      }
      if (photo) { delete o.duet; delete o.stitch; }
      who.replaceChildren(s.error ? h("div", { class: "flash error" }, h("span", {}, s.error + " "), h("button", { type: "button", class: "btn sm", onclick: () => { loadCreator(c); update(); changed(true); } }, "Try again"))
        : h("p", { style: "margin:0 0 12px" }, info ? ["Posting to ", h("b", {}, info.name || c.name), info.handle && ` (@${info.handle})`].filter(Boolean) : "Checking the TikTok account…"));
      privacy.replaceChildren(h("option", { value: "", disabled: true, selected: !o.privacy }, info ? "Choose…" : s.error ? "Not available" : "Loading…"),
        ...(info?.privacy || []).map(([v, l]) => h("option", { value: v, selected: v === o.privacy, disabled: v === "SELF_ONLY" && !!o.paid, title: v === "SELF_ONLY" && o.paid ? PRIVATE : null }, l)));
      privacy.disabled = !info;
      privacyNote.textContent = o.paid ? PRIVATE : "";
      for (const [b, off] of [[comments, info?.no_comments], [duet, info?.no_duet], [stitch, info?.no_stitch], [disclose], [own], [paid, o.privacy === "SELF_ONLY" && !o.paid]]) {
        b.input.checked = !!o[b.k];
        b.input.disabled = !!off || (!info && [comments, duet, stitch].includes(b));
        b.el.style.opacity = b.input.disabled ? ".5" : "";
        b.el.title = !off ? "" : b === paid ? PRIVATE : "Turned off in this account's TikTok settings";
      }
      duet.el.hidden = stitch.el.hidden = photo;
      duet.el.style.display = stitch.el.style.display = photo ? "none" : "";
      brands.hidden = !o.disclose;
      label.textContent = o.paid || o.own_brand ? `Your photo/video will be labeled as '${o.paid ? "Paid partnership" : "Promotional content"}'.` : DISCLOSE;
      if (o.privacy === "SELF_ONLY" && !o.paid) label.textContent += " " + PRIVATE;
    }
    disclose.input.addEventListener("change", (e) => { if (!e.target.checked) { delete o.own_brand; delete o.paid; delete o.disclose; update(); changed(); } });
    if (!creators.has(c.id)) loadCreator(c);
    panels.set(c.id, update);
    update();
    return h("div", {}, who, h("div", { class: "field" }, h("label", { for: id }, "Who can view (required)"), privacy, privacyNote),
      h("div", { class: "field" }, comments.el, duet.el, stitch.el),
      h("div", {}, disclose.el, h("p", { class: "help", style: "margin-left:24px" }, "Turn on if this promotes yourself, a brand, a product or a service."), brands));
  }

  function drawConsent() {
    const list = [...picked].filter(([id]) => byId.get(id)?.platform === "tiktok"), box = $("#consent"), btn = $("#save");
    const link = (href, name) => h("a", { href: "https://www.tiktok.com/legal/page/global/" + href + "/en", target: "_blank", rel: "noopener" }, name);
    box.hidden = !list.length;
    if (list.length) box.replaceChildren(h("div", {}, "By posting, you agree to TikTok's ", ...(list.some(([, t]) => t.options.paid) ? [link("bc-policy", "Branded Content Policy"), " and "] : []), link("music-usage-confirmation", "Music Usage Confirmation"), "."),
      h("p", { class: "help" }, "After publishing, it may take a few minutes for the content to process and be visible on your TikTok profile."));
    const why = list.some(([, t]) => undisclosed(t)) ? DISCLOSE : list.map(([id]) => creators.get(id)?.error).find(Boolean) || "";
    blocked = why;
    btn.disabled = saving || !!why;
    btn.title = why;
  }

  const open = new Set();
  function drawCustom() {
    panels.clear();
    const list = [...picked.keys()].map((id) => byId.get(id)).filter(Boolean);
    $("#custom-wrap").hidden = !list.length;
    $("#custom").replaceChildren(...list.map((c) => {
      const t = picked.get(c.id), i = P[c.platform], need = (i.options || []).some((o) => o.required && !t.options[o.name]);
      const d = h("details", { class: "custom", ontoggle: (e) => (e.target.open ? open.add(c.id) : open.delete(c.id)) },
        h("summary", {}, avatar(c, true), h("b", {}, label(c)), h("span", { class: "muted small" }, i.name), h("span", { class: "right small" + (need ? "" : " muted"), "data-state": c.id }, t.text ? "Own text" : "Same text")),
        h("div", { class: "body" },
          h("div", { class: "field" }, h("label", { for: "t-" + c.id }, "Text for this channel"), h("textarea", { id: "t-" + c.id, placeholder: "Leave empty to use the main text", oninput: (e) => { t.text = e.target.value; $(`[data-state="${c.id}"]`).textContent = t.text ? "Own text" : "Same text"; changed(); } }, t.text)),
          c.platform === "tiktok" ? tiktokPanel(c) : (i.options || []).length > 0 && h("div", { class: "opts" }, i.options.map((o) => field(c, o)))));
      d.open = open.has(c.id) || need;
      return d;
    }));
  }

  function drawStrip() {
    strip.replaceChildren(...media.map((m, n) => h("div", {
      class: "att", draggable: true, "data-n": n,
      ondragstart: (e) => e.dataTransfer.setData("x-roost", n), ondragover: (e) => e.dataTransfer.types.includes("x-roost") && e.preventDefault(),
      ondrop: (e) => { const from = e.dataTransfer.getData("x-roost"); if (from === "") return; e.preventDefault(); media.splice(n, 0, media.splice(+from, 1)[0]); drawStrip(); changed(); }
    },
      thumbOf(m), h("button", { type: "button", class: "x", "aria-label": "Remove " + m.name, onclick: () => { media.splice(n, 1); drawStrip(); changed(); } }, "×"),
      h("button", {
        type: "button", class: "alt" + (m.alt ? " set" : ""), title: m.alt || "Describe this for people who can't see it", onclick: async () => {
          const v = prompt("Describe this for people who can't see it", m.alt);
          if (v == null) return;
          try { await api(`${S.base}/media/${m.id}`, new URLSearchParams({ alt: v })); m.alt = v.trim(); drawStrip(); } catch (e) { toast(e.message); }
        }
      }, m.alt ? "Alt text ✓" : "Add alt text"))));
  }

  async function add(files) {
    for (const f of [...files]) {
      const bar = h("progress", { max: 1, value: 0 }), box = h("div", { class: "att" }, h("span", { class: "img small" }, "Uploading"), bar);
      strip.append(box);
      busy++;
      try { media.push(await upload(S.base + "/media", f, (p) => { bar.value = p; if (p === 1) box.firstChild.textContent = "Processing"; })); } catch (e) { toast(f.name + ": " + e.message); }
      busy--;
      box.remove();
      if (!busy) drawStrip();
      changed();
    }
  }

  function draw() {
    const list = [...picked.keys()].map((id) => byId.get(id)).filter(Boolean);
    const lim = list.filter((c) => !picked.get(c.id).text).map((c) => { const i = P[c.platform], max = c.max || i.max_chars; return [Math.min(...parts(i, text.value).map((s) => max - count(i.id, s))), i.name]; }).sort((a, b) => a[0] - b[0])[0];
    const n = $("#count");
    n.textContent = lim ? `${lim[0]} left on ${lim[1]}` : `${[...text.value].length} characters`;
    n.classList.toggle("over", !!lim && lim[0] < 0);
    $("#previews").replaceChildren(...(list.length ? list.map((c) => {
      const i = P[c.platform], ps = parts(i, picked.get(c.id).text || text.value), bad = problems(c), shots = media.slice(0, 4);
      return h("div", { class: "pv" }, h("div", { class: "head" }, avatar(c), h("div", { class: "grow" }, h("div", { class: "ellipsis" }, h("b", {}, c.name)), h("div", { class: "muted small ellipsis" }, c.handle || i.name))),
        h("div", { class: "txt" }, ps[0] ? rich(ps[0]) : h("span", { class: "muted" }, "Nothing written yet")),
        shots.length > 0 && h("div", { class: "shots" + (shots.length === 1 ? " one" : "") }, shots.map((m) => thumbOf(m, ""))),
        ps.slice(1).map((s) => h("div", { class: "txt more" }, rich(s))),
        bad.length > 0 && h("ul", { class: "problems" }, bad.map((b) => h("li", {}, b))));
    }) : [h("div", { class: "empty card" }, h("p", {}, S.channels.length ? "Pick a channel to see how the post will look." : "Connect a channel to publish. You can still save drafts."))]));
  }

  function repeats(kind, from) {
    if (!kind || kind === "monthly") return 1;
    let n = 0;
    for (const d = new Date(from), m = d.getUTCMonth(); d.getUTCMonth() === m; d.setUTCDate(d.getUTCDate() + (kind === "weekly" ? 7 : 1))) if (kind !== "weekdays" || d.getUTCDay() % 6) n++;
    return Math.max(n, 1);
  }
  function drawLimit() {
    const box = $("#xlimit"), x = S.x, on = x ? x.channels.filter((id) => picked.has(id)) : [];
    box.hidden = true;
    if (!on.length) return;
    const m = mode(), when = m === "schedule" && at.value ? at.value.slice(0, 7) : m === "queue" ? x.next : x.now;
    const day = m === "schedule" && at.value ? at.value.slice(0, 10) : when === x.now ? S.today : when + "-01";
    const each = on.reduce((n, id) => n + parts(P.x, picked.get(id).text || text.value).length, 0);
    const add = each * repeats(rep.value, day + "T00:00Z"), taken = x.taken[when] || 0;
    if (taken + add <= x.limit) return;
    const name = new Date(when + "-01T00:00Z").toLocaleDateString("en-GB", { month: "long", timeZone: "UTC" });
    const own = S.admin ? h("a", { href: S.base + "/connect/x" }, "use your own X app") : "ask an admin to use your own X app";
    box.replaceChildren(h("span", {}, `This goes over your X limit for ${name}. Your plan includes ${x.limit}, ${taken} ${taken === 1 ? "is" : "are"} already sent or planned, and this adds ${add}. X posts past the limit will fail. To avoid that, `,
      !S.pro && S.admin && h("a", { href: S.base + "/billing" }, "upgrade to Pro"), !S.pro && S.admin && " or ", own, "."));
    box.hidden = false;
  }

  let timer;
  const changed = (quiet) => { if (quiet !== true) dirty = true; drawConsent(); clearTimeout(timer); timer = setTimeout(() => { panels.forEach((f) => f()); draw(); drawLimit(); }, 60); };

  /* schedule box */
  const at = $("#at"), rep = $("#repeat");
  at.value = S.post.at || "";
  rep.value = S.post.repeat || "";
  const modes = $$("[name=action]"), mode = () => modes.find((m) => m.checked).value;
  const sync = () => { const m = mode(); $("#at-field").hidden = m !== "schedule"; $("#repeat-field").hidden = m === "draft"; $("#save").textContent = { now: "Publish now", schedule: "Schedule", queue: "Add to queue", draft: "Save draft" }[m]; drawLimit(); };
  modes.forEach((m) => m.addEventListener("change", sync));
  if (S.post.at) modes.find((m) => m.value === "schedule").checked = true;
  at.addEventListener("input", drawLimit);
  rep.addEventListener("change", drawLimit);
  sync();
  async function save(action) {
    if (busy) return toast("Wait for the uploads to finish");
    if (blocked && action !== "draft") return toast(blocked);
    const btns = $$("#save, #save-draft");
    saving = true;
    btns.forEach((b) => (b.disabled = true));
    $("#error").hidden = true;
    try {
      const r = await api(S.base + "/posts" + (S.post.id ? "/" + S.post.id : ""), {
        text: text.value, media: media.map((m) => m.id), action, at: action === "schedule" || action === "draft" ? at.value : "", repeat: action === "draft" ? "" : rep.value,
        targets: [...picked].map(([channel, t]) => ({ channel, text: t.text, options: t.options }))
      });
      dirty = false;
      location.href = r.url;
    } catch (e) {
      $("#error").textContent = e.message;
      $("#error").hidden = false;
      saving = false;
      btns.forEach((b) => (b.disabled = false));
      drawConsent();
    }
  }
  $("#save").onclick = () => save(mode());
  $("#save-draft").onclick = () => save("draft");

  text.addEventListener("input", changed);
  text.addEventListener("paste", (e) => { if (e.clipboardData.files.length) { e.preventDefault(); add(e.clipboardData.files); } });
  text.addEventListener("keydown", (e) => { if (e.key === "Enter" && (e.ctrlKey || e.metaKey)) save(mode()); });
  $("#file").onchange = (e) => { add(e.target.files); e.target.value = ""; };
  $("#library").onclick = async () => { const got = await pickMedia(S.base); media.push(...got.filter((m) => !media.some((x) => x.id === m.id))); drawStrip(); changed(); };
  $("#thread").onclick = () => { text.focus(); document.execCommand("insertText", false, "\n\n---\n\n"); };
  dropTarget($(".editor"), add);
  addEventListener("beforeunload", (e) => { if (dirty) e.preventDefault(); });
  drawChips(); drawCustom(); drawStrip(); draw(); drawConsent();
})();
