(() => {
  "use strict";

  const MODE_LABELS = {
    domain_and_subdomains: "主域及子域名",
    exact: "精确邮箱",
    domain: "仅主域名",
    subdomain: "仅子域名",
  };

  const RESULT_LABELS = {
    moved: "已移动",
    would_move: "拟移动 (Dry-run)",
    created_mailbox: "已建文件夹",
    would_create_mailbox: "拟建文件夹 (Dry-run)",
    failed: "失败",
  };

  let rulesState = [];
  let pollTimer = null;
  let editingIndex = -1;

  const els = {
    currentUser: document.getElementById("current-user"),
    logoutBtn: document.getElementById("logout-btn"),
    globalMsg: document.getElementById("global-msg"),
    batchHint: document.getElementById("batch-hint"),
    errorBanner: document.getElementById("error-banner"),
    runBadge: document.getElementById("run-badge"),
    stConnected: document.getElementById("st-connected"),
    stEventSource: document.getElementById("st-eventsource"),
    stArchive: document.getElementById("st-archive"),
    stBatch: document.getElementById("st-batch"),
    stLastScan: document.getElementById("st-last-scan"),
    stNextScan: document.getElementById("st-next-scan"),
    stProgress: document.getElementById("st-progress"),
    stRevision: document.getElementById("st-revision"),
    stLastResult: document.getElementById("st-last-result"),
    reorgScope: document.getElementById("reorg-scope"),
    whitelistNote: document.getElementById("whitelist-note"),
    ruleForm: document.getElementById("rule-form"),
    ruleId: document.getElementById("rule-id"),
    ruleName: document.getElementById("rule-name"),
    ruleMode: document.getElementById("rule-mode"),
    rulePattern: document.getElementById("rule-pattern"),
    ruleTarget: document.getElementById("rule-target"),
    ruleEnabled: document.getElementById("rule-enabled"),
    ruleSubmit: document.getElementById("rule-submit"),
    ruleCancel: document.getElementById("rule-cancel"),
    matchPreview: document.getElementById("match-preview"),
    rulesTbody: document.getElementById("rules-tbody"),
    historyTbody: document.getElementById("history-tbody"),
  };

  function showMsg(el, text) {
    if (!text) {
      el.classList.add("hidden");
      el.textContent = "";
      return;
    }
    el.textContent = text;
    el.classList.remove("hidden");
  }

  function formatTime(iso) {
    if (!iso || iso.startsWith("0001-")) {
      return "-";
    }
    const d = new Date(iso);
    if (Number.isNaN(d.getTime())) {
      return "-";
    }
    return d.toLocaleString();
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

  function updateMatchPreview() {
    const mode = els.ruleMode.value;
    const raw = (els.rulePattern.value || "example.com").trim().toLowerCase();
    const base = raw.startsWith("*.") ? raw.slice(2) : raw;
    if (mode === "exact") {
      els.rulePattern.placeholder = "例如：noreply@github.com";
      els.matchPreview.textContent = `仅精确匹配发件人：${raw.includes("@") ? raw : "user@example.com"}`;
    } else if (mode === "domain") {
      els.rulePattern.placeholder = "例如：github.com";
      els.matchPreview.textContent = `仅匹配主域 @${base}（不匹配 @mail.${base}）`;
    } else if (mode === "subdomain") {
      els.rulePattern.placeholder = "例如：*.github.com";
      els.matchPreview.textContent = `匹配 @mail.${base}、@a.b.${base}（不匹配裸域 @${base}）`;
    } else {
      els.rulePattern.placeholder = "例如：github.com";
      els.matchPreview.textContent = `同时匹配 @${base}、@mail.${base}、@a.b.${base}`;
    }
  }

  function clearChildren(node) {
    while (node.firstChild) {
      node.removeChild(node.firstChild);
    }
  }

  function makeCell(text, cls) {
    const td = document.createElement("td");
    if (cls) td.className = cls;
    td.textContent = text;
    return td;
  }

  function renderStatus(st) {
    els.currentUser.textContent = st.username || "";
    els.stConnected.textContent = st.connected ? "已连接" : "未连接";
    els.stEventSource.textContent = st.eventSourceStatus || "-";
    els.stArchive.textContent = st.archiveName ? `${st.archiveName} (${st.archiveId})` : "-";

    const maxLabel = st.serverMaxBatch > 0 ? st.serverMaxBatch : "未声明";
    const srcLabel = st.batchSizeConfigured ? "显式配置" : "自动";
    els.stBatch.textContent = `${st.effectiveBatchSize}（${srcLabel} / 服务端上限 ${maxLabel}）`;

    els.stLastScan.textContent = st.lastScanAt && !st.lastScanAt.startsWith("0001-")
      ? `${formatTime(st.lastScanAt)} (${st.lastScanDurationMs}ms)`
      : "-";
    els.stNextScan.textContent = formatTime(st.nextScanAt);

    const p = st.progress || {};
    const curFolder = p.currentFolder ? ` [${p.currentFolder}]` : "";
    const skipText = p.skippedSame ? ` / 跳过同目录 ${p.skippedSame}` : "";
    els.stProgress.textContent = `扫 ${p.scanned || 0} / 中 ${p.matched || 0} / 移 ${p.moved || 0} / 拟 ${p.wouldMove || 0}${skipText} / 错 ${p.failed || 0}${curFolder}`;
    els.stRevision.textContent = `v${st.rulesRevision}${st.needsFullScan ? "（待全量）" : ""}`;
    els.stLastResult.textContent = st.lastResult || "";

    renderReorgScopeOptions(st.archiveFolders || []);

    if (st.running) {
      const modeLabel = st.runMode === "reorganize"
        ? `重整${st.runSourcePath ? " " + st.runSourcePath : "全部"}`
        : st.runMode;
      els.runBadge.textContent = st.runDryRun ? `Dry-run 运行中 (${modeLabel})` : `运行中 (${modeLabel})`;
      els.runBadge.className = "badge badge-warn";
    } else if (st.globalDryRun) {
      els.runBadge.textContent = "全局 Dry-run";
      els.runBadge.className = "badge badge-warn";
    } else {
      els.runBadge.textContent = "空闲";
      els.runBadge.className = "badge badge-ok";
    }

    if (st.showBatchSizeHint) {
      showMsg(
        els.batchHint,
        `优化建议：当前显式配置 BATCH_SIZE=${st.configuredBatchSize}，低于服务端支持的上限 ${st.serverMaxBatch}。取消显式配置或提高 BATCH_SIZE（最高 ${st.serverMaxBatch}）可减少大 Archive 扫描往返次数。`
      );
    } else {
      showMsg(els.batchHint, "");
    }

    showMsg(els.errorBanner, st.lastError || "");

    if (st.allowedTargets && st.allowedTargets.length > 0) {
      els.whitelistNote.textContent = `白名单：${st.allowedTargets.map((t) => "Archive/" + t).join(", ")}`;
    } else {
      els.whitelistNote.textContent = "白名单：允许任意合法多级 Archive/<子文件夹>";
    }

    scheduleNextPoll(st.running);
  }

  function renderReorgScopeOptions(folders) {
    const prev = els.reorgScope.value;
    const expected = [""].concat(folders);
    const existing = Array.from(els.reorgScope.options).map((o) => o.value);
    if (existing.length === expected.length && existing.every((v, i) => v === expected[i])) {
      return;
    }
    clearChildren(els.reorgScope);
    const allOpt = document.createElement("option");
    allOpt.value = "";
    allOpt.textContent = "全部 Archive（含所有子文件夹）";
    els.reorgScope.appendChild(allOpt);
    folders.forEach((p) => {
      const opt = document.createElement("option");
      opt.value = p;
      opt.textContent = p === "Archive" ? "Archive（根目录及全部子文件夹）" : `${p}（含其子文件夹）`;
      els.reorgScope.appendChild(opt);
    });
    if (expected.includes(prev)) {
      els.reorgScope.value = prev;
    }
  }

  function renderRules() {
    clearChildren(els.rulesTbody);
    if (!rulesState.length) {
      const tr = document.createElement("tr");
      const td = makeCell("暂无规则，请先添加一条分类规则", "empty");
      td.colSpan = 7;
      tr.appendChild(td);
      els.rulesTbody.appendChild(tr);
      return;
    }

    rulesState.forEach((rule, idx) => {
      const tr = document.createElement("tr");
      tr.appendChild(makeCell(String(idx + 1)));

      const statusTd = document.createElement("td");
      const badge = document.createElement("span");
      badge.className = rule.enabled ? "badge badge-ok" : "badge";
      badge.textContent = rule.enabled ? "启用" : "停用";
      statusTd.appendChild(badge);
      tr.appendChild(statusTd);

      tr.appendChild(makeCell(rule.name || "-"));
      tr.appendChild(makeCell(MODE_LABELS[rule.matchMode] || rule.matchMode));

      const patTd = document.createElement("td");
      const patCode = document.createElement("code");
      patCode.textContent = rule.pattern;
      patTd.appendChild(patCode);
      tr.appendChild(patTd);

      const tgtTd = document.createElement("td");
      const tgtCode = document.createElement("code");
      tgtCode.textContent = rule.target;
      tgtTd.appendChild(tgtCode);
      tr.appendChild(tgtTd);

      const actTd = document.createElement("td");
      const actWrap = document.createElement("div");
      actWrap.className = "row-actions";

      const upBtn = document.createElement("button");
      upBtn.type = "button";
      upBtn.className = "btn-sm";
      upBtn.textContent = "↑";
      upBtn.title = "上移";
      upBtn.disabled = idx === 0;
      upBtn.addEventListener("click", () => moveRule(idx, -1));

      const downBtn = document.createElement("button");
      downBtn.type = "button";
      downBtn.className = "btn-sm";
      downBtn.textContent = "↓";
      downBtn.title = "下移";
      downBtn.disabled = idx === rulesState.length - 1;
      downBtn.addEventListener("click", () => moveRule(idx, 1));

      const toggleBtn = document.createElement("button");
      toggleBtn.type = "button";
      toggleBtn.className = "btn-sm";
      toggleBtn.textContent = rule.enabled ? "停用" : "启用";
      toggleBtn.addEventListener("click", () => toggleRule(idx));

      const editBtn = document.createElement("button");
      editBtn.type = "button";
      editBtn.className = "btn-sm";
      editBtn.textContent = "编辑";
      editBtn.addEventListener("click", () => startEdit(idx));

      const delBtn = document.createElement("button");
      delBtn.type = "button";
      delBtn.className = "btn-sm btn-danger";
      delBtn.textContent = "删除";
      delBtn.addEventListener("click", () => deleteRule(idx));

      actWrap.append(upBtn, downBtn, toggleBtn, editBtn, delBtn);
      actTd.appendChild(actWrap);
      tr.appendChild(actTd);

      els.rulesTbody.appendChild(tr);
    });
  }

  function renderHistory(entries) {
    clearChildren(els.historyTbody);
    if (!entries || !entries.length) {
      const tr = document.createElement("tr");
      const td = makeCell("暂无分类记录", "empty");
      td.colSpan = 5;
      tr.appendChild(td);
      els.historyTbody.appendChild(tr);
      return;
    }

    entries.forEach((entry) => {
      const tr = document.createElement("tr");
      tr.appendChild(makeCell(formatTime(entry.timestamp)));

      const resTd = document.createElement("td");
      const badge = document.createElement("span");
      const label = RESULT_LABELS[entry.result] || entry.result;
      badge.textContent = entry.error ? `${label}: ${entry.error}` : label;
      if (entry.result === "failed") badge.className = "badge badge-err";
      else if (entry.dryRun) badge.className = "badge badge-warn";
      else badge.className = "badge badge-ok";
      resTd.appendChild(badge);
      tr.appendChild(resTd);

      const ruleText = entry.ruleName
        ? `${entry.ruleName} (${entry.pattern})`
        : entry.pattern;
      tr.appendChild(makeCell(ruleText));

      const fromTd = document.createElement("td");
      const fromCode = document.createElement("code");
      fromCode.textContent = entry.from || "-";
      fromTd.appendChild(fromCode);
      tr.appendChild(fromTd);

      const tgtTd = document.createElement("td");
      const tgtCode = document.createElement("code");
      if (entry.source && entry.target && entry.source !== entry.target) {
        tgtCode.textContent = `${entry.source} → ${entry.target}`;
      } else {
        tgtCode.textContent = entry.target || "-";
      }
      tgtTd.appendChild(tgtCode);
      tr.appendChild(tgtTd);

      els.historyTbody.appendChild(tr);
    });
  }

  function resetForm() {
    editingIndex = -1;
    els.ruleId.value = "";
    els.ruleName.value = "";
    els.ruleMode.value = "domain_and_subdomains";
    els.rulePattern.value = "";
    els.ruleTarget.value = "";
    els.ruleEnabled.checked = true;
    els.ruleSubmit.textContent = "添加并保存";
    els.ruleCancel.classList.add("hidden");
    updateMatchPreview();
  }

  function startEdit(idx) {
    const r = rulesState[idx];
    editingIndex = idx;
    els.ruleId.value = r.id;
    els.ruleName.value = r.name || "";
    els.ruleMode.value = r.matchMode || "domain_and_subdomains";
    els.rulePattern.value = r.pattern || "";
    els.ruleTarget.value = r.target || "";
    els.ruleEnabled.checked = Boolean(r.enabled);
    els.ruleSubmit.textContent = "保存修改";
    els.ruleCancel.classList.remove("hidden");
    updateMatchPreview();
    els.rulePattern.focus();
  }

  async function persistRules(nextRules, note) {
    showMsg(els.errorBanner, "");
    try {
      const data = await apiFetch("/api/rules", {
        method: "PUT",
        headers: { "Content-Type": "application/json" },
        body: JSON.stringify({ rules: nextRules }),
      });
      rulesState = data.rules || [];
      renderRules();
      resetForm();
      if (data.restarted) {
        showMsg(els.globalMsg, `${note || "规则已保存"}（已中止旧扫描并重启 Archive 根目录扫描；如需把旧子文件夹如 Archive/Bank 中的邮件按新规则细分，请点击“按新规则重整已分类目录”）`);
      } else {
        showMsg(els.globalMsg, note || "规则未发生变化");
      }
      await refreshAll();
    } catch (err) {
      showMsg(els.errorBanner, err.message);
    }
  }

  function moveRule(idx, delta) {
    const target = idx + delta;
    if (target < 0 || target >= rulesState.length) return;
    const copy = rulesState.slice();
    const item = copy[idx];
    copy[idx] = copy[target];
    copy[target] = item;
    persistRules(copy, "规则顺序已更新");
  }

  function toggleRule(idx) {
    const copy = rulesState.map((r, i) => (i === idx ? { ...r, enabled: !r.enabled } : { ...r }));
    persistRules(copy, copy[idx].enabled ? "规则已启用" : "规则已停用");
  }

  function deleteRule(idx) {
    const copy = rulesState.filter((_, i) => i !== idx);
    persistRules(copy, "规则已删除");
  }

  async function triggerScan(mode, dryRun, sourcePath) {
    showMsg(els.errorBanner, "");
    try {
      const payload = { mode, dryRun };
      if (sourcePath) payload.sourcePath = sourcePath;
      const data = await apiFetch("/api/scan", {
        method: "POST",
        headers: { "Content-Type": "application/json" },
        body: JSON.stringify(payload),
      });
      const modeName = mode === "reorganize"
        ? `重整${sourcePath ? " " + sourcePath : "全部目录"}`
        : mode === "full" ? "全量" : "增量";
      const label = `${modeName}${dryRun ? " Dry-run" : ""}`;
      showMsg(els.globalMsg, data.started ? `已启动${label}` : `当前有扫描在运行，已合并排队${label}`);
      await refreshAll();
    } catch (err) {
      showMsg(els.errorBanner, err.message);
    }
  }

  async function refreshAll() {
    try {
      const [status, history] = await Promise.all([
        apiFetch("/api/status"),
        apiFetch("/api/history"),
      ]);
      renderStatus(status);
      renderHistory(history.entries);
    } catch {
      // handled in apiFetch / next poll
    }
  }

  async function loadInitial() {
    try {
      const [status, rulesData, history] = await Promise.all([
        apiFetch("/api/status"),
        apiFetch("/api/rules"),
        apiFetch("/api/history"),
      ]);
      rulesState = rulesData.rules || [];
      renderRules();
      renderStatus(status);
      renderHistory(history.entries);
    } catch (err) {
      if (err.message !== "unauthorized") {
        showMsg(els.errorBanner, err.message);
      }
    }
  }

  function scheduleNextPoll(running) {
    if (pollTimer) clearTimeout(pollTimer);
    if (document.hidden) return;
    pollTimer = setTimeout(refreshAll, running ? 1500 : 10000);
  }

  document.addEventListener("visibilitychange", () => {
    if (!document.hidden) refreshAll();
  });

  els.ruleMode.addEventListener("change", updateMatchPreview);
  els.rulePattern.addEventListener("input", updateMatchPreview);
  els.ruleCancel.addEventListener("click", resetForm);

  els.ruleForm.addEventListener("submit", (e) => {
    e.preventDefault();
    const entry = {
      id: els.ruleId.value.trim(),
      name: els.ruleName.value.trim(),
      matchMode: els.ruleMode.value,
      pattern: els.rulePattern.value.trim(),
      target: els.ruleTarget.value.trim(),
      enabled: els.ruleEnabled.checked,
    };
    const copy = rulesState.slice();
    if (editingIndex >= 0) {
      copy[editingIndex] = entry;
      persistRules(copy, "规则已更新");
    } else {
      copy.push(entry);
      persistRules(copy, "规则已添加");
    }
  });

  document.getElementById("btn-scan-auto").addEventListener("click", () => triggerScan("auto", false));
  document.getElementById("btn-scan-auto-dry").addEventListener("click", () => triggerScan("auto", true));
  document.getElementById("btn-scan-full").addEventListener("click", () => triggerScan("full", false));
  document.getElementById("btn-scan-full-dry").addEventListener("click", () => triggerScan("full", true));
  document.getElementById("btn-reorg").addEventListener("click", () => triggerScan("reorganize", false, els.reorgScope.value));
  document.getElementById("btn-reorg-dry").addEventListener("click", () => triggerScan("reorganize", true, els.reorgScope.value));

  els.logoutBtn.addEventListener("click", async () => {
    try {
      await fetch("/api/logout", { method: "POST" });
    } finally {
      window.location.assign("/login");
    }
  });

  updateMatchPreview();
  loadInitial();
})();
