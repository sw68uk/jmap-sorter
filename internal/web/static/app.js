(() => {
  "use strict";

  const NEW_FOLDER_OPTION = "__new__";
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
  let writableFolders = [];
  let folderDetails = [];
  let ownerApiKeyMemory = "";
  let monitoringEnabled = false;
  let enabledRuleCount = 0;
  let pollTimer = null;
  let editingIndex = -1;

  const els = {
    currentUser: document.getElementById("current-user"),
    logoutBtn: document.getElementById("logout-btn"),
    globalMsg: document.getElementById("global-msg"),
    batchHint: document.getElementById("batch-hint"),
    bulkMoveHint: document.getElementById("bulk-move-hint"),
    errorBanner: document.getElementById("error-banner"),
    monitorBadge: document.getElementById("monitor-badge"),
    monitorToggle: document.getElementById("btn-monitor-toggle"),
    runBadge: document.getElementById("run-badge"),
    stAccount: document.getElementById("st-account"),
    stConnected: document.getElementById("st-connected"),
    stEventSource: document.getElementById("st-eventsource"),
    stArchive: document.getElementById("st-archive"),
    stBatch: document.getElementById("st-batch"),
    stLastScan: document.getElementById("st-last-scan"),
    stNextScan: document.getElementById("st-next-scan"),
    stProgress: document.getElementById("st-progress"),
    stRevision: document.getElementById("st-revision"),
    stLastResult: document.getElementById("st-last-result"),
    emptyRulesWarn: document.getElementById("empty-rules-warn"),
    rulesLockBanner: document.getElementById("rules-lock-banner"),
    reorgScope: document.getElementById("reorg-scope"),
    reorgRecursive: document.getElementById("reorg-recursive"),
    whitelistNote: document.getElementById("whitelist-note"),
    ruleForm: document.getElementById("rule-form"),
    ruleId: document.getElementById("rule-id"),
    ruleName: document.getElementById("rule-name"),
    ruleMode: document.getElementById("rule-mode"),
    rulePattern: document.getElementById("rule-pattern"),
    ruleTarget: document.getElementById("rule-target"),
    btnRefreshFolders: document.getElementById("btn-refresh-folders"),
    ruleEnabled: document.getElementById("rule-enabled"),
    ruleSubmit: document.getElementById("rule-submit"),
    ruleCancel: document.getElementById("rule-cancel"),
    matchPreview: document.getElementById("match-preview"),
    rulesTbody: document.getElementById("rules-tbody"),
    historyTbody: document.getElementById("history-tbody"),
    newFolderBox: document.getElementById("new-folder-box"),
    newFolderPath: document.getElementById("new-folder-path"),
    ownerKeyWrap: document.getElementById("owner-key-wrap"),
    ownerApiKey: document.getElementById("owner-api-key"),
    ownerKeySavedRow: document.getElementById("owner-key-saved-row"),
    btnClearOwnerKey: document.getElementById("btn-clear-owner-key"),
    shareePrincipal: document.getElementById("sharee-principal"),
    scanButtons: [
      document.getElementById("btn-scan-auto"),
      document.getElementById("btn-scan-auto-dry"),
      document.getElementById("btn-scan-full"),
      document.getElementById("btn-scan-full-dry"),
      document.getElementById("btn-reorg"),
      document.getElementById("btn-reorg-dry"),
    ],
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
    if (!iso || iso.startsWith("0001-")) return "-";
    const d = new Date(iso);
    if (Number.isNaN(d.getTime())) return "-";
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
    while (node.firstChild) node.removeChild(node.firstChild);
  }

  function makeCell(text, cls, label) {
    const td = document.createElement("td");
    if (cls) td.className = cls;
    if (label) td.setAttribute("data-label", label);
    td.textContent = text;
    return td;
  }

  function applyControlLocks() {
    const hasRules = enabledRuleCount > 0;

    els.emptyRulesWarn.classList.toggle("hidden", hasRules);
    els.rulesLockBanner.classList.toggle("hidden", !monitoringEnabled);

    els.scanButtons.forEach((btn) => {
      btn.disabled = !hasRules;
    });

    if (monitoringEnabled) {
      els.monitorBadge.textContent = "监控运行中";
      els.monitorBadge.className = "badge badge-ok";
      els.monitorToggle.textContent = "停止监控与轮询";
      els.monitorToggle.className = "btn-stop";
      els.monitorToggle.disabled = false;
    } else {
      els.monitorBadge.textContent = "监控已停止";
      els.monitorBadge.className = "badge";
      els.monitorToggle.textContent = "开始监控与轮询";
      els.monitorToggle.className = "btn-primary";
      els.monitorToggle.disabled = !hasRules;
    }

    const lockRules = monitoringEnabled;
    els.ruleName.disabled = lockRules;
    els.ruleMode.disabled = lockRules;
    els.rulePattern.disabled = lockRules;
    els.ruleTarget.disabled = lockRules;
    els.ruleEnabled.disabled = lockRules;
    els.newFolderPath.disabled = lockRules;
    els.ownerApiKey.disabled = lockRules;
    els.shareePrincipal.disabled = lockRules;
    els.btnClearOwnerKey.disabled = lockRules;
    els.ruleSubmit.disabled = lockRules;
    els.ruleCancel.disabled = lockRules;
    updateNewFolderBox();
  }

  function updateNewFolderBox() {
    const isCreating = els.ruleTarget.value === NEW_FOLDER_OPTION;
    els.newFolderBox.classList.toggle("hidden", !isCreating);
    els.newFolderPath.required = isCreating;
    const hasKey = Boolean(ownerApiKeyMemory);
    els.ownerKeyWrap.classList.toggle("hidden", hasKey);
    els.ownerKeySavedRow.classList.toggle("hidden", !hasKey);
  }

  function renderFolderSelectors() {
    const prev = els.ruleTarget.value;
    clearChildren(els.ruleTarget);

    writableFolders.forEach((fullPath) => {
      const opt = document.createElement("option");
      opt.value = fullPath;
      opt.textContent = fullPath;
      els.ruleTarget.appendChild(opt);
    });

    const newOpt = document.createElement("option");
    newOpt.value = NEW_FOLDER_OPTION;
    newOpt.textContent = "+ 新建并共享子目录...";
    els.ruleTarget.appendChild(newOpt);

    if (prev === NEW_FOLDER_OPTION || writableFolders.includes(prev)) {
      els.ruleTarget.value = prev;
    } else if (writableFolders.length > 0) {
      els.ruleTarget.value = writableFolders[0];
    } else {
      els.ruleTarget.value = NEW_FOLDER_OPTION;
    }
    updateNewFolderBox();
  }

  function renderReorgScopeOptions(folders) {
    const prev = els.reorgScope.value;
    const expected = folders.length ? folders : ["Archive"];
    const existing = Array.from(els.reorgScope.options).map((o) => o.value);
    if (existing.length === expected.length && existing.every((v, i) => v === expected[i])) {
      return;
    }
    clearChildren(els.reorgScope);
    expected.forEach((p) => {
      const opt = document.createElement("option");
      opt.value = p;
      opt.textContent = p;
      els.reorgScope.appendChild(opt);
    });
    if (expected.includes(prev)) {
      els.reorgScope.value = prev;
    } else {
      els.reorgScope.value = expected[0];
    }
  }

  function renderStatus(st) {
    els.currentUser.textContent = st.username || "";
    monitoringEnabled = Boolean(st.monitoringEnabled);
    enabledRuleCount = st.enabledRuleCount || 0;

    els.stAccount.textContent = st.selectedAccount || "-";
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
    writableFolders = st.writableFolders || [];
    folderDetails = st.folderDetails || [];
    renderFolderSelectors();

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
        `优化建议：当前显式配置 BATCH_SIZE=${st.configuredBatchSize}，低于服务端支持的上限 ${st.serverMaxBatch}。在系统设置中留空或提高 BATCH_SIZE（最高 ${st.serverMaxBatch}）可减少大 Archive 扫描往返次数。`
      );
    } else {
      showMsg(els.batchHint, "");
    }

    const movedCount = p.moved || 0;
    if (!st.runDryRun && !st.globalDryRun && movedCount >= 100) {
      showMsg(
        els.bulkMoveHint,
        `提示：本轮已移动 ${movedCount} 封邮件。短时间大量移动邮件后，邮件客户端（如 Apple Mail / FairEmail / Thunderbird）在首次打开新文件夹或追赶同步时可能会短暂卡顿，属正常现象，等待 1–2 分钟同步完成即可恢复。`
      );
    } else {
      showMsg(els.bulkMoveHint, "");
    }

    showMsg(els.errorBanner, st.lastError || "");

    if (st.allowedTargets && st.allowedTargets.length > 0) {
      els.whitelistNote.textContent = `白名单：${st.allowedTargets.map((t) => "Archive/" + t).join(", ")}`;
    } else {
      els.whitelistNote.textContent = "白名单：允许任意合法多级 Archive/<子文件夹>";
    }

    applyControlLocks();
    renderRules();
    scheduleNextPoll(st.running);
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
      tr.appendChild(makeCell(String(idx + 1), "", "序号"));

      const statusTd = document.createElement("td");
      statusTd.setAttribute("data-label", "状态");
      const badge = document.createElement("span");
      badge.className = rule.enabled ? "badge badge-ok" : "badge";
      badge.textContent = rule.enabled ? "启用" : "停用";
      statusTd.appendChild(badge);
      tr.appendChild(statusTd);

      tr.appendChild(makeCell(rule.name || "-", "", "名称"));
      tr.appendChild(makeCell(MODE_LABELS[rule.matchMode] || rule.matchMode, "", "模式"));

      const patTd = document.createElement("td");
      patTd.setAttribute("data-label", "匹配");
      const patCode = document.createElement("code");
      patCode.textContent = rule.pattern;
      patTd.appendChild(patCode);
      tr.appendChild(patTd);

      const tgtTd = document.createElement("td");
      tgtTd.setAttribute("data-label", "目标");
      const tgtCode = document.createElement("code");
      tgtCode.textContent = rule.target;
      tgtTd.appendChild(tgtCode);
      tr.appendChild(tgtTd);

      const actTd = document.createElement("td");
      actTd.className = "cell-actions";
      actTd.setAttribute("data-label", "操作");
      const actWrap = document.createElement("div");
      actWrap.className = "row-actions";

      const upBtn = document.createElement("button");
      upBtn.type = "button";
      upBtn.className = "btn-sm";
      upBtn.textContent = "↑";
      upBtn.disabled = monitoringEnabled || idx === 0;
      upBtn.addEventListener("click", () => moveRule(idx, -1));

      const downBtn = document.createElement("button");
      downBtn.type = "button";
      downBtn.className = "btn-sm";
      downBtn.textContent = "↓";
      downBtn.disabled = monitoringEnabled || idx === rulesState.length - 1;
      downBtn.addEventListener("click", () => moveRule(idx, 1));

      const toggleBtn = document.createElement("button");
      toggleBtn.type = "button";
      toggleBtn.className = "btn-sm";
      toggleBtn.textContent = rule.enabled ? "停用" : "启用";
      toggleBtn.disabled = monitoringEnabled;
      toggleBtn.addEventListener("click", () => toggleRule(idx));

      const editBtn = document.createElement("button");
      editBtn.type = "button";
      editBtn.className = "btn-sm";
      editBtn.textContent = "编辑";
      editBtn.disabled = monitoringEnabled;
      editBtn.addEventListener("click", () => startEdit(idx));

      const delBtn = document.createElement("button");
      delBtn.type = "button";
      delBtn.className = "btn-sm btn-danger";
      delBtn.textContent = "删除";
      delBtn.disabled = monitoringEnabled;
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
      tr.appendChild(makeCell(formatTime(entry.timestamp), "", "时间"));

      const resTd = document.createElement("td");
      resTd.setAttribute("data-label", "结果");
      const badge = document.createElement("span");
      const label = RESULT_LABELS[entry.result] || entry.result;
      badge.textContent = entry.error ? `${label}: ${entry.error}` : label;
      if (entry.result === "failed") badge.className = "badge badge-err";
      else if (entry.dryRun) badge.className = "badge badge-warn";
      else badge.className = "badge badge-ok";
      resTd.appendChild(badge);
      tr.appendChild(resTd);

      const ruleText = entry.ruleName ? `${entry.ruleName} (${entry.pattern})` : entry.pattern;
      tr.appendChild(makeCell(ruleText, "", "规则"));

      const fromTd = document.createElement("td");
      fromTd.setAttribute("data-label", "发件人");
      const fromCode = document.createElement("code");
      fromCode.textContent = entry.from || "-";
      fromTd.appendChild(fromCode);
      tr.appendChild(fromTd);

      const tgtTd = document.createElement("td");
      tgtTd.setAttribute("data-label", "路径");
      const tgtCode = document.createElement("code");
      tgtCode.textContent = entry.source && entry.target && entry.source !== entry.target
        ? `${entry.source} → ${entry.target}`
        : entry.target || "-";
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
    els.newFolderPath.value = "";
    renderFolderSelectors();
    if (writableFolders.length > 0) {
      els.ruleTarget.value = writableFolders[0];
    } else {
      els.ruleTarget.value = NEW_FOLDER_OPTION;
    }
    els.ruleEnabled.checked = true;
    els.ruleSubmit.textContent = "添加并保存";
    els.ruleCancel.classList.add("hidden");
    updateNewFolderBox();
    updateMatchPreview();
  }

  function startEdit(idx) {
    if (monitoringEnabled) return;
    const r = rulesState[idx];
    editingIndex = idx;
    els.ruleId.value = r.id;
    els.ruleName.value = r.name || "";
    els.ruleMode.value = r.matchMode || "domain_and_subdomains";
    els.rulePattern.value = r.pattern || "";
    renderFolderSelectors();
    if (r.target && !writableFolders.includes(r.target)) {
      const missingOpt = document.createElement("option");
      missingOpt.value = r.target;
      missingOpt.textContent = `${r.target}（当前不可写/未共享）`;
      els.ruleTarget.appendChild(missingOpt);
    }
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
      enabledRuleCount = data.enabledRuleCount || 0;
      resetForm();
      showMsg(els.globalMsg, `${note || "规则已保存"}（点击「开始监控与轮询」或手动执行扫描生效；如需重整已分类子文件夹请使用「按新规则重整已分类目录」）`);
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

  async function triggerScan(mode, dryRun, sourcePath, recursive) {
    showMsg(els.errorBanner, "");
    try {
      const payload = { mode, dryRun };
      if (mode === "reorganize") {
        payload.sourcePath = sourcePath || "Archive";
        payload.recursive = Boolean(recursive);
      }
      const data = await apiFetch("/api/scan", {
        method: "POST",
        headers: { "Content-Type": "application/json" },
        body: JSON.stringify(payload),
      });
      const modeName = mode === "reorganize"
        ? `重整 ${payload.sourcePath}${payload.recursive ? "（含子文件夹）" : "（仅当前目录）"}`
        : mode === "full" ? "全量" : "增量";
      const label = `${modeName}${dryRun ? " Dry-run" : ""}`;
      showMsg(els.globalMsg, data.started ? `已启动${label}` : `当前有扫描在运行，已合并排队${label}`);
      await refreshAll();
    } catch (err) {
      showMsg(els.errorBanner, err.message);
    }
  }

  async function toggleMonitor() {
    showMsg(els.errorBanner, "");
    const nextEnabled = !monitoringEnabled;
    els.monitorToggle.disabled = true;
    try {
      await apiFetch("/api/monitor", {
        method: "POST",
        headers: { "Content-Type": "application/json" },
        body: JSON.stringify({ enabled: nextEnabled }),
      });
      showMsg(els.globalMsg, nextEnabled ? "已开始监控与轮询（规则编辑已锁定）" : "已停止监控与轮询（现在可以修改规则）");
      await refreshAll();
    } catch (err) {
      showMsg(els.errorBanner, err.message);
      applyControlLocks();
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
      renderStatus(status);
      renderHistory(history.entries);
    } catch (err) {
      if (err.message !== "unauthorized") showMsg(els.errorBanner, err.message);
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

  els.monitorToggle.addEventListener("click", toggleMonitor);
  els.ruleMode.addEventListener("change", updateMatchPreview);
  els.rulePattern.addEventListener("input", updateMatchPreview);
  els.ruleCancel.addEventListener("click", resetForm);

  els.ruleTarget.addEventListener("change", () => {
    updateNewFolderBox();
    if (els.ruleTarget.value === NEW_FOLDER_OPTION) {
      els.newFolderPath.focus();
    }
  });

  els.ruleForm.addEventListener("submit", async (e) => {
    e.preventDefault();
    if (monitoringEnabled) return;
    let target = els.ruleTarget.value.trim();

    if (target === NEW_FOLDER_OPTION) {
      const targetPath = els.newFolderPath.value.trim();
      if (!targetPath) {
        showMsg(els.errorBanner, "请输入要新建的子目录路径");
        els.newFolderPath.focus();
        return;
      }
      const typedKey = els.ownerApiKey.value.trim();
      if (typedKey) ownerApiKeyMemory = typedKey;
      if (!ownerApiKeyMemory) {
        showMsg(els.errorBanner, "缺少原账号临时 API Key，请在下方输入");
        els.ownerApiKey.focus();
        return;
      }

      els.ruleSubmit.disabled = true;
      showMsg(els.errorBanner, "");
      try {
        const created = await apiFetch("/api/mailboxes/create-shared", {
          method: "POST",
          headers: { "Content-Type": "application/json" },
          body: JSON.stringify({
            ownerApiKey: ownerApiKeyMemory,
            targetPath,
            shareePrincipalId: els.shareePrincipal.value.trim(),
          }),
        });
        writableFolders = created.writableFolders || [];
        folderDetails = created.folderDetails || [];
        renderReorgScopeOptions(created.archiveFolders || []);
        target = created.result && created.result.targetPath ? created.result.targetPath : "";
        if (!target) {
          throw new Error("创建目录后未返回有效目标路径");
        }
        els.newFolderPath.value = "";
        els.ownerApiKey.value = "";
        renderFolderSelectors();
        els.ruleTarget.value = target;
        updateNewFolderBox();
      } catch (err) {
        showMsg(els.errorBanner, err.message);
        els.ruleSubmit.disabled = false;
        return;
      } finally {
        els.ruleSubmit.disabled = monitoringEnabled;
      }
    }

    if (!target) {
      showMsg(els.errorBanner, "请先选择可写入的目标文件夹");
      return;
    }
    const entry = {
      id: els.ruleId.value.trim(),
      name: els.ruleName.value.trim(),
      matchMode: els.ruleMode.value,
      pattern: els.rulePattern.value.trim(),
      target,
      enabled: els.ruleEnabled.checked,
    };
    const copy = rulesState.slice();
    if (editingIndex >= 0) {
      copy[editingIndex] = entry;
      await persistRules(copy, `规则已更新（目标 ${target}）`);
    } else {
      copy.push(entry);
      await persistRules(copy, `规则已添加（目标 ${target}）`);
    }
  });

  els.btnRefreshFolders.addEventListener("click", async () => {
    showMsg(els.errorBanner, "");
    els.btnRefreshFolders.disabled = true;
    try {
      const data = await apiFetch("/api/mailboxes/refresh", { method: "POST" });
      writableFolders = data.writableFolders || [];
      folderDetails = data.folderDetails || [];
      renderFolderSelectors();
      renderReorgScopeOptions(data.archiveFolders || []);
      applyControlLocks();
      showMsg(els.globalMsg, `已刷新目录，共 ${writableFolders.length} 个可写入子目录`);
    } catch (err) {
      showMsg(els.errorBanner, err.message);
    } finally {
      els.btnRefreshFolders.disabled = false;
    }
  });

  els.btnClearOwnerKey.addEventListener("click", () => {
    ownerApiKeyMemory = "";
    els.ownerApiKey.value = "";
    updateNewFolderBox();
    els.ownerApiKey.focus();
  });

  document.getElementById("btn-scan-auto").addEventListener("click", () => triggerScan("auto", false));
  document.getElementById("btn-scan-auto-dry").addEventListener("click", () => triggerScan("auto", true));
  document.getElementById("btn-scan-full").addEventListener("click", () => triggerScan("full", false));
  document.getElementById("btn-scan-full-dry").addEventListener("click", () => triggerScan("full", true));
  document.getElementById("btn-reorg").addEventListener("click", () => triggerScan("reorganize", false, els.reorgScope.value, els.reorgRecursive.checked));
  document.getElementById("btn-reorg-dry").addEventListener("click", () => triggerScan("reorganize", true, els.reorgScope.value, els.reorgRecursive.checked));

  els.logoutBtn.addEventListener("click", async () => {
    try {
      await fetch("/api/logout", { method: "POST" });
    } finally {
      window.location.assign("/login");
    }
  });

  updateMatchPreview();
  updateNewFolderBox();
  loadInitial();
})();
