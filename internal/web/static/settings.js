(() => {
  "use strict";

  let selectedAccountID = "";
  let selectedAccountName = "";
  let probedAccounts = [];

  const els = {
    curUser: document.getElementById("current-user"),
    msg: document.getElementById("set-msg"),
    err: document.getElementById("set-err"),
    credCur: document.getElementById("cred-cur"),
    credUser: document.getElementById("cred-user"),
    credNew: document.getElementById("cred-new"),
    setBase: document.getElementById("set-base"),
    setSession: document.getElementById("set-session"),
    setAPIKey: document.getElementById("set-apikey"),
    apiKeyHint: document.getElementById("apikey-hint"),
    verifyMsg: document.getElementById("verify-msg"),
    accounts: document.getElementById("set-accounts"),
    setAllowed: document.getElementById("set-allowed"),
    setInterval: document.getElementById("set-interval"),
    setDebounce: document.getElementById("set-debounce"),
    setBatch: document.getElementById("set-batch"),
    setPause: document.getElementById("set-pause"),
    setES: document.getElementById("set-es"),
    setDryRun: document.getElementById("set-dryrun"),
  };

  function showBanner(el, text) {
    if (!text) {
      el.textContent = "";
      el.classList.add("hidden");
      return;
    }
    el.textContent = text;
    el.classList.remove("hidden");
  }

  function clearChildren(node) {
    while (node.firstChild) node.removeChild(node.firstChild);
  }

  function makeBadge(text, cls) {
    const span = document.createElement("span");
    span.className = `badge ${cls || ""}`;
    span.textContent = text;
    return span;
  }

  async function apiFetch(path, options) {
    const resp = await fetch(path, options);
    if (resp.status === 401) {
      window.location.assign("/login");
      throw new Error("unauthorized");
    }
    const data = await resp.json().catch(() => ({}));
    if (!resp.ok) {
      throw new Error(data.error || `请求失败 (${resp.status})`);
    }
    return data;
  }

  function renderAccounts() {
    clearChildren(els.accounts);
    if (!probedAccounts.length) {
      const p = document.createElement("div");
      p.className = "hint";
      p.textContent = selectedAccountID
        ? `当前管理账号：${selectedAccountName || selectedAccountID}（${selectedAccountID}）。点击「验证权限并刷新账号列表」可切换账号。`
        : "尚未选择管理账号";
      els.accounts.appendChild(p);
      return;
    }

    probedAccounts.forEach((acct) => {
      const card = document.createElement("div");
      card.className = "account-card";
      if (!acct.hasRequiredPermissions) card.classList.add("disabled");
      if (acct.id === selectedAccountID) card.classList.add("selected");

      const head = document.createElement("div");
      head.className = "account-head";

      const radio = document.createElement("input");
      radio.type = "radio";
      radio.name = "acct";
      radio.checked = acct.id === selectedAccountID;
      radio.disabled = !acct.hasRequiredPermissions;
      radio.addEventListener("change", () => {
        selectedAccountID = acct.id;
        selectedAccountName = acct.name;
        renderAccounts();
      });
      head.appendChild(radio);

      const name = document.createElement("span");
      name.textContent = acct.name;
      head.appendChild(name);

      const idCode = document.createElement("code");
      idCode.textContent = acct.id;
      head.appendChild(idCode);

      head.appendChild(makeBadge(acct.inboxVisible ? "警告：可见 INBOX" : "未暴露 INBOX", acct.inboxVisible ? "badge-warn" : "badge-ok"));
      head.appendChild(makeBadge(acct.hasRequiredPermissions ? "权限满足" : "权限不足", acct.hasRequiredPermissions ? "badge-ok" : "badge-err"));
      card.appendChild(head);

      const ul = document.createElement("ul");
      ul.className = "check-list";
      (acct.checks || []).forEach((chk) => {
        const li = document.createElement("li");
        li.className = "check-item";
        const cls = chk.status === "pass" ? "badge-ok" : chk.status === "warn" ? "badge-warn" : "badge-err";
        const label = chk.status === "pass" ? "通过" : chk.status === "warn" ? "提示" : "缺失";
        li.appendChild(makeBadge(label, cls));
        const method = document.createElement("code");
        method.textContent = chk.method;
        li.appendChild(method);
        const detail = document.createElement("span");
        detail.textContent = chk.detail;
        li.appendChild(detail);
        ul.appendChild(li);
      });
      card.appendChild(ul);

      if (acct.hasRequiredPermissions) {
        card.addEventListener("click", (e) => {
          if (e.target.tagName === "INPUT") return;
          selectedAccountID = acct.id;
          selectedAccountName = acct.name;
          renderAccounts();
        });
      }
      els.accounts.appendChild(card);
    });
  }

  async function loadSettings() {
    try {
      const data = await apiFetch("/api/settings");
      els.curUser.textContent = data.username || "";
      els.credUser.placeholder = data.username || "";
      els.setBase.value = data.baseUrl || "";
      els.setSession.value = data.sessionUrl || "";
      els.apiKeyHint.textContent = data.hasApiKey
        ? `当前已加密保存密钥：${data.apiKeyHint}（AES-256-GCM）`
        : "尚未配置 API Key";
      selectedAccountID = data.accountId || "";
      selectedAccountName = data.accountName || "";
      els.setAllowed.value = (data.allowedTargets || []).join(",");
      els.setInterval.value = data.scanInterval || "5m";
      els.setDebounce.value = data.eventSourceDebounce || "3s";
      els.setBatch.value = data.batchSize ? String(data.batchSize) : "";
      els.setPause.value = String(data.batchPauseMs ?? 50);
      els.setES.checked = Boolean(data.jmapEventSource);
      els.setDryRun.checked = Boolean(data.dryRun);
      renderAccounts();
    } catch (err) {
      if (err.message !== "unauthorized") showBanner(els.err, err.message);
    }
  }

  document.getElementById("cred-form").addEventListener("submit", async (e) => {
    e.preventDefault();
    showBanner(els.err, "");
    showBanner(els.msg, "");
    try {
      const res = await apiFetch("/api/settings/credentials", {
        method: "PUT",
        headers: { "Content-Type": "application/json" },
        body: JSON.stringify({
          currentPassword: els.credCur.value,
          newUsername: els.credUser.value.trim(),
          newPassword: els.credNew.value,
        }),
      });
      els.curUser.textContent = res.username;
      els.credUser.placeholder = res.username;
      els.credCur.value = "";
      els.credUser.value = "";
      els.credNew.value = "";
      showBanner(els.msg, "管理员凭据已更新（其他登录会话已自动吊销）");
    } catch (err) {
      showBanner(els.err, err.message);
    }
  });

  document.getElementById("btn-discover").addEventListener("click", async () => {
    showBanner(els.err, "");
    showBanner(els.msg, "");
    try {
      const res = await apiFetch("/api/setup/discover", {
        method: "POST",
        headers: { "Content-Type": "application/json" },
        body: JSON.stringify({ baseUrl: els.setBase.value.trim() }),
      });
      els.setBase.value = res.baseUrl;
      els.setSession.value = res.sessionUrl;
      showBanner(els.msg, res.message);
    } catch (err) {
      showBanner(els.err, err.message);
    }
  });

  document.getElementById("btn-verify").addEventListener("click", async () => {
    showBanner(els.err, "");
    showBanner(els.msg, "");
    els.verifyMsg.textContent = "正在验证权限...";
    try {
      const res = await apiFetch("/api/setup/verify", {
        method: "POST",
        headers: { "Content-Type": "application/json" },
        body: JSON.stringify({
          sessionUrl: els.setSession.value.trim(),
          apiKey: els.setAPIKey.value.trim(),
        }),
      });
      probedAccounts = res.accounts || [];
      els.verifyMsg.textContent = res.message;
      renderAccounts();
      if (!res.ok) showBanner(els.err, res.message);
    } catch (err) {
      els.verifyMsg.textContent = "";
      showBanner(els.err, err.message);
    }
  });

  document.getElementById("btn-save-settings").addEventListener("click", async () => {
    showBanner(els.err, "");
    showBanner(els.msg, "");
    const rawBatch = els.setBatch.value.trim();
    let batchSize = null;
    if (rawBatch !== "") {
      const n = Number.parseInt(rawBatch, 10);
      if (!Number.isFinite(n) || n <= 0) {
        showBanner(els.err, "BATCH_SIZE 必须是正整数或留空");
        return;
      }
      batchSize = n;
    }
    const pauseMs = Number.parseInt(els.setPause.value.trim() || "0", 10);
    if (!Number.isFinite(pauseMs) || pauseMs < 0) {
      showBanner(els.err, "BATCH_PAUSE_MS 必须是非负整数");
      return;
    }
    const allowedTargets = els.setAllowed.value
      .split(",")
      .map((s) => s.trim())
      .filter(Boolean);

    try {
      const res = await apiFetch("/api/settings", {
        method: "PUT",
        headers: { "Content-Type": "application/json" },
        body: JSON.stringify({
          baseUrl: els.setBase.value.trim(),
          sessionUrl: els.setSession.value.trim(),
          apiKey: els.setAPIKey.value.trim(),
          accountId: selectedAccountID,
          accountName: selectedAccountName,
          allowedTargets,
          scanInterval: els.setInterval.value.trim(),
          jmapEventSource: els.setES.checked,
          eventSourceDebounce: els.setDebounce.value.trim(),
          batchSize,
          batchPauseMs: pauseMs,
          dryRun: els.setDryRun.checked,
        }),
      });
      els.setAPIKey.value = "";
      els.apiKeyHint.textContent = `当前已加密保存密钥：${res.apiKeyHint}（AES-256-GCM）`;
      showBanner(els.msg, "设置已保存并生效");
    } catch (err) {
      showBanner(els.err, err.message);
    }
  });

  document.getElementById("logout-btn").addEventListener("click", async () => {
    try {
      await fetch("/api/logout", { method: "POST" });
    } finally {
      window.location.assign("/login");
    }
  });

  loadSettings();
})();
