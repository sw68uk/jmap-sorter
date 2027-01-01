(() => {
  "use strict";

  const ARCHIVE_ROOT = "Archive";
  const SKIP_GROUP_KEY = "__skip__";
  const NEW_FOLDER_OPTION = "__new__";
  const MAX_DEPTH = 4;

  const FIELD_LABELS = {
    from: "发件人",
    to: "收件人",
    subject: "主题",
  };

  const MODE_LABELS = {
    domain_and_subdomains: "主域及子域",
    exact: "精确邮箱",
    exact_with_subaddress: "精确+别名",
    domain: "仅主域",
    subdomain: "仅子域",
    subject_exact: "精确主题",
    subject_prefix: "开头匹配",
    subject_suffix: "结尾匹配",
    subject_contains: "包含",
  };

  const ADDRESS_MODES = [
    { value: "domain_and_subdomains", label: "主域及子域名（推荐）" },
    { value: "exact", label: "精确邮箱" },
    { value: "exact_with_subaddress", label: "精确邮箱及 sub-addressing (+tag)" },
    { value: "domain", label: "仅主域名" },
    { value: "subdomain", label: "仅子域名（*.）" },
  ];

  const SUBJECT_MODES = [
    { value: "subject_contains", label: "主题包含" },
    { value: "subject_prefix", label: "主题以…开头" },
    { value: "subject_suffix", label: "主题以…结尾" },
    { value: "subject_exact", label: "主题精确匹配" },
  ];

  const RESULT_LABELS = {
    moved: "已移动",
    would_move: "拟移动 (Dry-run)",
    created_mailbox: "已建文件夹",
    would_create_mailbox: "拟建文件夹 (Dry-run)",
    failed: "失败",
  };

  // Persistent rules data
  let rulesState = [];
  let groupOrderState = [];
  let writableFolders = [];
  let ownerApiKeyMemory = "";
  let monitoringEnabled = false;
  let lastMonitoringKnown = null;
  let enabledRuleCount = 0;
  let pollTimer = null;

  // UI collapse & accordion state — strictly isolated from status polling!
  let rulesPanelOpen = false;
  let expandedGroupKey = "";
  let expandedNestedId = "";

  // Rule editor state: null when closed, or { mode: "new-root"|"new-child"|"edit", ruleId, parentId, depth, hasChildren }
  let editorCtx = null;

  // Drag & drop state
  let draggingGroupKey = "";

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

    btnRulesPanelToggle: document.getElementById("btn-rules-panel-toggle"),
    rulesPanelChevron: document.getElementById("rules-panel-chevron"),
    rulesSummaryBadge: document.getElementById("rules-summary-badge"),
    rulesPanelBody: document.getElementById("rules-panel-body"),
    btnNewRule: document.getElementById("btn-new-rule"),

    ruleForm: document.getElementById("rule-form"),
    ruleEditorTitle: document.getElementById("rule-editor-title"),
    ruleEditorContext: document.getElementById("rule-editor-context"),
    ruleId: document.getElementById("rule-id"),
    ruleName: document.getElementById("rule-name"),
    ruleField: document.getElementById("rule-field"),
    ruleMode: document.getElementById("rule-mode"),
    rulePattern: document.getElementById("rule-pattern"),
    ruleActionWrap: document.getElementById("rule-action-wrap"),
    ruleAction: document.getElementById("rule-action"),
    ruleTargetWrap: document.getElementById("rule-target-wrap"),
    ruleTarget: document.getElementById("rule-target"),
    btnRefreshFolders: document.getElementById("btn-refresh-folders"),
    ruleEnabled: document.getElementById("rule-enabled"),
    ruleNegateWrap: document.getElementById("rule-negate-wrap"),
    ruleNegate: document.getElementById("rule-negate"),
    ruleSubmit: document.getElementById("rule-submit"),
    ruleCancel: document.getElementById("rule-cancel"),
    matchPreview: document.getElementById("match-preview"),

    rulesGroupsRoot: document.getElementById("rules-groups-root"),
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

  // ---- Rule tree helpers (mirroring backend sorting & grouping) ----
  function ruleField(r) {
    return r.field || "from";
  }

  function ruleAction(r) {
    return r.action || "move";
  }

  function ruleGroupKey(r) {
    return ruleAction(r) === "skip" || !r.target ? SKIP_GROUP_KEY : r.target;
  }

  function groupDisplayLabel(key) {
    return key === SKIP_GROUP_KEY ? "跳过（继续匹配后续规则）" : key;
  }

  function fieldPriority(f) {
    if (f === "from" || !f) return 1;
    if (f === "to") return 2;
    if (f === "subject") return 3;
    return 99;
  }

  function modePriority(m) {
    switch (m) {
      case "exact": return 1;
      case "exact_with_subaddress": return 2;
      case "domain": return 3;
      case "subdomain": return 4;
      case "domain_and_subdomains": return 5;
      case "subject_exact": return 1;
      case "subject_prefix": return 2;
      case "subject_suffix": return 3;
      case "subject_contains": return 4;
      default: return 99;
    }
  }

  function compareRules(a, b) {
    const fa = fieldPriority(ruleField(a));
    const fb = fieldPriority(ruleField(b));
    if (fa !== fb) return fa - fb;
    const ma = modePriority(a.matchMode);
    const mb = modePriority(b.matchMode);
    if (ma !== mb) return ma - mb;
    const la = (a.pattern || "").length;
    const lb = (b.pattern || "").length;
    if (la !== lb) return lb - la;
    if (Boolean(a.negate) !== Boolean(b.negate)) return a.negate ? 1 : -1;
    return (a.id || "").localeCompare(b.id || "");
  }

  function isStrictAncestor(ancestor, path) {
    if (!ancestor || ancestor === SKIP_GROUP_KEY || !path || path === SKIP_GROUP_KEY) return false;
    if (ancestor === ARCHIVE_ROOT) return path.startsWith("Archive/");
    return path.startsWith(ancestor + "/");
  }

  function normalizeGroupOrder(list, currentOrder) {
    const present = new Set();
    const discovered = [];
    list.forEach((r) => {
      const k = ruleGroupKey(r);
      if (!present.has(k)) {
        present.add(k);
        discovered.push(k);
      }
    });
    const out = [];
    const placed = new Set();
    (currentOrder || []).forEach((k) => {
      if (present.has(k) && !placed.has(k)) {
        out.push(k);
        placed.add(k);
      }
    });
    discovered.forEach((k) => {
      if (placed.has(k)) return;
      let bestIdx = -1;
      let bestLen = -1;
      if (k !== SKIP_GROUP_KEY && k !== ARCHIVE_ROOT) {
        out.forEach((existing, i) => {
          if (isStrictAncestor(existing, k) && existing.length > bestLen) {
            bestIdx = i;
            bestLen = existing.length;
          }
        });
      }
      if (bestIdx >= 0) out.splice(bestIdx, 0, k);
      else out.push(k);
      placed.add(k);
    });
    return out;
  }

  function groupRules(list, order) {
    const normOrder = normalizeGroupOrder(list, order);
    const buckets = new Map();
    list.forEach((r) => {
      const k = ruleGroupKey(r);
      if (!buckets.has(k)) buckets.set(k, []);
      buckets.get(k).push(r);
    });
    return normOrder.map((k) => ({
      key: k,
      rules: (buckets.get(k) || []).slice().sort(compareRules),
    }));
  }

  function cloneTree(list) {
    return (list || []).map((r) => ({
      ...r,
      children: r.children && r.children.length ? cloneTree(r.children) : [],
    }));
  }

  function countActionableEnabled(list) {
    let n = 0;
    (list || []).forEach((r) => {
      if (!r.enabled) return;
      if (ruleAction(r) === "skip") n += countActionableEnabled(r.children);
      else n += 1;
    });
    return n;
  }

  function countAllRules(list) {
    let n = 0;
    (list || []).forEach((r) => {
      n += 1;
      if (r.children && r.children.length) n += countAllRules(r.children);
    });
    return n;
  }

  function findRuleById(list, id, depth = 1, parentId = "") {
    for (let i = 0; i < (list || []).length; i++) {
      const r = list[i];
      if (r.id === id) return { rule: r, list, index: i, depth, parentId };
      if (r.children && r.children.length) {
        const hit = findRuleById(r.children, id, depth + 1, r.id);
        if (hit) return hit;
      }
    }
    return null;
  }

  function isAncestorOrSelfNested(rootId, targetId) {
    if (!rootId || !targetId) return false;
    if (rootId === targetId) return true;
    const found = findRuleById(rulesState, rootId);
    if (!found || !found.rule.children) return false;
    return Boolean(findRuleById(found.rule.children, targetId));
  }

  // ---- Panel / Editor visibility ----
  function syncRulesPanelVisibility() {
    els.rulesPanelBody.classList.toggle("hidden", !rulesPanelOpen);
    els.rulesPanelChevron.textContent = rulesPanelOpen ? "▾" : "▸";
    els.btnRulesPanelToggle.setAttribute("aria-expanded", rulesPanelOpen ? "true" : "false");
  }

  function updateSummaryBadge() {
    const groups = normalizeGroupOrder(rulesState, groupOrderState);
    const active = countActionableEnabled(rulesState);
    const total = countAllRules(rulesState);
    els.rulesSummaryBadge.textContent = `${groups.length} 组 / ${active} 启用（共 ${total}）`;
  }

  function populateModeOptions(field, selectedMode) {
    const opts = field === "subject" ? SUBJECT_MODES : ADDRESS_MODES;
    clearChildren(els.ruleMode);
    opts.forEach((o) => {
      const opt = document.createElement("option");
      opt.value = o.value;
      opt.textContent = o.label;
      els.ruleMode.appendChild(opt);
    });
    if (opts.some((o) => o.value === selectedMode)) {
      els.ruleMode.value = selectedMode;
    } else {
      els.ruleMode.value = opts[0].value;
    }
  }

  function updateMatchPreview() {
    const field = els.ruleField.value;
    const mode = els.ruleMode.value;
    const raw = (els.rulePattern.value || "").trim().toLowerCase();

    if (field === "subject") {
      const sample = raw || "statement";
      if (mode === "subject_exact") {
        els.rulePattern.placeholder = "例如：monthly statement";
        els.matchPreview.textContent = `不区分大小写，主题精确等于「${sample}」（空主题不匹配）`;
      } else if (mode === "subject_prefix") {
        els.rulePattern.placeholder = "例如：[github]";
        els.matchPreview.textContent = `不区分大小写，主题以「${sample}」开头（空主题不匹配）`;
      } else if (mode === "subject_suffix") {
        els.rulePattern.placeholder = "例如：receipt";
        els.matchPreview.textContent = `不区分大小写，主题以「${sample}」结尾（空主题不匹配）`;
      } else {
        els.rulePattern.placeholder = "例如：verification code";
        els.matchPreview.textContent = `不区分大小写，主题包含「${sample}」（空主题不匹配）`;
      }
      return;
    }

    const fieldLabel = field === "to" ? "收件人" : "发件人";
    const sample = raw || "example.com";
    const base = sample.startsWith("*.") ? sample.slice(2) : sample;
    if (mode === "exact") {
      els.rulePattern.placeholder = "例如：noreply@github.com";
      els.matchPreview.textContent = `仅精确匹配${fieldLabel}：${sample.includes("@") ? sample : "user@example.com"}`;
    } else if (mode === "exact_with_subaddress") {
      els.rulePattern.placeholder = "例如：alice@example.com";
      let display = sample.includes("@") ? sample : "alice@example.com";
      let stripHint = "";
      const at = display.lastIndexOf("@");
      if (at > 0) {
        const local = display.slice(0, at);
        const domain = display.slice(at + 1);
        const plus = local.indexOf("+");
        if (plus > 0) {
          display = `${local.slice(0, plus)}@${domain}`;
          stripHint = `（保存时将自动剥离 +tag 为 ${display}）`;
        }
      }
      const [l, d] = display.split("@");
      els.matchPreview.textContent = `匹配${fieldLabel} ${display} 及所有 ${l}+*@${d}${stripHint}`;
    } else if (mode === "domain") {
      els.rulePattern.placeholder = "例如：github.com";
      els.matchPreview.textContent = `仅匹配${fieldLabel}主域 @${base}（不匹配 @mail.${base}）`;
    } else if (mode === "subdomain") {
      els.rulePattern.placeholder = "例如：*.github.com";
      els.matchPreview.textContent = `匹配${fieldLabel} @mail.${base}、@a.b.${base}（不匹配裸域 @${base}）`;
    } else {
      els.rulePattern.placeholder = "例如：github.com";
      els.matchPreview.textContent = `同时匹配${fieldLabel} @${base}、@mail.${base}、@a.b.${base}`;
    }
  }

  function updateNewFolderBox() {
    const isSkip = els.ruleAction.value === "skip";
    els.ruleTargetWrap.classList.toggle("hidden", isSkip);
    const isCreating = !isSkip && els.ruleTarget.value === NEW_FOLDER_OPTION;
    els.newFolderBox.classList.toggle("hidden", !isCreating);
    els.newFolderPath.required = isCreating;
    const hasKey = Boolean(ownerApiKeyMemory);
    els.ownerKeyWrap.classList.toggle("hidden", hasKey);
    els.ownerKeySavedRow.classList.toggle("hidden", !hasKey);
  }

  function renderFolderSelectors(keepValue) {
    const prev = keepValue !== undefined ? keepValue : els.ruleTarget.value;
    clearChildren(els.ruleTarget);

    const rootOpt = document.createElement("option");
    rootOpt.value = ARCHIVE_ROOT;
    rootOpt.textContent = "Archive（根目录）";
    els.ruleTarget.appendChild(rootOpt);

    writableFolders.forEach((fullPath) => {
      if (fullPath === ARCHIVE_ROOT) return;
      const opt = document.createElement("option");
      opt.value = fullPath;
      opt.textContent = fullPath;
      els.ruleTarget.appendChild(opt);
    });

    const newOpt = document.createElement("option");
    newOpt.value = NEW_FOLDER_OPTION;
    newOpt.textContent = "+ 新建并共享子目录...";
    els.ruleTarget.appendChild(newOpt);

    if (prev === NEW_FOLDER_OPTION || prev === ARCHIVE_ROOT || writableFolders.includes(prev)) {
      els.ruleTarget.value = prev;
    } else if (prev && prev !== NEW_FOLDER_OPTION) {
      const missingOpt = document.createElement("option");
      missingOpt.value = prev;
      missingOpt.textContent = `${prev}（当前不可写/未共享）`;
      els.ruleTarget.appendChild(missingOpt);
      els.ruleTarget.value = prev;
    } else if (writableFolders.length > 0) {
      els.ruleTarget.value = writableFolders[0];
    } else {
      els.ruleTarget.value = ARCHIVE_ROOT;
    }
    updateNewFolderBox();
  }

  function renderReorgScopeOptions(folders) {
    const prev = els.reorgScope.value;
    const expected = folders.length ? folders : [ARCHIVE_ROOT];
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
    els.reorgScope.value = expected.includes(prev) ? prev : expected[0];
  }

  function parkRuleForm() {
    if (els.ruleForm.parentElement !== els.rulesPanelBody) {
      els.rulesPanelBody.insertBefore(els.ruleForm, els.rulesGroupsRoot);
    }
  }

  function openEditor(opts) {
    if (monitoringEnabled) return;
    rulesPanelOpen = true;
    syncRulesPanelVisibility();

    editorCtx = opts;
    els.ruleForm.classList.remove("hidden");
    els.ruleForm.classList.toggle("inline-editor", !(opts.mode === "new-root" && opts.fromTopBtn));

    const allowNegate = opts.depth >= 2;
    els.ruleNegateWrap.classList.toggle("hidden", !allowNegate);
    if (!allowNegate) els.ruleNegate.checked = false;

    const allowSkip = Boolean(opts.hasChildren);
    els.ruleActionWrap.classList.toggle("hidden", !allowSkip);

    if (opts.mode === "edit") {
      const found = findRuleById(rulesState, opts.ruleId);
      if (!found) {
        closeEditor();
        return;
      }
      const r = found.rule;
      els.ruleEditorTitle.textContent = opts.depth === 1 ? "编辑顶层规则" : `编辑第 ${opts.depth} 层子规则`;
      els.ruleEditorContext.textContent = opts.depth === 1 ? "修改目标文件夹会自动迁移所属分组" : "";
      els.ruleId.value = r.id;
      els.ruleName.value = r.name || "";
      const f = ruleField(r);
      els.ruleField.value = f;
      populateModeOptions(f, r.matchMode);
      els.rulePattern.value = r.pattern || "";
      els.ruleAction.value = allowSkip && ruleAction(r) === "skip" ? "skip" : "move";
      els.ruleEnabled.checked = Boolean(r.enabled);
      els.ruleNegate.checked = allowNegate && Boolean(r.negate);
      renderFolderSelectors(r.target || ARCHIVE_ROOT);
      els.ruleSubmit.textContent = "保存修改";
    } else if (opts.mode === "new-child") {
      const parent = findRuleById(rulesState, opts.parentId);
      els.ruleEditorTitle.textContent = `新增第 ${opts.depth} 层子规则`;
      els.ruleEditorContext.textContent = parent ? `父规则：${parent.rule.pattern}` : "";
      els.ruleId.value = "";
      els.ruleName.value = "";
      els.ruleField.value = "subject";
      populateModeOptions("subject", "subject_contains");
      els.rulePattern.value = "";
      els.ruleAction.value = "move";
      els.ruleEnabled.checked = true;
      els.ruleNegate.checked = false;
      const defaultTarget = parent && parent.rule.target ? parent.rule.target : (writableFolders[0] || ARCHIVE_ROOT);
      renderFolderSelectors(defaultTarget);
      els.ruleSubmit.textContent = "添加子规则";
    } else {
      els.ruleEditorTitle.textContent = "新增顶层规则";
      els.ruleEditorContext.textContent = opts.defaultTarget ? `目标分组：${opts.defaultTarget}` : "新建子文件夹分组默认排在父文件夹上方";
      els.ruleId.value = "";
      els.ruleName.value = "";
      els.ruleField.value = "from";
      populateModeOptions("from", "domain_and_subdomains");
      els.rulePattern.value = "";
      els.ruleAction.value = "move";
      els.ruleEnabled.checked = true;
      els.ruleNegate.checked = false;
      renderFolderSelectors(opts.defaultTarget || writableFolders[0] || ARCHIVE_ROOT);
      els.ruleSubmit.textContent = "添加并保存";
    }

    updateNewFolderBox();
    updateMatchPreview();
    renderRulesTree();
    els.rulePattern.focus({ preventScroll: true });
    els.ruleForm.scrollIntoView({ behavior: "smooth", block: "nearest" });
  }

  function closeEditor() {
    editorCtx = null;
    parkRuleForm();
    els.ruleForm.classList.add("hidden");
    els.ruleForm.classList.remove("inline-editor");
    els.newFolderPath.value = "";
    els.rulesGroupsRoot.querySelectorAll(".rule-node.editing-active").forEach((n) => {
      n.classList.remove("editing-active");
    });
  }

  function applyControlLocks() {
    const hasRules = enabledRuleCount > 0;
    els.emptyRulesWarn.classList.toggle("hidden", hasRules);
    els.rulesLockBanner.classList.toggle("hidden", !monitoringEnabled);
    els.btnNewRule.disabled = monitoringEnabled;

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

    const lock = monitoringEnabled;
    [
      els.ruleName,
      els.ruleField,
      els.ruleMode,
      els.rulePattern,
      els.ruleAction,
      els.ruleTarget,
      els.ruleEnabled,
      els.ruleNegate,
      els.newFolderPath,
      els.ownerApiKey,
      els.shareePrincipal,
      els.btnClearOwnerKey,
      els.ruleSubmit,
      els.ruleCancel,
    ].forEach((el) => {
      if (el) el.disabled = lock;
    });

    // Update interactive buttons inside already-rendered rule cards without rebuilding the DOM.
    els.rulesGroupsRoot.querySelectorAll(".rule-mut-btn").forEach((btn) => {
      if (btn.dataset.forceDisabled === "1") btn.disabled = true;
      else btn.disabled = lock;
    });
    els.rulesGroupsRoot.querySelectorAll(".group-card").forEach((card) => {
      card.draggable = !lock;
    });
  }

  // ---- Render status ONLY (never re-renders rules tree!) ----
  function renderStatus(st) {
    els.currentUser.textContent = st.username || "";
    const nextMonitoring = Boolean(st.monitoringEnabled);
    if (lastMonitoringKnown === null) {
      if (nextMonitoring) rulesPanelOpen = false;
    } else if (!lastMonitoringKnown && nextMonitoring) {
      // Auto-collapse rules panel when monitoring starts.
      rulesPanelOpen = false;
      closeEditor();
    }
    lastMonitoringKnown = nextMonitoring;
    monitoringEnabled = nextMonitoring;
    enabledRuleCount = st.enabledRuleCount || 0;
    syncRulesPanelVisibility();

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
    if (!editorCtx) {
      renderFolderSelectors();
    }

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
      els.whitelistNote.textContent = `白名单：${st.allowedTargets.join(", ")}`;
    } else {
      els.whitelistNote.textContent = "";
    }

    applyControlLocks();
    scheduleNextPoll(st.running);
  }

  // ---- Grouped Accordion Rules Rendering ----
  function renderRulesTree() {
    updateSummaryBadge();
    parkRuleForm();
    clearChildren(els.rulesGroupsRoot);

    const groups = groupRules(rulesState, groupOrderState);
    if (!groups.length) {
      const empty = document.createElement("div");
      empty.className = "empty";
      empty.textContent = "暂无规则，点击右上角「+ 新增规则」开始配置";
      els.rulesGroupsRoot.appendChild(empty);
      return;
    }

    if (expandedGroupKey && !groups.some((g) => g.key === expandedGroupKey)) {
      expandedGroupKey = "";
    }

    groups.forEach((group, gIdx) => {
      const isExpanded = expandedGroupKey === group.key;
      const card = document.createElement("div");
      card.className = "group-card";
      card.dataset.groupKey = group.key;
      card.draggable = !monitoringEnabled;

      card.addEventListener("dragstart", (e) => {
        if (monitoringEnabled) {
          e.preventDefault();
          return;
        }
        draggingGroupKey = group.key;
        card.classList.add("dragging");
        if (e.dataTransfer) {
          e.dataTransfer.effectAllowed = "move";
          e.dataTransfer.setData("text/plain", group.key);
        }
      });
      card.addEventListener("dragend", () => {
        draggingGroupKey = "";
        els.rulesGroupsRoot.querySelectorAll(".group-card").forEach((c) => {
          c.classList.remove("dragging", "drag-over-before", "drag-over-after");
        });
      });
      card.addEventListener("dragover", (e) => {
        if (!draggingGroupKey || draggingGroupKey === group.key || monitoringEnabled) return;
        e.preventDefault();
        const rect = card.getBoundingClientRect();
        const before = (e.clientY - rect.top) < rect.height / 2;
        card.classList.toggle("drag-over-before", before);
        card.classList.toggle("drag-over-after", !before);
      });
      card.addEventListener("dragleave", () => {
        card.classList.remove("drag-over-before", "drag-over-after");
      });
      card.addEventListener("drop", (e) => {
        e.preventDefault();
        card.classList.remove("drag-over-before", "drag-over-after");
        if (!draggingGroupKey || draggingGroupKey === group.key || monitoringEnabled) return;
        const rect = card.getBoundingClientRect();
        const before = (e.clientY - rect.top) < rect.height / 2;
        reorderGroup(groups.map((g) => g.key), draggingGroupKey, group.key, before);
      });

      const header = document.createElement("div");
      header.className = "group-header";

      const left = document.createElement("div");
      left.className = "group-header-left";

      const handle = document.createElement("span");
      handle.className = "drag-handle";
      handle.title = "拖动调整分组优先级";
      handle.textContent = "⋮⋮";

      const toggleBtn = document.createElement("button");
      toggleBtn.type = "button";
      toggleBtn.className = "group-toggle";
      toggleBtn.setAttribute("aria-expanded", isExpanded ? "true" : "false");

      const chev = document.createElement("span");
      chev.className = "chevron";
      chev.textContent = isExpanded ? "▾" : "▸";

      const labelSpan = document.createElement("span");
      labelSpan.textContent = groupDisplayLabel(group.key);
      if (group.key === SKIP_GROUP_KEY) {
        labelSpan.className = "badge badge-skip";
      }

      const activeCnt = countActionableEnabled(group.rules);
      const totalCnt = countAllRules(group.rules);
      const cntBadge = document.createElement("span");
      cntBadge.className = "badge";
      cntBadge.textContent = `${activeCnt}/${totalCnt}`;

      toggleBtn.append(chev, labelSpan, cntBadge);
      toggleBtn.addEventListener("click", () => {
        expandedGroupKey = expandedGroupKey === group.key ? "" : group.key;
        renderRulesTree();
      });

      left.append(handle, toggleBtn);

      const right = document.createElement("div");
      right.className = "row-actions";

      if (group.key !== SKIP_GROUP_KEY) {
        const addBtn = document.createElement("button");
        addBtn.type = "button";
        addBtn.className = "btn-sm rule-mut-btn";
        addBtn.textContent = "+ 新增";
        addBtn.disabled = monitoringEnabled;
        addBtn.addEventListener("click", () => {
          expandedGroupKey = group.key;
          openEditor({ mode: "new-root", defaultTarget: group.key, depth: 1, hasChildren: false, fromTopBtn: false });
        });
        right.appendChild(addBtn);
      }

      const upBtn = document.createElement("button");
      upBtn.type = "button";
      upBtn.className = "btn-sm rule-mut-btn";
      upBtn.textContent = "↑";
      upBtn.title = "分组上移";
      upBtn.dataset.forceDisabled = gIdx === 0 ? "1" : "0";
      upBtn.disabled = monitoringEnabled || gIdx === 0;
      upBtn.addEventListener("click", () => moveGroup(groups.map((g) => g.key), gIdx, -1));

      const downBtn = document.createElement("button");
      downBtn.type = "button";
      downBtn.className = "btn-sm rule-mut-btn";
      downBtn.textContent = "↓";
      downBtn.title = "分组下移";
      downBtn.dataset.forceDisabled = gIdx === groups.length - 1 ? "1" : "0";
      downBtn.disabled = monitoringEnabled || gIdx === groups.length - 1;
      downBtn.addEventListener("click", () => moveGroup(groups.map((g) => g.key), gIdx, 1));

      right.append(upBtn, downBtn);
      header.append(left, right);
      card.appendChild(header);

      if (isExpanded) {
        const body = document.createElement("div");
        body.className = "group-body";
        if (editorCtx && editorCtx.mode === "new-root" && !editorCtx.fromTopBtn && editorCtx.defaultTarget === group.key) {
          body.appendChild(els.ruleForm);
        }
        group.rules.forEach((rule) => {
          body.appendChild(renderRuleNode(rule, 1));
        });
        card.appendChild(body);
      }

      els.rulesGroupsRoot.appendChild(card);
    });

    const mountedInline = els.ruleForm.parentElement !== els.rulesPanelBody;
    const showAtTop = Boolean(editorCtx && editorCtx.mode === "new-root" && editorCtx.fromTopBtn);
    els.ruleForm.classList.toggle("hidden", !editorCtx || (!mountedInline && !showAtTop));
  }

  function renderRuleNode(rule, depth) {
    const hasChildren = Array.isArray(rule.children) && rule.children.length > 0;
    const isAddingChildHere = Boolean(editorCtx && editorCtx.mode === "new-child" && editorCtx.parentId === rule.id);
    const isEditingHere = Boolean(editorCtx && editorCtx.mode === "edit" && editorCtx.ruleId === rule.id);
    const isNestedOpen = (hasChildren || isAddingChildHere) && (expandedNestedId === rule.id || isAncestorOrSelfNested(rule.id, expandedNestedId) || isAddingChildHere);

    const node = document.createElement("div");
    node.className = "rule-node" + (rule.enabled ? "" : " disabled-node") + (isEditingHere ? " editing-active" : "");

    // ① Parent match condition (TOP)
    const row = document.createElement("div");
    row.className = "rule-row";

    const main = document.createElement("div");
    main.className = "rule-row-main";

    if (hasChildren) {
      const expBtn = document.createElement("button");
      expBtn.type = "button";
      expBtn.className = "rule-expand-btn";
      expBtn.title = isNestedOpen ? "折叠子规则" : "展开子规则";
      expBtn.textContent = isNestedOpen ? "▾" : "▸";
      expBtn.addEventListener("click", () => {
        expandedNestedId = isNestedOpen ? "" : rule.id;
        renderRulesTree();
      });
      main.appendChild(expBtn);
    }

    const fieldBadge = document.createElement("span");
    fieldBadge.className = "badge";
    fieldBadge.textContent = FIELD_LABELS[ruleField(rule)] || ruleField(rule);
    main.appendChild(fieldBadge);

    const modeBadge = document.createElement("span");
    modeBadge.className = "badge";
    modeBadge.textContent = MODE_LABELS[rule.matchMode] || rule.matchMode;
    main.appendChild(modeBadge);

    if (rule.negate) {
      const negBadge = document.createElement("span");
      negBadge.className = "badge badge-neg";
      negBadge.textContent = "非";
      main.appendChild(negBadge);
    }

    const pat = document.createElement("code");
    pat.className = "rule-pattern";
    pat.textContent = rule.pattern;
    main.appendChild(pat);

    if (rule.name) {
      const nameTag = document.createElement("span");
      nameTag.className = "rule-name-tag";
      nameTag.textContent = `(${rule.name})`;
      main.appendChild(nameTag);
    }

    if (!rule.enabled) {
      const disBadge = document.createElement("span");
      disBadge.className = "badge";
      disBadge.textContent = "停用";
      main.appendChild(disBadge);
    }

    if (hasChildren) {
      const cnt = document.createElement("span");
      cnt.className = "badge";
      cnt.textContent = `${rule.children.length} 条子规则`;
      main.appendChild(cnt);
    }

    // For compact collapsed view or leaf child rule, display target inline.
    if (depth >= 2 && !(hasChildren && isNestedOpen)) {
      const tgtMini = document.createElement("span");
      tgtMini.className = "rule-target-mini";
      tgtMini.textContent = ruleAction(rule) === "skip" ? "→ 跳过继续" : `→ ${rule.target}`;
      main.appendChild(tgtMini);
    } else if (depth === 1 && ruleAction(rule) === "skip" && !isNestedOpen) {
      const skipBadge = document.createElement("span");
      skipBadge.className = "badge badge-skip";
      skipBadge.textContent = "否则跳过";
      main.appendChild(skipBadge);
    }

    const actions = document.createElement("div");
    actions.className = "row-actions";

    if (depth < MAX_DEPTH) {
      const addChildBtn = document.createElement("button");
      addChildBtn.type = "button";
      addChildBtn.className = "btn-sm rule-mut-btn";
      addChildBtn.textContent = "+子";
      addChildBtn.title = "添加嵌套子规则";
      addChildBtn.disabled = monitoringEnabled;
      addChildBtn.addEventListener("click", () => {
        expandedNestedId = rule.id;
        openEditor({ mode: "new-child", parentId: rule.id, depth: depth + 1, hasChildren: false });
      });
      actions.appendChild(addChildBtn);
    }

    const toggleBtn = document.createElement("button");
    toggleBtn.type = "button";
    toggleBtn.className = "btn-sm rule-mut-btn";
    toggleBtn.textContent = rule.enabled ? "停用" : "启用";
    toggleBtn.disabled = monitoringEnabled;
    toggleBtn.addEventListener("click", () => toggleRuleById(rule.id));

    const editBtn = document.createElement("button");
    editBtn.type = "button";
    editBtn.className = "btn-sm rule-mut-btn";
    editBtn.textContent = "编辑";
    editBtn.disabled = monitoringEnabled;
    editBtn.addEventListener("click", () => {
      openEditor({ mode: "edit", ruleId: rule.id, depth, hasChildren });
    });

    const delBtn = document.createElement("button");
    delBtn.type = "button";
    delBtn.className = "btn-sm btn-danger rule-mut-btn";
    delBtn.textContent = "删除";
    delBtn.disabled = monitoringEnabled;
    delBtn.addEventListener("click", () => deleteRuleById(rule.id));

    actions.append(toggleBtn, editBtn, delBtn);
    row.append(main, actions);
    node.appendChild(row);

    // Inline edit form sits directly beneath the rule being edited.
    if (isEditingHere) {
      node.appendChild(els.ruleForm);
    }

    // When expanded (or adding the first child): ② Indented children (MIDDLE) -> ③ Parent fallback action (BOTTOM)
    if ((hasChildren || isAddingChildHere) && isNestedOpen) {
      const childrenWrap = document.createElement("div");
      childrenWrap.className = "rule-children-wrap";
      const sortedChildren = (rule.children || []).slice().sort(compareRules);
      sortedChildren.forEach((ch) => {
        childrenWrap.appendChild(renderRuleNode(ch, depth + 1));
      });
      if (isAddingChildHere) {
        childrenWrap.appendChild(els.ruleForm);
      }
      node.appendChild(childrenWrap);

      const footer = document.createElement("div");
      footer.className = "rule-fallback-footer";
      if (ruleAction(rule) === "skip") {
        footer.textContent = "否则（以上子规则均未命中）→ 跳过，继续匹配后续兄弟规则与分组";
      } else {
        const prefix = document.createTextNode("否则（以上子规则均未命中）→ 移入 ");
        const tgtCode = document.createElement("code");
        tgtCode.textContent = rule.target;
        footer.append(prefix, tgtCode);
      }
      node.appendChild(footer);
    }

    return node;
  }

  function renderHistory(entries) {
    clearChildren(els.historyTbody);
    if (!entries || !entries.length) {
      const tr = document.createElement("tr");
      const td = makeCell("暂无分类记录", "empty");
      td.colSpan = 6;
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

      const ruleTd = document.createElement("td");
      ruleTd.setAttribute("data-label", "规则");
      const fLabel = entry.field ? `[${FIELD_LABELS[entry.field] || entry.field}] ` : "";
      const negLabel = entry.negate ? "非 " : "";
      const namePart = entry.ruleName ? `${entry.ruleName} ` : "";
      ruleTd.textContent = `${fLabel}${negLabel}${namePart}(${entry.pattern})`;
      tr.appendChild(ruleTd);

      const fromTd = document.createElement("td");
      fromTd.setAttribute("data-label", "发件人");
      const fromCode = document.createElement("code");
      fromCode.textContent = entry.from || "-";
      fromTd.appendChild(fromCode);
      tr.appendChild(fromTd);

      const subjTd = document.createElement("td");
      subjTd.className = "history-subject";
      subjTd.setAttribute("data-label", "主题");
      subjTd.textContent = entry.subject || "-";
      tr.appendChild(subjTd);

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

  // ---- Persistence ----
  async function persistRules(nextRules, nextGroupOrder, note, closeOnSuccess = true) {
    showMsg(els.errorBanner, "");
    try {
      const payload = { rules: nextRules };
      if (Array.isArray(nextGroupOrder)) payload.groupOrder = nextGroupOrder;
      const data = await apiFetch("/api/rules", {
        method: "PUT",
        headers: { "Content-Type": "application/json" },
        body: JSON.stringify(payload),
      });
      rulesState = data.rules || [];
      groupOrderState = data.groupOrder || [];
      enabledRuleCount = data.enabledRuleCount || 0;
      if (closeOnSuccess) closeEditor();
      renderRulesTree();
      applyControlLocks();
      showMsg(els.globalMsg, note || "规则已保存");
      await refreshAll();
    } catch (err) {
      showMsg(els.errorBanner, err.message);
    }
  }

  function reorderGroup(keys, fromKey, toKey, before) {
    const order = keys.filter((k) => k !== fromKey);
    const idx = order.indexOf(toKey);
    if (idx < 0) return;
    order.splice(before ? idx : idx + 1, 0, fromKey);
    persistRules(rulesState, order, "分组优先级已更新", false);
  }

  function moveGroup(keys, idx, delta) {
    const target = idx + delta;
    if (target < 0 || target >= keys.length) return;
    const order = keys.slice();
    const item = order[idx];
    order[idx] = order[target];
    order[target] = item;
    persistRules(rulesState, order, "分组优先级已更新", false);
  }

  function toggleRuleById(id) {
    const copy = cloneTree(rulesState);
    const found = findRuleById(copy, id);
    if (!found) return;
    found.rule.enabled = !found.rule.enabled;
    persistRules(copy, groupOrderState, found.rule.enabled ? "规则已启用" : "规则已停用", false);
  }

  function deleteRuleById(id) {
    const copy = cloneTree(rulesState);
    const found = findRuleById(copy, id);
    if (!found) return;
    found.list.splice(found.index, 1);
    // If deleting the last child of a skip rule, flip parent to move Archive? No, warn cleanly before API error.
    if (found.parentId) {
      const parent = findRuleById(copy, found.parentId);
      if (parent && ruleAction(parent.rule) === "skip" && (!parent.rule.children || parent.rule.children.length === 0)) {
        showMsg(els.errorBanner, "父规则当前为「跳过（继续匹配）」模式，不能删除其最后一条子规则（请先编辑父规则改为「移入目标文件夹」或删除父规则）");
        return;
      }
    }
    if (expandedNestedId === id) expandedNestedId = "";
    persistRules(copy, groupOrderState, "规则已删除", false);
  }

  async function triggerScan(mode, dryRun, sourcePath, recursive) {
    showMsg(els.errorBanner, "");
    try {
      const payload = { mode, dryRun };
      if (mode === "reorganize") {
        payload.sourcePath = sourcePath || ARCHIVE_ROOT;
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
      if (nextEnabled) {
        rulesPanelOpen = false;
        closeEditor();
        syncRulesPanelVisibility();
      }
      showMsg(els.globalMsg, nextEnabled ? "已开始监控与轮询（规则面板已自动折叠并锁定）" : "已停止监控与轮询（现在可以修改规则）");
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
      groupOrderState = rulesData.groupOrder || [];
      renderStatus(status);
      renderRulesTree();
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

  // ---- Events ----
  document.addEventListener("visibilitychange", () => {
    if (!document.hidden) refreshAll();
  });

  window.addEventListener("rules-updated", (e) => {
    const data = e && e.detail ? e.detail : null;
    if (!data) return;
    rulesState = data.rules || rulesState;
    groupOrderState = data.groupOrder || groupOrderState;
    if (typeof data.enabledRuleCount === "number") enabledRuleCount = data.enabledRuleCount;
    renderRulesTree();
    applyControlLocks();
    refreshAll();
  });

  els.btnRulesPanelToggle.addEventListener("click", () => {
    rulesPanelOpen = !rulesPanelOpen;
    syncRulesPanelVisibility();
  });

  els.btnNewRule.addEventListener("click", () => {
    openEditor({
      mode: "new-root",
      defaultTarget: expandedGroupKey && expandedGroupKey !== SKIP_GROUP_KEY ? expandedGroupKey : (writableFolders[0] || ARCHIVE_ROOT),
      depth: 1,
      hasChildren: false,
      fromTopBtn: true,
    });
  });

  els.monitorToggle.addEventListener("click", toggleMonitor);
  els.ruleField.addEventListener("change", () => {
    populateModeOptions(els.ruleField.value, "");
    updateMatchPreview();
  });
  els.ruleMode.addEventListener("change", updateMatchPreview);
  els.rulePattern.addEventListener("input", updateMatchPreview);
  els.ruleAction.addEventListener("change", updateNewFolderBox);
  els.ruleCancel.addEventListener("click", closeEditor);

  els.ruleTarget.addEventListener("change", () => {
    updateNewFolderBox();
    if (els.ruleTarget.value === NEW_FOLDER_OPTION) {
      els.newFolderPath.focus();
    }
  });

  els.ruleForm.addEventListener("submit", async (e) => {
    e.preventDefault();
    if (monitoringEnabled || !editorCtx) return;

    const action = editorCtx.hasChildren ? els.ruleAction.value : "move";
    let target = action === "skip" ? "" : els.ruleTarget.value.trim();

    if (action === "move" && target === NEW_FOLDER_OPTION) {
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
        renderReorgScopeOptions(created.archiveFolders || []);
        target = created.result && created.result.targetPath ? created.result.targetPath : "";
        if (!target) throw new Error("创建目录后未返回有效目标路径");
        els.newFolderPath.value = "";
        els.ownerApiKey.value = "";
        renderFolderSelectors(target);
      } catch (err) {
        showMsg(els.errorBanner, err.message);
        els.ruleSubmit.disabled = monitoringEnabled;
        return;
      } finally {
        els.ruleSubmit.disabled = monitoringEnabled;
      }
    }

    if (action === "move" && !target) {
      showMsg(els.errorBanner, "请先选择可写入的目标文件夹");
      return;
    }

    const copy = cloneTree(rulesState);
    const entry = {
      id: els.ruleId.value.trim(),
      name: els.ruleName.value.trim(),
      field: els.ruleField.value,
      matchMode: els.ruleMode.value,
      pattern: els.rulePattern.value.trim(),
      negate: editorCtx.depth >= 2 && els.ruleNegate.checked,
      action,
      target,
      enabled: els.ruleEnabled.checked,
    };

    if (editorCtx.mode === "edit") {
      const found = findRuleById(copy, editorCtx.ruleId);
      if (!found) return;
      entry.children = found.rule.children || [];
      found.list[found.index] = entry;
      if (editorCtx.depth === 1) {
        expandedGroupKey = action === "skip" ? SKIP_GROUP_KEY : target;
      }
      await persistRules(copy, groupOrderState, "规则已更新");
    } else if (editorCtx.mode === "new-child") {
      const parent = findRuleById(copy, editorCtx.parentId);
      if (!parent) return;
      parent.rule.children = parent.rule.children || [];
      parent.rule.children.push(entry);
      expandedNestedId = editorCtx.parentId;
      await persistRules(copy, groupOrderState, "子规则已添加");
    } else {
      copy.push(entry);
      expandedGroupKey = action === "skip" ? SKIP_GROUP_KEY : target;
      await persistRules(copy, groupOrderState, `规则已添加（目标 ${target}）`);
    }
  });

  els.btnRefreshFolders.addEventListener("click", async () => {
    showMsg(els.errorBanner, "");
    els.btnRefreshFolders.disabled = true;
    try {
      const data = await apiFetch("/api/mailboxes/refresh", { method: "POST" });
      writableFolders = data.writableFolders || [];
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

  populateModeOptions("from", "domain_and_subdomains");
  updateMatchPreview();
  updateNewFolderBox();
  syncRulesPanelVisibility();
  loadInitial();
})();