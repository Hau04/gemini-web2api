// Gemini Web2API Background Service Worker
// - Periodically pushes Google session cookies to the gemini-web2api server
//   (POST /bridge/cookies) so the server can answer via direct RPC mode whenever
//   the live tab bridge is unusable (frozen by Chrome Memory Saver) or CLOSED.
// - Watches Gemini tabs for discard/freeze (chrome.tabs.onUpdated -> discarded)
//   and reports state transitions to POST /bridge/frozen so the server instantly
//   re-routes in-flight and future requests to cookie mode.
//
// Server address & auth token are configurable from the extension popup
// (chrome.storage.local: serverUrl, bridgeToken) so the server can run on a
// remote NAS / VPS behind HTTPS (e.g. Cloudflare Tunnel) instead of localhost.

const DEFAULT_SERVER_URL = "http://localhost:8081";
const SYNC_ALARM = "web2api_cookie_sync";
const SYNC_PERIOD_MIN = 2;
const WATCHDOG_ALARM = "web2api_bridge_watchdog";
const WATCHDOG_PERIOD_MIN = 0.5;

const COOKIE_DOMAINS = [
  "google.com",
  ".google.com",
  "gemini.google.com",
  "business.gemini.google",
  "cloud.google.com",
  ".cloud.google.com",
  "vertexaisearch.cloud.google.com"
];

const COOKIE_KEY_ORDER = [
  "SID", "HSID", "SSID", "APISID", "SAPISID",
  "__Secure-1PSID", "__Secure-1PSIDTS", "__Secure-1PAPISID",
  "__Secure-3PSID", "__Secure-3PAPISID"
];

const GEMINI_URL_RE = /^https:\/\/(gemini\.google\.com|business\.gemini\.google|vertexaisearch\.cloud\.google\.com)\//;

// normalizeServerUrl strips trailing slashes and trailing /v1 so users can paste
// either the API base URL or the server root.
function normalizeServerUrl(raw) {
  let u = String(raw || "").trim();
  if (!u) return DEFAULT_SERVER_URL;
  if (!/^https?:\/\//i.test(u)) u = "http://" + u;
  u = u.replace(/\/+$/, "");
  u = u.replace(/\/v1$/i, "");
  return u;
}

function resolveBridgeBaseUrl(rawUrl, accountId) {
  const base = normalizeServerUrl(rawUrl);
  const acc = String(accountId || "").trim().toLowerCase();
  if (!acc || acc === "default") return base;
  if (/\/a\/[^/]+$/i.test(base)) return base;
  return `${base}/a/${encodeURIComponent(acc)}`;
}

// isGeminiWebHost reports whether a tab URL (or bare hostname) is consumer
// Gemini web (gemini.google.com), as opposed to Gemini Enterprise.
function isGeminiWebHost(urlOrHost) {
  let host = String(urlOrHost || "").trim();
  if (/^https?:\/\//i.test(host)) {
    try { host = new URL(host).hostname; } catch (e) { return false; }
  }
  return host.toLowerCase() === "gemini.google.com";
}

// accountForTab picks the server account a tab belongs to. When the optional
// "Gemini web account" is set, gemini.google.com tabs go to that account and
// Enterprise/business tabs keep using the main account, so one Chrome profile
// can feed both at once. Without it, every tab uses the main account (old
// behaviour).
function accountForTab(urlOrHost, accountId, geminiWebAccountId) {
  const web = String(geminiWebAccountId || "").trim().toLowerCase();
  if (web && isGeminiWebHost(urlOrHost)) return web;
  return String(accountId || "").trim().toLowerCase();
}

function buildBridgeHeaders(token, extra) {
  const h = Object.assign({}, extra || {});
  if (token) h["X-Bridge-Token"] = token;
  return h;
}

// Export pure helpers for Node.js unit tests
if (typeof module !== "undefined" && module.exports) {
  module.exports = { normalizeServerUrl, resolveBridgeBaseUrl, buildBridgeHeaders, isGeminiWebHost, accountForTab };
}

// getBridgeConfig resolves the server URL for a tab (pass the tab URL so
// gemini.google.com tabs can route to the separate Gemini web account).
async function getBridgeConfig(tabUrl) {
  try {
    const res = await chrome.storage.local.get(["serverUrl", "bridgeToken", "accountId", "geminiWebAccountId"]);
    return {
      url: resolveBridgeBaseUrl(res.serverUrl, accountForTab(tabUrl, res.accountId, res.geminiWebAccountId)),
      token: String(res.bridgeToken || "").trim(),
      split: String(res.geminiWebAccountId || "").trim() !== ""
    };
  } catch (e) {
    return { url: DEFAULT_SERVER_URL, token: "", split: false };
  }
}

async function collectCookies() {
  const cookieMap = new Map();
  for (const domain of COOKIE_DOMAINS) {
    try {
      const cookies = await chrome.cookies.getAll({ domain });
      for (const c of cookies) {
        cookieMap.set(c.name, c.value);
      }
    } catch (e) {}
  }

  const parts = [];
  for (const k of COOKIE_KEY_ORDER) {
    if (cookieMap.has(k)) {
      parts.push(`${k}=${cookieMap.get(k)}`);
    }
  }
  return {
    cookieString: parts.join("; "),
    sapisid: cookieMap.get("SAPISID") || "",
    hasPSID: cookieMap.has("__Secure-1PSID") || cookieMap.has("__Secure-3PSID")
  };
}

async function extractXsrfFromTab(tabId) {
  try {
    const results = await chrome.scripting.executeScript({
      target: { tabId },
      func: () => {
        const scripts = document.querySelectorAll("script");
        for (const s of scripts) {
          const m = s.textContent.match(/"SNlM0e":"([^"]+)"/);
          if (m) return m[1];
        }
        if (window.WIZ_global_data && window.WIZ_global_data.SNlM0e) {
          return window.WIZ_global_data.SNlM0e;
        }
        return "";
      }
    });
    if (results && results[0] && results[0].result) {
      return String(results[0].result);
    }
  } catch (e) {}
  return "";
}

// pushSessionFor harvests the per-tab session details (XSRF, auth user, origin,
// csesidx) from `tab` (may be undefined = cookie-only refresh) and posts them to
// the account that tab belongs to.
async function pushSessionFor(tab, cookieString, sapisid, reason, includeServerToken) {
  let xsrf = "";
  let authUser = "";
  let harvestOrigin = "";
  let harvestCsesidx = "";
  if (tab) {
    try {
      xsrf = await extractXsrfFromTab(tab.id);
      const m = (tab.url || "").match(/\/u\/(\d+)\//);
      if (m) authUser = m[1];
      // XSRF tokens are origin-specific — tell the server which origin this
      // session came from so direct-mode requests target it, not a stale
      // configured base_url.
      try {
        harvestOrigin = new URL(tab.url).origin;
      } catch (e) {}
      // Gemini Enterprise widget calls need the conversation/config sequence
      // id (?csesidx=...) to mint the XSRF-signed JWT, so harvest it from the
      // tab URL whenever the app exposes it.
      try {
        const cm = (tab.url || "").match(/[?&]csesidx=(\d+)/);
        if (cm) harvestCsesidx = cm[1];
      } catch (e) {}
    } catch (e) {}
  }

  const payload = { cookie: cookieString, sapisid };
  if (xsrf) payload.xsrf_token = xsrf;
  if (authUser) payload.auth_user = authUser;
  if (harvestOrigin) payload.origin = harvestOrigin;
  if (harvestCsesidx) payload.csesidx = harvestCsesidx;
  if (includeServerToken) {
    try {
      const st = await chrome.storage.local.get(["serverToken"]);
      if (st && st.serverToken) payload.server_token = String(st.serverToken);
    } catch (e) {}
  }

  const cfg = await getBridgeConfig(tab ? tab.url : "");
  const res = await fetch(`${cfg.url}/bridge/cookies`, {
    method: "POST",
    headers: buildBridgeHeaders(cfg.token, { "Content-Type": "application/json" }),
    body: JSON.stringify(payload)
  });
  if (res.ok) {
    const data = await res.json().catch(() => ({}));
    if (data && data.auth_error) {
      console.warn("[Web2API] Cookie auth error reported by server:", data.auth_error);
    }
    console.log(`[Web2API] Cookies synced to ${cfg.url} (${reason}): ${cookieString.length} bytes, xsrf=${!!xsrf}`);
  } else if (res.status === 401 || res.status === 403) {
    console.warn("[Web2API] Cookie sync rejected (HTTP " + res.status + ") — check bridge token in extension settings.");
  }
}

async function syncCookiesNow(reason) {
  try {
    const { cookieString, sapisid, hasPSID } = await collectCookies();
    if (!sapisid && !hasPSID) {
      // Not signed in anywhere relevant — nothing useful to push.
      return;
    }

    let webTabs = [];
    let entTabs = [];
    try {
      webTabs = await chrome.tabs.query({ url: "*://gemini.google.com/*" });
      const vTabs = await chrome.tabs.query({ url: "*://vertexaisearch.cloud.google.com/*" });
      const bizTabs = await chrome.tabs.query({ url: "*://business.gemini.google/*" });
      entTabs = [...vTabs, ...bizTabs];
      const allTabs = [...webTabs, ...entTabs];

      // Keep bridge tabs alive: Chrome Memory Saver discards idle tabs, killing
      // the content script's poll/heartbeat loops — and a frozen tab cannot even
      // report itself frozen (or fire timers). Opt every Gemini tab out of
      // discarding, and proactively report any tab already discarded (the
      // tabs.onUpdated event is not reliably fired for discard transitions).
      for (const t of allTabs) {
        if (!t || !t.id) continue;
        try { await chrome.tabs.update(t.id, { autoDiscardable: false }); } catch (e) {}
        if (t.discarded && frozenTabs.get(t.id) !== true) {
          frozenTabs.set(t.id, true);
          reportFrozen(t, true);
        }
      }
    } catch (e) {}

    const webTab = webTabs.find((t) => t && t.id);
    const entTab = entTabs.find((t) => t && t.id);
    const cfg = await getBridgeConfig();
    if (cfg.split) {
      // Split mode: Enterprise/business tab -> main account, gemini.google.com
      // tab -> Gemini web account. The main account still gets a cookie-only
      // refresh when no Enterprise tab is open (keeps its stored origin).
      await pushSessionFor(entTab, cookieString, sapisid, reason, true).catch(() => {});
      if (webTab) {
        await pushSessionFor(webTab, cookieString, sapisid, reason, false).catch(() => {});
      }
    } else {
      // Single-account mode (original behaviour): first Gemini-ish tab wins.
      await pushSessionFor(webTab || entTab, cookieString, sapisid, reason, true);
    }
  } catch (e) {
    // Server offline or unreachable — stay silent; next alarm retries.
  }
}

async function reportFrozen(tab, frozen) {
  try {
    const cfg = await getBridgeConfig(tab && tab.url);
    await fetch(`${cfg.url}/bridge/frozen`, {
      method: "POST",
      headers: buildBridgeHeaders(cfg.token, { "Content-Type": "application/json" }),
      body: JSON.stringify({
        frozen: !!frozen,
        client_id: `bg_${tab.id}`,
        tab: new URL(tab.url).hostname
      })
    });
    console.log(`[Web2API] Reported tab frozen=${!!frozen} for ${tab.url}`);
  } catch (e) {}
}

// Track per-tab frozen state so we only report transitions (Chrome fires
// onUpdated multiple times per tab lifecycle event).
const frozenTabs = new Map();

// Bridge liveness watchdog: a discarded or frozen tab silently kills the content
// script's poll loop, and the server would otherwise queue requests into a 45s
// pickup timeout. Ping each Gemini tab every 30s; when the loop is provably
// dead, report the tab frozen immediately so the server fails fast with an
// actionable error, and try re-injecting bridge.js (its install guard makes a
// re-injection into a live context a no-op).
async function watchdogSweep() {
  let tabs = [];
  try {
    const a = await chrome.tabs.query({ url: "*://gemini.google.com/*" });
    const b = await chrome.tabs.query({ url: "*://vertexaisearch.cloud.google.com/*" });
    const c = await chrome.tabs.query({ url: "*://business.gemini.google/*" });
    tabs = [...a, ...b, ...c];
  } catch (e) {
    return;
  }

  for (const t of tabs) {
    if (!t || !t.id || !GEMINI_URL_RE.test(t.url || "")) continue;

    let answered = false;
    let alive = false;
    let busy = false;
    let lastPollAt = 0;
    try {
      const reply = await Promise.race([
        chrome.tabs.sendMessage(t.id, { action: "web2api-ping" }),
        new Promise((resolve) => setTimeout(() => resolve(null), 4000)),
      ]);
      if (reply && reply.alive) {
        answered = true;
        alive = true;
        busy = Boolean(reply.busy);
        lastPollAt = Number(reply.last_poll_at) || 0;
      }
    } catch (e) {
      // "Receiving end does not exist": no content script listener (old version,
      // or the context died). Try reviving below.
    }

    if (!answered && !t.discarded) {
      // Safe: bridge.js early-returns when already installed in a live context.
      try {
        await chrome.scripting.executeScript({ target: { tabId: t.id }, files: ["bridge.js"] });
        await new Promise((resolve) => setTimeout(resolve, 2500));
        const retry = await Promise.race([
          chrome.tabs.sendMessage(t.id, { action: "web2api-ping" }),
          new Promise((resolve) => setTimeout(resolve, 4000)),
        ]);
        if (retry && retry.alive) {
          answered = true;
          alive = true;
          busy = Boolean(retry.busy);
          lastPollAt = Number(retry.last_poll_at) || 0;
        }
      } catch (e) {}
    }

    // Only report frozen on positive evidence of death — a discarded tab, or a
    // live script whose poll loop has been stalled for >90s while idle. A tab
    // that never answers (old version) or answers slowly mid-turn is left alone;
    // the server's pickup watchdog covers those.
    let stale = Boolean(t.discarded);
    if (answered && alive && !busy && lastPollAt > 0 && Date.now() - lastPollAt > 90000) {
      stale = true;
    }

    if (stale && frozenTabs.get(t.id) !== true) {
      frozenTabs.set(t.id, true);
      reportFrozen(t, true);
    } else if (!stale && answered && frozenTabs.get(t.id) === true) {
      frozenTabs.set(t.id, false);
      reportFrozen(t, false);
    }
  }
}

// Runtime listeners — only register in a real extension environment
// (skipped under Node.js unit tests where `chrome` is undefined).
if (typeof chrome !== "undefined" && chrome.tabs && chrome.runtime) {
chrome.tabs.onUpdated.addListener((tabId, changeInfo, tab) => {
  if (!tab || !tab.url || !GEMINI_URL_RE.test(tab.url)) return;

  // Never let Memory Saver discard bridge tabs (kills the poll/heartbeat loops).
  try { chrome.tabs.update(tabId, { autoDiscardable: false }).catch(() => {}); } catch (e) {}

  // Chrome exposes discarded (Memory Saver) as tab.discarded=true. When a tab is
  // discarded its content script is killed — from the server's point of view the
  // bridge is frozen/unreachable.
  const frozen = Boolean(tab.discarded);
  const prev = frozenTabs.get(tabId);
  if (prev === undefined || prev !== frozen) {
    frozenTabs.set(tabId, frozen);
    reportFrozen(tab, frozen);
  }

  // When a tab reloads/navigates, re-sync cookies (session may have refreshed).
  if (changeInfo.status === "complete") {
    syncCookiesNow("tab-update");
  }
});

chrome.tabs.onRemoved.addListener((tabId) => {
  frozenTabs.delete(tabId);
});

chrome.runtime.onInstalled.addListener(() => {
  chrome.alarms.create(SYNC_ALARM, { periodInMinutes: SYNC_PERIOD_MIN });
  chrome.alarms.create(WATCHDOG_ALARM, { periodInMinutes: WATCHDOG_PERIOD_MIN });
  syncCookiesNow("install");
});

chrome.runtime.onStartup.addListener(() => {
  syncCookiesNow("startup");
});

chrome.alarms.onAlarm.addListener((alarm) => {
  if (alarm && alarm.name === SYNC_ALARM) {
    syncCookiesNow("alarm");
  } else if (alarm && alarm.name === WATCHDOG_ALARM) {
    watchdogSweep();
  }
});

// Also sync when a Google session cookie changes (login, token refresh).
// Chrome fires one event PER cookie — a login/refresh burst sets 5-10 cookies in
// under a second, so debounce: wait until the burst is quiet for 3s before syncing.
let cookieChangeTimer = null;
chrome.cookies.onChanged.addListener((changeInfo) => {
  const c = changeInfo && changeInfo.cookie;
  if (!c) return;
  if (COOKIE_KEY_ORDER.includes(c.name)) {
    if (cookieChangeTimer) clearTimeout(cookieChangeTimer);
    cookieChangeTimer = setTimeout(() => {
      cookieChangeTimer = null;
      syncCookiesNow("cookie-change");
    }, 3000);
  }
});

// Push the stored chat-mode override to the server (best effort).
async function pushChatModeNow() {
  try {
    const cfg = await getBridgeConfig();
    if (!cfg.url) return;
    const res = await chrome.storage.local.get(["chatMode"]);
    const mode = res.chatMode || "auto";
    await fetch(`${cfg.url}/bridge/chatmode`, {
      method: "POST",
      headers: buildBridgeHeaders(cfg.token, { "Content-Type": "application/json" }),
      body: JSON.stringify({ mode })
    });
  } catch (e) {
    // Server unreachable — the popup will show the stored value and retry on next change/sync.
  }
}

// Re-sync immediately when the user updates the server address/token in the popup,
// or when the content script harvests a fresh x-server-token from widgetStreamAssist.
chrome.runtime.onMessage.addListener((msg) => {
  if (!msg) return;
  if (msg.action === "syncCookiesNow") {
    syncCookiesNow("manual");
    pushChatModeNow();
  } else if (msg.action === "web2api-server-token" && msg.serverToken) {
    chrome.storage.local.set({ serverToken: String(msg.serverToken) }).then(() => {
      syncCookiesNow("server-token");
    }).catch(() => {});
  }
});
}
