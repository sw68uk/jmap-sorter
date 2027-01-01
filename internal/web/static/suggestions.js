(() => {
  "use strict";

  const ARCHIVE_ROOT = "Archive";
  const MAX_DEPTH = 4;

  const FIELD_LABELS = {
    from: "发件人 (From)",
    to: "收件人 (To)",
    subject: "邮件主题 (Subject)",
  };

  const ADDRESS_MODES = [
    { value: "domain_and_subdomains", label: "主域及子域" },
    { value: "exact", label: "精确邮箱" },
    { value: "exact_with_subaddress", label: "精确+别名 (+tag)" },
    { value: "domain", label: "仅主域" },
    { value: "subdomain", label: "仅子域 (*.)" },
  ];

  const SUBJECT_MODES = [
    { value: "subject_prefix", label: "开头匹配" },
    { value: "subject_contains", label: "包含" },
    { value: "subject_suffix", label: "结尾匹配" },
    { value: "subject_exact", label: "精确主题" },
  ];

  let panelOpen = false;
  let sessionId = "";
  let chain = []; // [{ field, matchMode, pattern, negate, target, name }]
  let allowedFields = ["from", "to", "subject"];
  let currentOffset = 0;
  let lastTotalCandidates = 0;
  let selectedCandidate = null;
  let writableFolders = [];
  let archiveFolders = [ARCHIVE_ROOT];

  const els = {
    toggleBtn: document.getElementById("btn-suggest-panel-toggle"),
    chevron: document.getElementById("suggest-panel-chevron"),
    sessionBadge: document.getElementById("suggest-session-badge"),
    panelBody: document.getElementById("suggest-panel-body"),
    scope: document.getElementById("sug-scope"),
    recursive: document.getElementById("sug-recursive"),
    max: document.getElementById("sug-max"),
    loadBtn: document.getElementById("btn-sug-load"),
    err: document.getElementById("sug-error"),
    info: document.getElementById("sug-info"),
    workspace: document.getElementById("sug-workspace"),
    chainBox: document.getElementById("sug-chain-box"),
    levelTitle: document.getElementById("sug-level-title"),
    subsetInfo: document.getElementById("sug-subset-info"),
    field: document.getElementById("sug-field"),
    nextBtn: document.getElementById("btn-sug-next"),
    resetChainBtn: document.getElementById("btn-sug-reset-chain"),
    candidates: document.getElementById("sug-candidates"),
    saveBox: document.getElementById("sug-save-box"),
    saveSummary: document.getElementById("sug-save-summary"),
    saveName: document.getElementById("sug-save-name"),
    saveTarget: document.getElementById("sug-save-target"),
    saveBtn: document.getElementById("btn-sug-save"),
  };

  if (!els.toggleBtn) return;

  function clearChildren(node) {
    while (node.firstChild) node.removeChild(node.firstChild);
  }

  function showMsg(el, text) {
    if (!text) {
      el.classList.add("hidden");
      el.textContent = "";
      return;
    }
    el.textContent = text;
    el.classList.remove("hidden");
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

  function syncPanel() {
    els.panelBody.classList.toggle("hidden", !panelOpen);
    els.chevron.textContent = panelOpen ? "▾" : "▸";
    els.toggleBtn.setAttribute("aria-expanded", panelOpen ? "true" : "false");
  }

  function renderFolders() {
    const prevScope = els.scope.value;
    clearChildren(els.scope);
    (archiveFolders.length ? archiveFolders : [ARCHIVE_ROOT]).forEach((p) => {
      const opt = document.createElement("option");
      opt.value = p;
      opt.textContent = p;
      els.scope.appendChild(opt);
    });
    if (archiveFolders.includes(prevScope)) els.scope.value = prevScope;

    const prevTarget = els.saveTarget.value;
    clearChildren(els.saveTarget);
    const rootOpt = document.createElement("option");
    rootOpt.value = ARCHIVE_ROOT;
    rootOpt.textContent = "Archive（根目录）";
    els.saveTarget.appendChild(rootOpt);
    writableFolders.forEach((p) => {
      if (p === ARCHIVE_ROOT) return;
      const opt = document.createElement("option");
      opt.value = p;
      opt.textContent = p;
      els.saveTarget.appendChild(opt);
    });
    if (prevTarget && Array.from(els.saveTarget.options).some((o) => o.value === prevTarget)) {
      els.saveTarget.value = prevTarget;
    } else if (writableFolders.length > 0) {
      els.saveTarget.value = writableFolders[0];
    }
  }

  async function syncFolderOptions() {
    try {
      const st = await apiFetch("/api/status");
      archiveFolders = st.archiveFolders && st.archiveFolders.length ? st.archiveFolders : [ARCHIVE_ROOT];
      writableFolders = st.writableFolders || [];
      renderFolders();
    } catch {
      // ignore if offline
    }
  }

  function renderAllowedFields(list, preferred) {
    allowedFields = list && list.length ? list : ["subject"];
    clearChildren(els.field);
    allowedFields.forEach((f) => {
      const opt = document.createElement("option");
      opt.value = f;
      opt.textContent = FIELD_LABELS[f] || f;
      els.field.appendChild(opt);
    });
    if (preferred && allowedFields.includes(preferred)) {
      els.field.value = preferred;
    } else {
      els.field.value = allowedFields[0];
    }
  }

  function renderChain() {
    clearChildren(els.chainBox);
    if (!chain.length) {
      els.chainBox.classList.add("hidden");
      els.resetChainBtn.classList.add("hidden");
      return;
    }
    els.chainBox.classList.remove("hidden");
    els.resetChainBtn.classList.remove("hidden");

    chain.forEach((step, idx) => {
      const row = document.createElement("div");
      row.className = "sug-chain-item";

      const txt = document.createElement("div");
      const badge = document.createElement("span");
      badge.className = "badge";
      badge.textContent = `第 ${idx + 1} 层 · ${FIELD_LABELS[step.field] || step.field}`;
      txt.appendChild(badge);

      if (step.negate) {
        const nb = document.createElement("span");
        nb.className = "badge badge-neg";
        nb.textContent = "非";
        nb.style.marginLeft = "6px";
        txt.appendChild(nb);
      }

      const code = document.createElement("code");
      code.style.marginLeft = "6px";
      code.textContent = `${step.matchMode}: ${step.pattern}`;
      txt.appendChild(code);

      const backBtn = document.createElement("button");
      backBtn.type = "button";
      backBtn.className = "btn-sm";
      backBtn.textContent = "回退到此层之前";
      backBtn.addEventListener("click", () => {
        chain = chain.slice(0, idx);
        selectedCandidate = null;
        currentOffset = 0;
        renderChain();
        updateSaveBox();
        queryCandidates(0);
      });

      row.append(txt, backBtn);
      els.chainBox.appendChild(row);
    });
  }

  function modeListForField(field) {
    return field === "subject" ? SUBJECT_MODES : ADDRESS_MODES;
  }

  function updateSaveBox() {
    const activeChain = selectedCandidate ? chain.concat([selectedCandidate]) : chain;
    if (!activeChain.length) {
      els.saveBox.classList.add("hidden");
      return;
    }
    els.saveBox.classList.remove("hidden");
    const summary = activeChain.map((c, i) => `L${i + 1}[${c.field}${c.negate ? " NOT" : ""}:${c.matchMode}=${c.pattern}]`).join(" → ");
    els.saveSummary.textContent = summary;
  }

  async function queryCandidates(offset, preferredField) {
    if (!sessionId) return;
    showMsg(els.err, "");
    try {
      const data = await apiFetch("/api/suggestions/query", {
        method: "POST",
        headers: { "Content-Type": "application/json" },
        body: JSON.stringify({
          sessionId,
          chain: chain.map((c) => ({ field: c.field, matchMode: c.matchMode, pattern: c.pattern, negate: Boolean(c.negate) })),
          field: preferredField || (chain.length === 0 ? "from" : els.field.value),
          offset: offset || 0,
          limit: 3,
        }),
      });
      renderAllowedFields(data.allowedFields, preferredField || (chain.length === 0 ? "from" : els.field.value));
      currentOffset = data.offset || 0;
      lastTotalCandidates = data.totalCandidates || 0;
      els.levelTitle.textContent = `第 ${data.depth} 层建议（最多 ${MAX_DEPTH} 层）`;
      els.subsetInfo.textContent = `当前子集 ${data.subsetCount} 封 / 共 ${lastTotalCandidates} 种候选（第 ${currentOffset + 1}–${Math.min(currentOffset + (data.candidates || []).length, lastTotalCandidates)} 种）`;
      els.nextBtn.disabled = currentOffset + 3 >= lastTotalCandidates;
      renderCandidates(data.candidates || [], data.depth);
      updateSaveBox();
    } catch (err) {
      showMsg(els.err, err.message);
    }
  }

  function renderCandidates(list, depth) {
    clearChildren(els.candidates);
    if (!list.length) {
      const empty = document.createElement("div");
      empty.className = "empty";
      empty.textContent = "当前条件下未发现更多建议候选；你仍可切换字段或直接保存当前选中链。";
      els.candidates.appendChild(empty);
      return;
    }

    list.forEach((cand) => {
      const card = document.createElement("div");
      card.className = "sug-card";

      const head = document.createElement("div");
      head.className = "sug-card-head";

      const left = document.createElement("div");
      left.className = "head-controls";
      const fBadge = document.createElement("span");
      fBadge.className = "badge";
      fBadge.textContent = FIELD_LABELS[cand.field] || cand.field;
      const cntBadge = document.createElement("span");
      cntBadge.className = "badge badge-ok";
      cntBadge.textContent = `命中 ${cand.count} 封`;
      left.append(fBadge, cntBadge);

      const right = document.createElement("div");
      right.className = "row-actions";

      const modeSel = document.createElement("select");
      modeListForField(cand.field).forEach((m) => {
        const opt = document.createElement("option");
        opt.value = m.value;
        opt.textContent = m.label;
        modeSel.appendChild(opt);
      });
      modeSel.value = cand.matchMode;

      const patInput = document.createElement("input");
      patInput.type = "text";
      patInput.value = cand.pattern;

      const negWrap = document.createElement("label");
      negWrap.className = "inline-check";
      const negCb = document.createElement("input");
      negCb.type = "checkbox";
      negCb.checked = false;
      negWrap.append(negCb, document.createTextNode("取反"));
      if (depth < 2) negWrap.classList.add("hidden");

      const currentEdit = () => ({
        field: cand.field,
        matchMode: modeSel.value,
        pattern: patInput.value.trim(),
        negate: depth >= 2 && negCb.checked,
      });

      const previewList = document.createElement("div");
      previewList.className = "sug-preview-list hidden";

      let previewOpen = false;
      let previewDirty = true;

      const previewBtn = document.createElement("button");
      previewBtn.type = "button";
      previewBtn.className = "btn-sm";
      previewBtn.textContent = "展开预览";
      previewBtn.setAttribute("aria-expanded", "false");

      const markPreviewDirty = () => {
        previewDirty = true;
        if (previewOpen) {
          previewBtn.textContent = "更新预览";
        }
      };
      modeSel.addEventListener("change", markPreviewDirty);
      patInput.addEventListener("input", markPreviewDirty);
      negCb.addEventListener("change", markPreviewDirty);

      previewBtn.addEventListener("click", async () => {
        if (previewOpen && !previewDirty) {
          previewOpen = false;
          previewList.classList.add("hidden");
          previewBtn.textContent = "展开预览";
          previewBtn.setAttribute("aria-expanded", "false");
          return;
        }
        showMsg(els.err, "");
        previewBtn.disabled = true;
        try {
          const prev = await apiFetch("/api/suggestions/preview", {
            method: "POST",
            headers: { "Content-Type": "application/json" },
            body: JSON.stringify({
              sessionId,
              chain: chain.map((c) => ({ field: c.field, matchMode: c.matchMode, pattern: c.pattern, negate: Boolean(c.negate) })),
              candidate: currentEdit(),
              limit: 50,
            }),
          });
          cntBadge.textContent = `命中 ${prev.totalMatched} 封`;
          clearChildren(previewList);
          previewList.classList.remove("hidden");
          previewOpen = true;
          previewDirty = false;
          previewBtn.textContent = "收起预览";
          previewBtn.setAttribute("aria-expanded", "true");
          if (!prev.items || !prev.items.length) {
            const empty = document.createElement("div");
            empty.className = "hint";
            empty.textContent = "无命中邮件";
            previewList.appendChild(empty);
          } else {
            prev.items.forEach((it) => {
              const row = document.createElement("div");
              row.className = "sug-preview-item";
              const meta = document.createElement("div");
              meta.className = "sug-preview-meta";
              meta.textContent = `From: ${(it.from || []).join(", ") || "-"}  |  To: ${(it.to || []).join(", ") || "-"}`;
              const subj = document.createElement("div");
              subj.textContent = it.subject || "(无主题)";
              row.append(meta, subj);
              previewList.appendChild(row);
            });
          }
        } catch (err) {
          showMsg(els.err, err.message);
        } finally {
          previewBtn.disabled = false;
        }
      });

      const selectBtn = document.createElement("button");
      selectBtn.type = "button";
      selectBtn.className = "btn-sm btn-primary";
      selectBtn.textContent = "选中";
      selectBtn.addEventListener("click", () => {
        selectedCandidate = currentEdit();
        els.candidates.querySelectorAll(".sug-card").forEach((c) => c.classList.remove("selected"));
        card.classList.add("selected");
        updateSaveBox();
      });

      right.append(previewBtn, selectBtn);

      if (depth < MAX_DEPTH) {
        const drillBtn = document.createElement("button");
        drillBtn.type = "button";
        drillBtn.className = "btn-sm";
        drillBtn.textContent = "建议下一层";
        drillBtn.addEventListener("click", () => {
          chain.push(currentEdit());
          selectedCandidate = null;
          currentOffset = 0;
          renderChain();
          // Default next field: pick first unused field (to if from used, otherwise subject).
          const usedFrom = chain.some((c) => c.field === "from");
          const usedTo = chain.some((c) => c.field === "to");
          const nextField = !usedFrom ? "from" : (!usedTo ? "to" : "subject");
          updateSaveBox();
          queryCandidates(0, nextField);
        });
        right.appendChild(drillBtn);
      }

      const editRow = document.createElement("div");
      editRow.className = "sug-edit-row";
      editRow.append(modeSel, patInput, negWrap);

      head.append(left, right);
      card.append(head, editRow, previewList);
      els.candidates.appendChild(card);
    });
  }

  function buildNestedRule(steps, name, target) {
    if (!steps.length) return null;
    let leaf = {
      name: name || "",
      enabled: true,
      field: steps[steps.length - 1].field,
      matchMode: steps[steps.length - 1].matchMode,
      pattern: steps[steps.length - 1].pattern,
      negate: steps.length >= 2 && Boolean(steps[steps.length - 1].negate),
      action: "move",
      target,
    };
    for (let i = steps.length - 2; i >= 0; i--) {
      leaf = {
        name: i === 0 ? (name || "") : "",
        enabled: true,
        field: steps[i].field,
        matchMode: steps[i].matchMode,
        pattern: steps[i].pattern,
        negate: i >= 1 && Boolean(steps[i].negate),
        action: "skip",
        children: [leaf],
      };
    }
    return leaf;
  }

  els.toggleBtn.addEventListener("click", () => {
    panelOpen = !panelOpen;
    syncPanel();
    if (panelOpen) syncFolderOptions();
  });

  els.loadBtn.addEventListener("click", async () => {
    showMsg(els.err, "");
    showMsg(els.info, "");
    els.loadBtn.disabled = true;
    try {
      await syncFolderOptions();
      const data = await apiFetch("/api/suggestions/session", {
        method: "POST",
        headers: { "Content-Type": "application/json" },
        body: JSON.stringify({
          sourcePath: els.scope.value || ARCHIVE_ROOT,
          recursive: els.recursive.checked,
          maxEmails: Number(els.max.value),
        }),
      });
      sessionId = data.sessionId;
      chain = [];
      selectedCandidate = null;
      currentOffset = 0;
      els.workspace.classList.remove("hidden");
      els.sessionBadge.textContent = `已采样 ${data.sampledCount} 封${data.truncated ? "（已达上限）" : ""}`;
      els.sessionBadge.className = "badge badge-ok";
      showMsg(els.info, `已从 ${data.sourcePath}${data.recursive ? "（含子文件夹）" : "（仅当前目录）"} 采样 ${data.sampledCount} 封邮件${data.truncated ? "（达到采样上限，可调整上限重采样）" : ""}。`);
      renderChain();
      await queryCandidates(0, "from");
    } catch (err) {
      showMsg(els.err, err.message);
    } finally {
      els.loadBtn.disabled = false;
    }
  });

  els.field.addEventListener("change", () => {
    currentOffset = 0;
    queryCandidates(0, els.field.value);
  });

  els.nextBtn.addEventListener("click", () => {
    if (currentOffset + 3 < lastTotalCandidates) {
      queryCandidates(currentOffset + 3, els.field.value);
    }
  });

  els.resetChainBtn.addEventListener("click", () => {
    chain = [];
    selectedCandidate = null;
    currentOffset = 0;
    renderChain();
    updateSaveBox();
    queryCandidates(0, "from");
  });

  els.saveBtn.addEventListener("click", async () => {
    showMsg(els.err, "");
    const steps = selectedCandidate ? chain.concat([selectedCandidate]) : chain;
    if (!steps.length) {
      showMsg(els.err, "请先选中一个匹配模式");
      return;
    }
    const target = els.saveTarget.value;
    if (!target) {
      showMsg(els.err, "请选择目标文件夹");
      return;
    }
    const rule = buildNestedRule(steps, els.saveName.value.trim(), target);
    els.saveBtn.disabled = true;
    try {
      const saved = await apiFetch("/api/suggestions/save", {
        method: "POST",
        headers: { "Content-Type": "application/json" },
        body: JSON.stringify({ rule }),
      });
      window.dispatchEvent(new CustomEvent("rules-updated", { detail: saved }));
      showMsg(els.info, `已保存为成品规则（目标 ${target}）！你可以在上方「分类规则」面板查看，或继续在本会话中保存更多规则。`);
      els.saveName.value = "";
    } catch (err) {
      showMsg(els.err, err.message);
    } finally {
      els.saveBtn.disabled = false;
    }
  });

  syncPanel();
})();
