document.addEventListener("DOMContentLoaded", async () => {
  const envBadge = document.getElementById("envBadge");
  const statusBox = document.getElementById("statusBox");
  const bridgeBox = document.getElementById("bridgeBox");
  const bridgeStatusText = document.getElementById("bridgeStatusText");
  const bridgePacingText = document.getElementById("bridgePacingText");
  const pauseBridgeBtn = document.getElementById("pauseBridgeBtn");
  const autoRefreshCheckbox = document.getElementById("autoRefreshCheckbox");
  const refreshTabBtn = document.getElementById("refreshTabBtn");
  const forceFinishBtn = document.getElementById("forceFinishBtn");
  const output = document.getElementById("output");
  const copyJsonBtn = document.getElementById("copyJsonBtn");
  const downloadJsonBtn = document.getElementById("downloadJsonBtn");
  const copyTxtBtn = document.getElementById("copyTxtBtn");
  const cookieSyncBox = document.getElementById("cookieSyncBox");
  const cookieSyncText = document.getElementById("cookieSyncText");
  const cookieSyncDetail = document.getElementById("cookieSyncDetail");
  const serverUrlInput = document.getElementById("serverUrlInput");
  const accountIdInput = document.getElementById("accountIdInput");
  const geminiWebAccountIdInput = document.getElementById("geminiWebAccountIdInput");
  const bridgeTokenInput = document.getElementById("bridgeTokenInput");
  const saveSettingsBtn = document.getElementById("saveSettingsBtn");
  const openAccountsBtn = document.getElementById("openAccountsBtn");

  let rawServerUrl = "http://localhost:8081";
  let accountId = "";
  let serverUrl = "http://localhost:8081";
  let bridgeToken = "";

  function normalizeRootUrl(raw) {
    let u = String(raw || "").trim() || "http://localhost:8081";
    if (!/^https?:\/\//i.test(u)) u = "http://" + u;
    return u.replace(/\/+$/, "").replace(/\/v1$/i, "");
  }

  function computeEffectiveUrl(raw, acc) {
    const base = normalizeRootUrl(raw);
    const id = String(acc || "").trim().toLowerCase();
    if (!id || id === "default" || /\/a\/[^/]+$/i.test(base)) return base;
    return `${base}/a/${encodeURIComponent(id)}`;
  }

  function bridgeHeaders(extra) {
    const h = Object.assign({}, extra || {});
    if (bridgeToken) h["X-Bridge-Token"] = bridgeToken;
    return h;
  }

  // -------------------- Chat Mode --------------------

  const CHAT_MODE_HINTS = {
    auto: "Auto: same conversation ID continues; a changed ID or clear history reset starts a fresh Gemini chat.",
    new: "Every API request starts a brand-new chat in the browser tab.",
    continue: "Requests keep adding to the chat currently open in the tab — open an old chat from the history sidebar first.",
  };

  const chatModeSelect = document.getElementById("chatModeSelect");
  const chatModeHint = document.getElementById("chatModeHint");

  function applyChatModeUI(mode) {
    if (chatModeSelect) chatModeSelect.value = mode || "auto";
    if (chatModeHint) chatModeHint.textContent = CHAT_MODE_HINTS[mode] || CHAT_MODE_HINTS.auto;
  }

  async function pushChatModeToServer(mode) {
    try {
      await fetch(`${serverUrl}/bridge/chatmode`, {
        method: "POST",
        headers: bridgeHeaders({ "Content-Type": "application/json" }),
        body: JSON.stringify({ mode })
      });
    } catch (e) {
      // Server unreachable — setting stays saved locally and is re-pushed on next Sync Now.
    }
  }

  chatModeSelect.addEventListener("change", async () => {
    const mode = chatModeSelect.value;
    applyChatModeUI(mode);
    if (chrome.storage && chrome.storage.local) {
      chrome.storage.local.set({ chatMode: mode });
    }
    await pushChatModeToServer(mode);
  });

  // Load saved server address + account id + token (awaited so all status fetches below use them)
  if (chrome.storage && chrome.storage.local) {
    await new Promise((resolve) => {
      chrome.storage.local.get(["serverUrl", "bridgeToken", "accountId", "geminiWebAccountId", "chatMode"], (res) => {
        if (res && res.geminiWebAccountId && geminiWebAccountIdInput) {
          geminiWebAccountIdInput.value = res.geminiWebAccountId;
        }
        if (res && res.serverUrl) {
          rawServerUrl = res.serverUrl;
          serverUrlInput.value = res.serverUrl;
        }
        if (res && res.accountId) {
          accountId = res.accountId;
          if (accountIdInput) accountIdInput.value = res.accountId;
        }
        if (res && res.bridgeToken) {
          bridgeToken = res.bridgeToken;
          bridgeTokenInput.value = res.bridgeToken;
        }
        serverUrl = computeEffectiveUrl(rawServerUrl, accountId);
        applyChatModeUI(res && res.chatMode);
        resolve();
      });
    });
  }
  loadCookieSyncStatus();

  saveSettingsBtn.addEventListener("click", async () => {
    rawServerUrl = serverUrlInput.value.trim() || "http://localhost:8081";
    accountId = accountIdInput ? accountIdInput.value.trim().toLowerCase() : "";
    serverUrl = computeEffectiveUrl(rawServerUrl, accountId);
    bridgeToken = bridgeTokenInput.value.trim();
    if (chrome.storage && chrome.storage.local) {
      const geminiWebAccountId = geminiWebAccountIdInput ? geminiWebAccountIdInput.value.trim().toLowerCase() : "";
      chrome.storage.local.set({ serverUrl: rawServerUrl, accountId, geminiWebAccountId, bridgeToken });
    }
    saveSettingsBtn.textContent = "Saved! Syncing...";
    // Tell the background service worker to push cookies to the (new) server now.
    try { await chrome.runtime.sendMessage({ action: "syncCookiesNow" }); } catch (e) {}
    await loadCookieSyncStatus();
    setTimeout(() => { saveSettingsBtn.textContent = "💾 Save & Sync Now"; }, 2000);
  });

  if (openAccountsBtn) {
    openAccountsBtn.addEventListener("click", () => {
      const root = normalizeRootUrl(serverUrlInput.value.trim() || rawServerUrl).replace(/\/a\/[^/]+$/i, "");
      chrome.tabs.create({ url: `${root}/ui` });
    });
  }

  // Fetch cookie-sync health from the server (shows frozen/degraded/session-expired).
  async function loadCookieSyncStatus() {
    if (!cookieSyncBox) return;
    try {
      const res = await fetch(`${serverUrl}/bridge/status`, { headers: bridgeHeaders() });
      if (!res.ok) throw new Error("http " + res.status);
      const b = await res.json();
      const frozen = Boolean(b.frozen);
      const degradedSec = Number(b.degraded_sec) || 0;
      const cookiesReady = Boolean(b.cookies_ready);
      const lastSyncAge = Number(b.cookie_last_sync_age_sec) || null;
      const authErr = b.cookie_auth_error || null;
      const syncedOrigin = b.synced_origin || "";
      const configuredBaseUrl = b.configured_base_url || "";

      const syncDetail = (base) => {
        let d = base;
        if (syncedOrigin) d += (d ? " · " : "") + `Origin: ${syncedOrigin.replace("https://", "")}`;
        if (syncedOrigin && configuredBaseUrl && syncedOrigin !== configuredBaseUrl) {
          d += ` (config base_url is ${configuredBaseUrl.replace("https://", "")} — requests follow the synced origin)`;
        }
        return d;
      };

      if (authErr) {
        cookieSyncBox.className = "status error";
        cookieSyncText.textContent = "Session expired — open gemini.google.com in the browser to refresh";
        cookieSyncDetail.style.display = "block";
        cookieSyncDetail.textContent = authErr;
      } else if (!cookiesReady) {
        cookieSyncBox.className = "status warn";
        cookieSyncText.textContent = "No cookies stored — direct mode unavailable";
        cookieSyncDetail.style.display = "block";
        cookieSyncDetail.textContent = "Open gemini.google.com once so the extension can auto-sync your session.";
      } else if (frozen) {
        cookieSyncBox.className = "status success";
        cookieSyncText.textContent = "Active (tab frozen — serving via direct cookie mode)";
        cookieSyncDetail.style.display = "block";
        cookieSyncDetail.textContent = syncDetail(lastSyncAge !== null ? `Last sync ${lastSyncAge}s ago` : "");
      } else if (degradedSec > 0) {
        cookieSyncBox.className = "status success";
        cookieSyncText.textContent = `Degraded (${degradedSec}s) — serving via direct cookie mode`;
        cookieSyncDetail.style.display = "block";
        cookieSyncDetail.textContent = syncDetail(lastSyncAge !== null ? `Last sync ${lastSyncAge}s ago` : "");
      } else {
        cookieSyncBox.className = "status success";
        cookieSyncText.textContent = "Active — cookies synced for direct mode";
        cookieSyncDetail.style.display = "block";
        cookieSyncDetail.textContent = syncDetail(lastSyncAge !== null ? `Last sync ${lastSyncAge}s ago` : "");
      }
    } catch (e) {
      cookieSyncBox.className = "status error";
      cookieSyncText.textContent = "Server not reachable (start gemini-web2api or check Server Connection settings above)";
      cookieSyncDetail.style.display = "none";
    }
  }

  // Load auto-refresh preference (default: false)
  if (chrome.storage && chrome.storage.local) {
    chrome.storage.local.get(["autoRefreshEnabled"], (res) => {
      autoRefreshCheckbox.checked = res.autoRefreshEnabled === true;
    });
  }

  autoRefreshCheckbox.addEventListener("change", async () => {
    const enabled = autoRefreshCheckbox.checked;
    if (chrome.storage && chrome.storage.local) {
      chrome.storage.local.set({ autoRefreshEnabled: enabled });
    }
    const [activeTab] = await chrome.tabs.query({ active: true, currentWindow: true });
    if (activeTab && activeTab.id) {
      chrome.tabs.sendMessage(activeTab.id, { action: "setAutoRefresh", enabled }).catch(() => {});
    }
  });

  // Refresh active tab button
  refreshTabBtn.addEventListener("click", async () => {
    const [activeTab] = await chrome.tabs.query({ active: true, currentWindow: true });
    if (activeTab && activeTab.id) {
      chrome.tabs.sendMessage(activeTab.id, { action: "refresh" }).catch(() => {
        chrome.tabs.reload(activeTab.id);
      });
      refreshTabBtn.textContent = "Refreshed!";
      setTimeout(() => { refreshTabBtn.textContent = "🔄 Refresh Page"; }, 1500);
    }
  });

  // Force finish button
  forceFinishBtn.addEventListener("click", async () => {
    const [activeTab] = await chrome.tabs.query({ active: true, currentWindow: true });
    if (activeTab && activeTab.id) {
      chrome.tabs.sendMessage(activeTab.id, { action: "forceFinish" }).catch(() => {});
      forceFinishBtn.textContent = "Sent!";
      setTimeout(() => { forceFinishBtn.textContent = "⏹️ Force Finish"; }, 1500);
    }
  });

  let bridgePaused = false;

  function renderBridgeStatus(bData) {
    bridgePaused = Boolean(bData && bData.paused);
    const cooldownSec = Number(bData && bData.cooldown_sec) || 0;
    const recent10m = Number(bData && bData.recent_10m) || 0;
    const max10m = Number(bData && bData.max_per_10m) || 0;
    const recent1h = Number(bData && bData.recent_1h) || 0;
    const max1h = Number(bData && bData.max_per_hour) || 0;

    pauseBridgeBtn.disabled = false;
    if (bridgePaused) {
      pauseBridgeBtn.textContent = "▶️ Resume Bridge";
      pauseBridgeBtn.className = "primary";
    } else {
      pauseBridgeBtn.textContent = "⏸️ Pause Bridge";
      pauseBridgeBtn.className = "secondary";
    }

    const parts = [];
    if (max10m > 0) parts.push(`${recent10m}/${max10m} (10m)`);
    else parts.push(`${recent10m} (10m)`);
    if (max1h > 0) parts.push(`${recent1h}/${max1h} (1h)`);
    else if (recent1h > 0) parts.push(`${recent1h} (1h)`);
    if (cooldownSec > 0) parts.push(`Cooldown: ${cooldownSec}s 🛡️`);

    if (bridgePacingText) {
      bridgePacingText.style.display = "block";
      bridgePacingText.textContent = `Pacing: ${parts.join(" · ")}`;
    }

    if (bridgePaused) {
      bridgeBox.className = "status warn";
      bridgeStatusText.textContent = `Paused by user ⏸️ (${bData.tab || "bridge"})`;
    } else if (cooldownSec > 0) {
      bridgeBox.className = "status warn";
      bridgeStatusText.textContent = `Rate-limit cooldown: ${cooldownSec}s 🛡️`;
    } else if (bData.connected) {
      bridgeBox.className = "status success";
      bridgeStatusText.textContent = `Connected (${bData.tab || "tab active"})`;
    } else {
      bridgeBox.className = "status warn";
      bridgeStatusText.textContent = "Server running on :8081 (Open Gemini page to connect)";
    }

    // Reflect the server-side chat mode if the browser hasn't stored one locally.
    if (typeof bData.chat_mode === "string" && bData.chat_mode) {
      chrome.storage.local.get(["chatMode"], (res) => {
        if (!res || !res.chatMode) applyChatModeUI(bData.chat_mode);
      });
    }
  }

  pauseBridgeBtn.addEventListener("click", async () => {
    pauseBridgeBtn.disabled = true;
    try {
      const res = await fetch(`${serverUrl}/bridge/pause`, {
        method: "POST",
        headers: bridgeHeaders({ "Content-Type": "application/json" }),
        body: JSON.stringify({ paused: !bridgePaused })
      });
      if (res.ok) {
        const bData = await res.json();
        renderBridgeStatus(bData);
      } else {
        pauseBridgeBtn.disabled = false;
      }
    } catch (e) {
      pauseBridgeBtn.disabled = false;
    }
  });

  // Check bridge server connectivity
  try {
    const bridgeRes = await fetch(`${serverUrl}/bridge/status`, { headers: bridgeHeaders() });
    if (bridgeRes.ok) {
      const bData = await bridgeRes.json();
      renderBridgeStatus(bData);
    } else {
      bridgeBox.className = "status error";
      bridgeStatusText.textContent = "Server returned error";
    }
  } catch (e) {
    bridgeBox.className = "status error";
    bridgeStatusText.textContent = "Server not reachable (check Server Connection settings)";
  }

  let currentJson = "";
  let currentTxt = "";

  // 1. Identify active tab
  const [tab] = await chrome.tabs.query({ active: true, currentWindow: true });
  const url = tab && tab.url ? tab.url : "";
  const isEnterprise = url.includes("vertexaisearch.cloud.google.com") || url.includes("business.gemini.google");
  const isGeminiWeb = url.includes("gemini.google.com");

  if (isEnterprise) {
    envBadge.textContent = "Enterprise";
  } else if (isGeminiWeb) {
    envBadge.textContent = "Consumer Web";
  } else {
    envBadge.textContent = "Other Domain";
  }

  // 2. Query relevant cookie domains
  const targetDomains = [
    "google.com",
    ".google.com",
    "gemini.google.com",
    "business.gemini.google",
    "cloud.google.com",
    ".cloud.google.com",
    "vertexaisearch.cloud.google.com"
  ];

  const cookieMap = new Map();

  for (const domain of targetDomains) {
    try {
      const cookies = await chrome.cookies.getAll({ domain });
      for (const c of cookies) {
        cookieMap.set(c.name, c.value);
      }
    } catch (e) {
      console.warn("Failed to get cookies for domain:", domain, e);
    }
  }

  // Relevant keys for Gemini authentication
  const keyOrder = [
    "SID",
    "HSID",
    "SSID",
    "APISID",
    "SAPISID",
    "__Secure-1PSID",
    "__Secure-1PSIDTS",
    "__Secure-1PAPISID",
    "__Secure-3PSID",
    "__Secure-3PAPISID"
  ];

  const cookieParts = [];
  for (const k of keyOrder) {
    if (cookieMap.has(k)) {
      cookieParts.push(`${k}=${cookieMap.get(k)}`);
    }
  }

  const cookieString = cookieParts.join("; ");
  const sapisid = cookieMap.get("SAPISID") || "";

  // 3. Extract XSRF token (SNlM0e) and auth_user from active tab if possible
  let xsrfToken = "";
  let authUser = "";

  if (url) {
    const authMatch = url.match(/\/u\/(\d+)\//);
    if (authMatch) {
      authUser = authMatch[1];
    }
  }

  if (tab && tab.id && (isGeminiWeb || isEnterprise)) {
    try {
      const results = await chrome.scripting.executeScript({
        target: { tabId: tab.id },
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
        xsrfToken = results[0].result;
      }
    } catch (e) {
      console.warn("Scripting extraction error:", e);
    }
  }

  if (!sapisid && cookieParts.length === 0) {
    statusBox.className = "status error";
    statusBox.textContent = "No Google session cookies found. Please make sure you are signed in on gemini.google.com or vertexaisearch.cloud.google.com.";
    return;
  }

  statusBox.className = "status success";
  statusBox.textContent = `Found ${cookieParts.length} session cookies` + (sapisid ? " (SAPISID present)" : "") + (xsrfToken ? " (XSRF token found)" : "");

  const exportObj = {
    cookie: cookieString,
    sapisid: sapisid
  };

  if (authUser) {
    exportObj.auth_user = authUser;
  }
  if (xsrfToken) {
    exportObj.xsrf_token = xsrfToken;
  }

  currentJson = JSON.stringify(exportObj, null, 2);
  currentTxt = cookieString;
  output.value = currentJson;

  // Copy JSON
  copyJsonBtn.addEventListener("click", async () => {
    await navigator.clipboard.writeText(currentJson);
    copyJsonBtn.textContent = "Copied cookie.json!";
    setTimeout(() => { copyJsonBtn.textContent = "Copy as cookie.json"; }, 2000);
  });

  // Download JSON
  downloadJsonBtn.addEventListener("click", () => {
    const blob = new Blob([currentJson], { type: "application/json" });
    const dlUrl = URL.createObjectURL(blob);
    const a = document.createElement("a");
    a.href = dlUrl;
    a.download = "cookie.json";
    a.click();
    URL.revokeObjectURL(dlUrl);
  });

  // Copy TXT
  copyTxtBtn.addEventListener("click", async () => {
    await navigator.clipboard.writeText(currentTxt);
    copyTxtBtn.textContent = "Copied cookie.txt!";
    setTimeout(() => { copyTxtBtn.textContent = "Copy as single-line cookie.txt"; }, 2000);
  });
});
