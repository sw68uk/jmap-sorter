(() => {
  "use strict";

  let discoveredBaseURL = "";
  let discoveredSessionURL = "";
  let verifiedAPIKey = "";
  let verifiedAccounts = [];
  let selectedAccountID = "";

  const els = {
    err: document.getElementById("wiz-error"),
    info: document.getElementById("wiz-info"),
    obUser: document.getElementById("ob-user"),
    obPass: document.getElementById("ob-pass"),
    togglePass: document.getElementById("toggle-pass"),
    obBaseURL: document.getElementById("ob-baseurl"),
    btnDiscover: document.getElementById("btn-discover"),
    discoverResult: document.getElementById("discover-result"),
    btnStep2Next: document.getElementById("btn-step-2-next"),
    obSessionURL: document.getElementById("ob-session-url"),
    obAPIKey: document.getElementById("ob-apikey"),
    btnVerify: document.getElementById("btn-verify"),
    verifyResults: document.getElementById("verify-results"),
    btnStep3Next: document.getElementById("btn-step-3-next"),
    accountPicker: document.getElementById("account-picker"),
    btnFinish: document.getElementById("btn-finish"),
  };

  function showBanner(el, msg) {
    if (!msg) {
      el.textContent = "";
      el.classList.add("hidden");
      return;
    }
    el.textContent = msg;
    el.classList.remove("hidden");
  }

  function clearChildren(node) {
    while (node.firstChild) node.removeChild(node.firstChild);
  }

  function goToStep(step) {
    for (let i = 1; i <= 4; i++) {
      document.getElementById(`step-${i}`).classList.toggle("hidden", i !== step);
      const pill = document.getElementById(`pill-${i}`);
      pill.classList.toggle("active", i === step);
      pill.classList.toggle("done", i < step);
    }
    showBanner(els.err, "");
    showBanner(els.info, "");
  }

  function makeBadge(text, cls) {
    const span = document.createElement("span");
    span.className = `badge ${cls || ""}`;
    span.textContent = text;
    return span;
  }

  function renderAccountChecks(container, accounts, selectable) {
    clearChildren(container);
    accounts.forEach((acct) => {
      const card = document.createElement("div");
      card.className = "account-card";
      if (selectable && !acct.hasRequiredPermissions) {
        card.classList.add("disabled");
      }
      if (selectable && selectedAccountID === acct.id) {
        card.classList.add("selected");
      }

      const head = document.createElement("div");
      head.className = "account-head";

      if (selectable) {
        const radio = document.createElement("input");
        radio.type = "radio";
        radio.name = "selected-account";
        radio.value = acct.id;
        radio.checked = selectedAccountID === acct.id;
        radio.disabled = !acct.hasRequiredPermissions;
        radio.addEventListener("change", () => {
          selectedAccountID = acct.id;
          els.btnFinish.disabled = false;
          renderAccountChecks(container, accounts, true);
        });
        head.appendChild(radio);
      }

      const title = document.createElement("span");
      title.textContent = acct.name;
      head.appendChild(title);

      const idCode = document.createElement("code");
      idCode.textContent = acct.id;
      head.appendChild(idCode);

      head.appendChild(makeBadge(acct.isPersonal ? "自有账号" : "共享账号"));
      if (acct.archiveFound) {
        head.appendChild(makeBadge("Archive 已找到", "badge-ok"));
      } else {
        head.appendChild(makeBadge("未找到 Archive", "badge-warn"));
      }
      if (acct.inboxVisible) {
        head.appendChild(makeBadge("警告：可见 INBOX", "badge-warn"));
      } else {
        head.appendChild(makeBadge("未暴露 INBOX", "badge-ok"));
      }
      head.appendChild(
        makeBadge(acct.hasRequiredPermissions ? "权限满足" : "权限不足", acct.hasRequiredPermissions ? "badge-ok" : "badge-err")
      );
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

      if (selectable && acct.hasRequiredPermissions) {
        card.addEventListener("click", (e) => {
          if (e.target.tagName === "INPUT") return;
          selectedAccountID = acct.id;
          els.btnFinish.disabled = false;
          renderAccountChecks(container, accounts, true);
        });
      }
      container.appendChild(card);
    });
  }

  async function postJSON(path, body) {
    const resp = await fetch(path, {
      method: "POST",
      headers: { "Content-Type": "application/json" },
      body: JSON.stringify(body),
    });
    const data = await resp.json().catch(() => ({}));
    if (!resp.ok) {
      throw new Error(data.error || `请求失败 (${resp.status})`);
    }
    return data;
  }

  els.togglePass.addEventListener("click", () => {
    const isText = els.obPass.type === "text";
    els.obPass.type = isText ? "password" : "text";
    els.togglePass.textContent = isText ? "显示" : "隐藏";
  });

  document.getElementById("form-step-1").addEventListener("submit", async (e) => {
    e.preventDefault();
    showBanner(els.err, "");
    const btn = document.getElementById("btn-step-1");
    btn.disabled = true;
    try {
      const res = await postJSON("/api/onboarding/credentials", {
        username: els.obUser.value.trim(),
        password: els.obPass.value,
      });
      if (res.initialized) {
        window.location.assign("/");
        return;
      }
      goToStep(2);
      els.obBaseURL.focus();
    } catch (err) {
      showBanner(els.err, err.message);
    } finally {
      btn.disabled = false;
    }
  });

  els.btnDiscover.addEventListener("click", async () => {
    showBanner(els.err, "");
    showBanner(els.discoverResult, "");
    els.btnStep2Next.disabled = true;
    els.btnDiscover.disabled = true;
    try {
      const res = await postJSON("/api/setup/discover", { baseUrl: els.obBaseURL.value.trim() });
      discoveredBaseURL = res.baseUrl;
      discoveredSessionURL = res.sessionUrl;
      els.obSessionURL.value = discoveredSessionURL;
      showBanner(els.discoverResult, `${res.message}（${res.sessionUrl}）`);
      els.btnStep2Next.disabled = false;
    } catch (err) {
      showBanner(els.err, err.message);
    } finally {
      els.btnDiscover.disabled = false;
    }
  });

  els.btnStep2Next.addEventListener("click", () => {
    goToStep(3);
    els.obAPIKey.focus();
  });

  document.getElementById("btn-step-3-back").addEventListener("click", () => goToStep(2));

  els.btnVerify.addEventListener("click", async () => {
    showBanner(els.err, "");
    showBanner(els.info, "");
    els.btnStep3Next.disabled = true;
    els.btnVerify.disabled = true;
    try {
      const key = els.obAPIKey.value.trim();
      const res = await postJSON("/api/setup/verify", {
        sessionUrl: discoveredSessionURL,
        apiKey: key,
      });
      verifiedAPIKey = key;
      verifiedAccounts = res.accounts || [];
      renderAccountChecks(els.verifyResults, verifiedAccounts, false);
      if (res.ok) {
        showBanner(els.info, res.message);
        els.btnStep3Next.disabled = false;
      } else {
        showBanner(els.err, res.message);
      }
    } catch (err) {
      clearChildren(els.verifyResults);
      showBanner(els.err, err.message);
    } finally {
      els.btnVerify.disabled = false;
    }
  });

  els.btnStep3Next.addEventListener("click", () => {
    const valid = verifiedAccounts.filter((a) => a.hasRequiredPermissions);
    if (!selectedAccountID && valid.length === 1) {
      selectedAccountID = valid[0].id;
    }
    els.btnFinish.disabled = !selectedAccountID;
    renderAccountChecks(els.accountPicker, verifiedAccounts, true);
    goToStep(4);
  });

  document.getElementById("btn-step-4-back").addEventListener("click", () => goToStep(3));

  els.btnFinish.addEventListener("click", async () => {
    showBanner(els.err, "");
    const chosen = verifiedAccounts.find((a) => a.id === selectedAccountID);
    if (!chosen) {
      showBanner(els.err, "请先选择一个可用账号");
      return;
    }
    els.btnFinish.disabled = true;
    try {
      await postJSON("/api/onboarding/complete", {
        baseUrl: discoveredBaseURL,
        sessionUrl: discoveredSessionURL,
        apiKey: verifiedAPIKey,
        accountId: chosen.id,
        accountName: chosen.name,
        allowedTargets: [],
        scanInterval: "5m",
        jmapEventSource: true,
        eventSourceDebounce: "3s",
        batchSize: null,
        batchPauseMs: 50,
        dryRun: false,
      });
      window.location.assign("/");
    } catch (err) {
      showBanner(els.err, err.message);
      els.btnFinish.disabled = false;
    }
  });

  async function init() {
    try {
      const resp = await fetch("/api/onboarding/state");
      const data = await resp.json();
      if (data.initialized) {
        window.location.assign("/");
        return;
      }
      if (data.step1Done) {
        goToStep(2);
        return;
      }
      els.obUser.value = data.username || "";
      if (data.password) {
        els.obPass.value = data.password;
      }
    } catch {
      showBanner(els.err, "无法加载初始化状态，请刷新重试");
    }
  }

  init();
})();
