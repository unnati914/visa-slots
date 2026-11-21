// Runs on your logged-in usvisascheduling.com scheduling page. On each check it picks
// each consulate in the dropdown in turn, like you would by hand, and records the
// dates the site's own calendar loads (captured by cgi-hook.js).
(() => {
  let lastCapture = null; // {dates, label, at}
  const listeners = new Set();

  window.addEventListener("message", (e) => {
    if (e.source !== window || !e.data?.__vsa) return;
    const cap = { dates: e.data.dates, label: selectedLabel(), at: Date.now() };
    lastCapture = cap;
    for (const fn of listeners) fn(cap);
  });

  // The consulate dropdown. Prefer known ids, otherwise the select whose options look
  // like city names (short text, no digits).
  function postSelect() {
    const known = document.querySelector("#post_select, select[name*='post' i], select[id*='post' i], select[id*='consul' i]");
    if (known) return known;
    return [...document.querySelectorAll("select")].find((s) => {
      const opts = [...s.options].filter((o) => o.value);
      return opts.length >= 1 && opts.length <= 20 && opts.every((o) => !/\d/.test(o.textContent) && o.textContent.trim().length < 40);
    });
  }
  function selectedLabel() {
    const s = postSelect();
    return s && s.selectedIndex >= 0 ? s.options[s.selectedIndex].textContent.trim() : "";
  }

  function waitForCapture(ms) {
    return new Promise((resolve) => {
      const fn = (cap) => {
        listeners.delete(fn);
        clearTimeout(t);
        resolve(cap);
      };
      const t = setTimeout(() => {
        listeners.delete(fn);
        resolve(null);
      }, ms);
      listeners.add(fn);
    });
  }

  function signedOut() {
    return /sign-?in|login|account\/log/i.test(location.pathname) || !!document.querySelector("input[type=password]");
  }

  async function check(fallbackCity) {
    if (signedOut()) return { system: "cgi", signedOut: true, error: "Signed out. Log in again and open the scheduling page." };
    const sel = postSelect();
    const posts = [];
    if (sel) {
      const opts = [...sel.options].filter((o) => o.value);
      for (let i = 0; i < opts.length; i++) {
        if (i > 0) await VSA.sleep(VSA.jitter(3000, 6000));
        const o = opts[i];
        const wait = waitForCapture(12000);
        sel.value = o.value;
        sel.dispatchEvent(new Event("input", { bubbles: true }));
        sel.dispatchEvent(new Event("change", { bubbles: true }));
        const cap = await wait;
        if (cap) posts.push({ city: o.textContent.trim(), dates: cap.dates });
      }
      if (posts.length) return { system: "cgi", posts };
    }
    // Could not drive the dropdown: report whatever the calendar showed most recently.
    if (lastCapture && Date.now() - lastCapture.at < 30 * 60 * 1000) {
      return { system: "cgi", posts: [{ city: lastCapture.label || fallbackCity || "", dates: lastCapture.dates }], passive: true };
    }
    return { system: "cgi", error: "No calendar seen yet. Open the appointment calendar once (pick a consulate) so the agent can learn the page." };
  }


  // ---------- one tap to book ----------
  // Picks the city and the date in the site's own form, then hands over to you.
  // It never presses the final Confirm/Schedule button.
  async function prepare(city, iso) {
    const sel = postSelect();
    if (sel) {
      const o = [...sel.options].find((x) => x.textContent.trim() === city);
      if (o && sel.value !== o.value) {
        const wait = waitForCapture(12000);
        sel.value = o.value;
        sel.dispatchEvent(new Event("input", { bubbles: true }));
        sel.dispatchEvent(new Event("change", { bubbles: true }));
        await wait;
      }
    }
    await VSA.sleep(800);
    const picked = await pickDate(iso);
    banner(city, iso, picked);
    return { ok: true, picked };
  }

  // Calendar widgets: jQuery UI datepicker (td[data-handler=selectDay]), or any element
  // carrying the date in a data-date attribute.
  async function pickDate(iso) {
    const [y, m, d] = iso.split("-").map(Number);
    const us = `${String(m).padStart(2, "0")}/${String(d).padStart(2, "0")}/${y}`;
    const direct = document.querySelector(`[data-date="${iso}"], [data-date="${us}"], [data-day="${iso}"]`);
    if (direct) return click(direct.querySelector("a,button") || direct);
    for (let i = 0; i < 14; i++) {
      const cells = [...document.querySelectorAll(`td[data-handler="selectDay"][data-year="${y}"][data-month="${m - 1}"]`)];
      const cell = cells.find((c) => c.textContent.trim() === String(d));
      if (cell) return click(cell.querySelector("a") || cell);
      if (cells.length || !document.querySelector("td[data-handler='selectDay'], .ui-datepicker-calendar")) break;
      const shown = document.querySelector("td[data-handler='selectDay']");
      const ahead = shown && (+shown.dataset.year * 12 + +shown.dataset.month) < y * 12 + m - 1;
      const btn = document.querySelector(ahead ? ".ui-datepicker-next, [data-handler='next']" : ".ui-datepicker-prev, [data-handler='prev']");
      if (!btn) break;
      btn.click();
      await VSA.sleep(400);
    }
    return false;
  }
  function click(el) {
    el.scrollIntoView({ block: "center" });
    el.click();
    return true;
  }

  function banner(city, iso, picked) {
    document.getElementById("vsa-book")?.remove();
    const nice = new Date(iso + "T00:00:00").toLocaleDateString("en-IN", { weekday: "short", day: "numeric", month: "short", year: "numeric" });
    const b = document.createElement("div");
    b.id = "vsa-book";
    b.style.cssText = "position:fixed;z-index:2147483647;top:12px;left:50%;transform:translateX(-50%);max-width:92vw;background:#1a7f4b;color:#fff;font:600 16px/1.4 system-ui,sans-serif;padding:14px 18px;border-radius:12px;box-shadow:0 8px 30px rgba(0,0,0,.35);display:flex;gap:14px;align-items:center";
    const t = document.createElement("div");
    t.textContent = `Slot found: ${city}, ${nice}. ` + (picked ? "City and date are selected. Pick a time, check everything, then press the site's Confirm / Schedule button yourself." : "City is selected. Click the date on the calendar, pick a time, then press Confirm / Schedule yourself.");
    const x = document.createElement("button");
    x.textContent = "✕";
    x.style.cssText = "background:none;border:0;color:#fff;font-size:18px;cursor:pointer";
    x.onclick = () => b.remove();
    b.append(t, x);
    document.documentElement.append(b);
    try {
      const a = new AudioContext(), o = a.createOscillator(), g = a.createGain();
      o.frequency.value = 880; g.gain.value = 0.15; o.connect(g).connect(a.destination); o.start(); o.stop(a.currentTime + 0.6);
    } catch {}
  }

  chrome.runtime.onMessage.addListener((msg, _sender, reply) => {
    if (msg?.type === "prepare") {
      prepare(msg.city, msg.date).then(reply, (e) => reply({ ok: false, error: String(e) }));
      return true;
    }
    if (msg?.type !== "check") return;
    check(msg.city).then(reply, (e) => reply({ system: "cgi", error: String(e) }));
    return true;
  });
})();
