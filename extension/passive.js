// Runs on your logged-in visa page (AIS or usvisascheduling.com). It sends NO requests
// to the visa site. It only keeps the calendars the site already loaded because you
// picked a consulate yourself (captured by hook.js), and hands them to the extension.
(() => {
  const SYSTEM = /(^|\.)usvisa-info\.com$/.test(location.hostname) ? "ais" : "cgi";
  const seen = new Map(); // city -> {dates, at}

  function postSelect() {
    const known = document.querySelector("#appointments_consulate_appointment_facility_id, #post_select, select[name*='post' i], select[id*='post' i], select[id*='consul' i]");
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

  // Cloudflare error pages (1015 rate limit, 1020 access denied) and plain 429 pages.
  function blocked() {
    const t = (document.title + " " + (document.body?.innerText || "").slice(0, 2000)).toLowerCase();
    return /error 10(15|20|06|07|08)|you are being rate limited|access denied|too many requests/.test(t);
  }
  function signedOut() {
    return /sign-?in|login|account\/log|users\/sign_in/i.test(location.pathname) || !!document.querySelector("input[type=password]");
  }

  window.addEventListener("message", (e) => {
    if (e.source !== window || !e.data?.__vsa) return;
    const city = selectedLabel();
    if (!city) return;
    seen.set(city, { dates: e.data.dates, at: Date.now() });
    chrome.runtime.sendMessage({ type: "captured" }).catch(() => {});
  });

  if (blocked()) chrome.runtime.sendMessage({ type: "blocked" }).catch(() => {});

  function check() {
    if (blocked()) return { system: SYSTEM, blocked: true, error: "The visa site has blocked this connection for a while (rate limit). Close the tab and wait at least an hour." };
    if (signedOut()) return { system: SYSTEM, signedOut: true, error: "Signed out. Log in again when you want to check." };
    const info = SYSTEM === "ais" ? VSA.parseAisUrl(location.href) : null;
    const fresh = [...seen].filter(([, v]) => Date.now() - v.at < 30 * 60 * 1000);
    seen.clear(); // each calendar is reported once
    if (!fresh.length) return { system: SYSTEM, cc: info?.cc, posts: [] };
    return { system: SYSTEM, cc: info?.cc, posts: fresh.map(([city, v]) => ({ city, dates: v.dates })) };
  }

  chrome.runtime.onMessage.addListener((msg, _sender, reply) => {
    if (msg?.type === "check") { reply(check()); return; }
  });
})();
