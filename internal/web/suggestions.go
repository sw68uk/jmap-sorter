package web

import (
	"errors"
	"net/http"
	"strings"
	"time"

	"github.com/sw68uk/jmap-sorter/internal/rules"
	"github.com/sw68uk/jmap-sorter/internal/sorter"
	"github.com/sw68uk/jmap-sorter/internal/suggest"
)

const defaultSuggestMaxEmails = 5000

func (s *Server) handleSuggestionSession(w http.ResponseWriter, r *http.Request) {
	if !s.isInitialized() {
		writeJSON(w, http.StatusBadRequest, map[string]string{"error": sorter.ErrNotConfigured.Error()})
		return
	}

	var req struct {
		SourcePath string `json:"sourcePath"`
		Recursive  *bool  `json:"recursive"`
		MaxEmails  *int   `json:"maxEmails"`
	}
	if err := decodeJSONBody(r, &req); err != nil {
		writeJSON(w, http.StatusBadRequest, map[string]string{"error": "invalid request body"})
		return
	}

	sourcePath := strings.TrimSpace(req.SourcePath)
	if sourcePath == "" {
		sourcePath = rules.ArchiveRoot
	}
	if sourcePath != rules.ArchiveRoot {
		if _, err := rules.ValidateTarget(sourcePath, nil); err != nil {
			writeJSON(w, http.StatusBadRequest, map[string]string{"error": "invalid suggestion scope: " + err.Error()})
			return
		}
	}

	recursive := true
	if req.Recursive != nil {
		recursive = *req.Recursive
	}

	maxEmails := defaultSuggestMaxEmails
	if req.MaxEmails != nil {
		if *req.MaxEmails < 0 {
			writeJSON(w, http.StatusBadRequest, map[string]string{"error": "maxEmails must be >= 0"})
			return
		}
		maxEmails = *req.MaxEmails
	}

	sampled, truncated, err := s.sorter.SampleEmails(r.Context(), sourcePath, recursive, maxEmails)
	if err != nil {
		writeJSON(w, http.StatusBadGateway, map[string]string{"error": "采样邮件失败: " + err.Error()})
		return
	}

	emails := make([]suggest.Email, len(sampled))
	for i, em := range sampled {
		emails[i] = suggest.Email{
			ID:         em.ID,
			MailboxID:  em.MailboxID,
			SourcePath: em.SourcePath,
			From:       em.From,
			To:         em.To,
			Subject:    em.Subject,
		}
	}

	sid, count, expiresAt := s.suggest.Create(sourcePath, recursive, emails, truncated)
	writeJSON(w, http.StatusOK, map[string]any{
		"sessionId":    sid,
		"sourcePath":   sourcePath,
		"recursive":    recursive,
		"sampledCount": count,
		"truncated":    truncated,
		"maxEmails":    maxEmails,
		"expiresAt":    expiresAt.UTC().Format(time.RFC3339),
	})
}

func (s *Server) handleSuggestionQuery(w http.ResponseWriter, r *http.Request) {
	var req struct {
		SessionID string              `json:"sessionId"`
		Chain     []suggest.Condition `json:"chain"`
		Field     rules.Field         `json:"field"`
		Offset    int                 `json:"offset"`
		Limit     int                 `json:"limit"`
	}
	if err := decodeJSONBody(r, &req); err != nil {
		writeJSON(w, http.StatusBadRequest, map[string]string{"error": "invalid request body"})
		return
	}
	if strings.TrimSpace(req.SessionID) == "" {
		writeJSON(w, http.StatusBadRequest, map[string]string{"error": "sessionId is required"})
		return
	}

	res, err := s.suggest.Query(req.SessionID, req.Chain, req.Field, req.Offset, req.Limit)
	if err != nil {
		status := http.StatusBadRequest
		if errors.Is(err, suggest.ErrSessionNotFound) {
			status = http.StatusNotFound
		}
		writeJSON(w, status, map[string]string{"error": err.Error()})
		return
	}
	writeJSON(w, http.StatusOK, res)
}

func (s *Server) handleSuggestionPreview(w http.ResponseWriter, r *http.Request) {
	var req struct {
		SessionID string              `json:"sessionId"`
		Chain     []suggest.Condition `json:"chain"`
		Candidate suggest.Condition   `json:"candidate"`
		Limit     int                 `json:"limit"`
	}
	if err := decodeJSONBody(r, &req); err != nil {
		writeJSON(w, http.StatusBadRequest, map[string]string{"error": "invalid request body"})
		return
	}
	if strings.TrimSpace(req.SessionID) == "" {
		writeJSON(w, http.StatusBadRequest, map[string]string{"error": "sessionId is required"})
		return
	}
	if req.Limit < 0 || req.Limit > suggest.MaxPreviewLimit {
		writeJSON(w, http.StatusBadRequest, map[string]string{"error": "limit must be between 0 and 200"})
		return
	}

	res, err := s.suggest.Preview(req.SessionID, req.Chain, req.Candidate, req.Limit)
	if err != nil {
		status := http.StatusBadRequest
		if errors.Is(err, suggest.ErrSessionNotFound) {
			status = http.StatusNotFound
		}
		writeJSON(w, status, map[string]string{"error": err.Error()})
		return
	}
	writeJSON(w, http.StatusOK, res)
}

func (s *Server) handleSuggestionSave(w http.ResponseWriter, r *http.Request) {
	if s.sorter.IsMonitoring() {
		writeJSON(w, http.StatusConflict, map[string]string{"error": sorter.ErrMonitorRunning.Error()})
		return
	}

	var req struct {
		Rule rules.Rule `json:"rule"`
	}
	if err := decodeJSONBody(r, &req); err != nil {
		writeJSON(w, http.StatusBadRequest, map[string]string{"error": "invalid request body"})
		return
	}

	normRule, err := rules.NormalizeAndValidate(req.Rule, s.getAllowedTargets())
	if err != nil {
		writeJSON(w, http.StatusBadRequest, map[string]string{"error": err.Error()})
		return
	}

	if s.sorter.MailboxesSynced() {
		writable := s.sorter.WritableFolders()
		if bad := validateWritableRecursive([]rules.Rule{normRule}, writable); bad != "" {
			writeJSON(w, http.StatusBadRequest, map[string]string{
				"error": "目标文件夹 " + bad + " 不存在或缺少 mayAddItems 写入权限，请先创建并共享该目录",
			})
			return
		}
	}

	_, existing, groupOrder := s.store.GetRuleSet()
	next := append(existing, normRule)
	// Validate full tree for duplicate IDs across existing + new rule.
	nextNorm, err := rules.NormalizeAndValidateAll(next, s.getAllowedTargets())
	if err != nil {
		writeJSON(w, http.StatusBadRequest, map[string]string{"error": err.Error()})
		return
	}

	rev, changed, err := s.store.SaveRuleSet(nextNorm, groupOrder)
	if err != nil {
		writeJSON(w, http.StatusInternalServerError, map[string]string{"error": "failed to save rule"})
		return
	}
	if changed {
		s.sorter.NotifyRulesChanged()
	}

	_, _, savedOrder := s.store.GetRuleSet()
	writeJSON(w, http.StatusOK, map[string]any{
		"revision":         rev,
		"changed":          changed,
		"savedRule":        normRule,
		"rules":            nextNorm,
		"groupOrder":       savedOrder,
		"enabledRuleCount": s.sorter.EnabledRuleCount(),
	})
}
