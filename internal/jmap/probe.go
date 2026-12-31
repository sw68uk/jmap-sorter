package jmap

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"sort"
	"strings"
)

type DiscoverResult struct {
	BaseURL         string `json:"baseUrl"`
	SessionURL      string `json:"sessionUrl"`
	Reachable       bool   `json:"reachable"`
	RequiresAuth    bool   `json:"requiresAuth"`
	APIURL          string `json:"apiUrl,omitempty"`
	EventSourceURL  string `json:"eventSourceUrl,omitempty"`
	MaxObjectsInGet int    `json:"maxObjectsInGet,omitempty"`
	MaxObjectsInSet int    `json:"maxObjectsInSet,omitempty"`
	Message         string `json:"message"`
}

type PermissionCheck struct {
	Method   string `json:"method"`
	Required bool   `json:"required"`
	Status   string `json:"status"` // pass | fail | warn
	Detail   string `json:"detail"`
}

type AccountProbe struct {
	ID              string            `json:"id"`
	Name            string            `json:"name"`
	IsPersonal      bool              `json:"isPersonal"`
	IsReadOnly      bool              `json:"isReadOnly"`
	ArchiveFound    bool              `json:"archiveFound"`
	ArchiveID       string            `json:"archiveId,omitempty"`
	ArchiveName     string            `json:"archiveName,omitempty"`
	InboxVisible    bool              `json:"inboxVisible"`
	MailboxCount    int               `json:"mailboxCount"`
	HasRequiredPerm bool              `json:"hasRequiredPermissions"`
	Checks          []PermissionCheck `json:"checks"`
}

type VerifyResult struct {
	OK              bool           `json:"ok"`
	SessionURL      string         `json:"sessionUrl"`
	APIURL          string         `json:"apiUrl"`
	EventSourceURL  string         `json:"eventSourceUrl"`
	MaxObjectsInGet int            `json:"maxObjectsInGet"`
	MaxObjectsInSet int            `json:"maxObjectsInSet"`
	ServerMaxBatch  int            `json:"serverMaxBatch"`
	Accounts        []AccountProbe `json:"accounts"`
	Message         string         `json:"message"`
}

// NormalizeSessionCandidates returns candidate JMAP session discovery URLs for a user-provided base or full URL.
func NormalizeSessionCandidates(raw string) (string, []string, error) {
	raw = strings.TrimSpace(raw)
	if raw == "" {
		return "", nil, errors.New("请输入 Stalwart Base URL")
	}
	u, err := url.Parse(raw)
	if err != nil {
		return "", nil, fmt.Errorf("无效的 URL: %w", err)
	}
	if u.Scheme != "http" && u.Scheme != "https" {
		return "", nil, errors.New("URL 必须以 http:// 或 https:// 开头")
	}
	if u.Host == "" {
		return "", nil, errors.New("URL 缺少主机名")
	}

	baseURL := u.Scheme + "://" + u.Host
	cleanPath := strings.TrimRight(u.Path, "/")
	if cleanPath != "" && cleanPath != "/" {
		full := baseURL + cleanPath
		if strings.HasSuffix(cleanPath, "/.well-known/jmap") || strings.HasSuffix(cleanPath, "/jmap/session") {
			return baseURL, []string{full}, nil
		}
		return full, []string{full + "/.well-known/jmap", full}, nil
	}
	return baseURL, []string{baseURL + "/.well-known/jmap", baseURL + "/jmap/session"}, nil
}

// DiscoverPublic probes a Stalwart base URL for its JMAP session endpoint without authentication.
// A 401/403 response is treated as reachable=true, requiresAuth=true so onboarding proceeds to API Key setup.
func DiscoverPublic(ctx context.Context, rawURL string) (DiscoverResult, error) {
	baseURL, candidates, err := NormalizeSessionCandidates(rawURL)
	if err != nil {
		return DiscoverResult{}, err
	}

	client := NewClient(candidates[0], "", AuthOptions{})
	var lastErr error

	for _, cand := range candidates {
		parsedCand, err := ValidateExternalURL(cand)
		if err != nil {
			lastErr = err
			continue
		}
		req, err := http.NewRequestWithContext(ctx, http.MethodGet, parsedCand.String(), nil)
		if err != nil {
			lastErr = err
			continue
		}
		req.Header.Set("Accept", "application/json")
		resp, err := client.httpClient.Do(req)
		if err != nil {
			lastErr = err
			continue
		}
		body, _ := io.ReadAll(io.LimitReader(resp.Body, 1<<20))
		_ = resp.Body.Close()

		if resp.StatusCode == http.StatusUnauthorized || resp.StatusCode == http.StatusForbidden {
			return DiscoverResult{
				BaseURL:      baseURL,
				SessionURL:   cand,
				Reachable:    true,
				RequiresAuth: true,
				Message:      fmt.Sprintf("已发现 JMAP Session 入口（%s），需要填写 API Key 完成认证验证", cand),
			}, nil
		}

		if resp.StatusCode == http.StatusOK {
			var parsed struct {
				APIURL         string `json:"apiUrl"`
				EventSourceURL string `json:"eventSourceUrl"`
				Capabilities   map[string]struct {
					MaxObjectsInGet int `json:"maxObjectsInGet"`
					MaxObjectsInSet int `json:"maxObjectsInSet"`
				} `json:"capabilities"`
			}
			if err := json.Unmarshal(body, &parsed); err == nil && parsed.APIURL != "" {
				cc := parsed.Capabilities[CapCore]
				return DiscoverResult{
					BaseURL:         baseURL,
					SessionURL:      cand,
					Reachable:       true,
					RequiresAuth:    false,
					APIURL:          parsed.APIURL,
					EventSourceURL:  parsed.EventSourceURL,
					MaxObjectsInGet: cc.MaxObjectsInGet,
					MaxObjectsInSet: cc.MaxObjectsInSet,
					Message:         "已自动发现 JMAP Session",
				}, nil
			}
		}

		lastErr = fmt.Errorf("%s 返回 HTTP %d", cand, resp.StatusCode)
	}

	if lastErr == nil {
		lastErr = errors.New("无法访问 JMAP Session 地址")
	}
	return DiscoverResult{}, fmt.Errorf("未发现可用的 JMAP Session：%w", lastErr)
}

// VerifyAPIKeyAndProbeAccounts validates bearer-token access and probes JMAP permissions non-destructively across all session accounts.
func VerifyAPIKeyAndProbeAccounts(ctx context.Context, sessionURL, apiKey string) (VerifyResult, error) {
	if strings.TrimSpace(sessionURL) == "" {
		return VerifyResult{}, errors.New("缺少 JMAP Session URL")
	}
	if strings.TrimSpace(apiKey) == "" {
		return VerifyResult{}, errors.New("请输入 API Key")
	}

	client := NewClient(sessionURL, "", AuthOptions{BearerToken: apiKey})
	sess, err := client.Discover(ctx)
	if err != nil {
		return VerifyResult{}, fmt.Errorf("API Key 验证或 Session 获取失败: %w", err)
	}

	// Sort accounts stably (personal accounts last or alphabetically by name).
	accts := append([]SessionAccount(nil), sess.Accounts...)
	sort.Slice(accts, func(i, j int) bool {
		if accts[i].Name != accts[j].Name {
			return accts[i].Name < accts[j].Name
		}
		return accts[i].ID < accts[j].ID
	})
	if len(accts) == 0 && sess.AccountID != "" {
		accts = []SessionAccount{{ID: sess.AccountID, Name: sess.AccountID, IsPersonal: true}}
	}

	probes := make([]AccountProbe, 0, len(accts))
	anyValid := false
	for _, a := range accts {
		p := probeSingleAccount(ctx, client, a)
		if p.HasRequiredPerm {
			anyValid = true
		}
		probes = append(probes, p)
	}

	msg := "权限验证通过，请选择要管理 Archive 的账号"
	if !anyValid {
		msg = "当前 API Key 在所有可用账号上都缺少必要权限，请按下方提示在 Stalwart 补齐权限后重试"
	}

	return VerifyResult{
		OK:              anyValid,
		SessionURL:      sessionURL,
		APIURL:          sess.APIURL,
		EventSourceURL:  sess.EventSourceURL,
		MaxObjectsInGet: sess.MaxObjectsInGet,
		MaxObjectsInSet: sess.MaxObjectsInSet,
		ServerMaxBatch:  sess.ServerMaxBatch(),
		Accounts:        probes,
		Message:         msg,
	}, nil
}

func probeSingleAccount(ctx context.Context, client *Client, acct SessionAccount) AccountProbe {
	p := AccountProbe{
		ID:         acct.ID,
		Name:       acct.Name,
		IsPersonal: acct.IsPersonal,
		IsReadOnly: acct.IsReadOnly,
	}

	allOK := true
	addCheck := func(method string, required bool, status, detail string) {
		p.Checks = append(p.Checks, PermissionCheck{
			Method:   method,
			Required: required,
			Status:   status,
			Detail:   detail,
		})
		if required && status == "fail" {
			allOK = false
		}
	}

	// 1. Mailbox/get
	mboxes, err := callMailboxGet(ctx, client, acct.ID)
	if err != nil {
		addCheck("Mailbox/get", true, "fail", formatProbeErr("jmapMailboxGet", err))
		p.HasRequiredPerm = false
		return p
	}
	p.MailboxCount = len(mboxes)
	addCheck("Mailbox/get", true, "pass", fmt.Sprintf("可读取目录列表（共 %d 个文件夹）", len(mboxes)))

	for _, mb := range mboxes {
		if strings.EqualFold(mb.Role, "inbox") || strings.EqualFold(mb.Name, "INBOX") {
			p.InboxVisible = true
		}
	}

	var archiveMB Mailbox
	if arch, archErr := FindArchive(mboxes); archErr == nil {
		p.ArchiveFound = true
		p.ArchiveID = arch.ID
		p.ArchiveName = arch.Name
		archiveMB = arch
		if arch.MyRights != nil {
			if !arch.MyRights.MayReadItems {
				addCheck("Archive ACL (mayReadItems)", true, "fail", "对 Archive 缺少读取权限（mayReadItems / l+r）")
			}
			if !arch.MyRights.MayAddItems || !arch.MyRights.MayRemoveItems {
				addCheck("Archive ACL (MOVE)", true, "fail", "对 Archive 缺少移动权限（需 mayAddItems 与 mayRemoveItems）")
			}
			if arch.MyRights.MayCreateChild {
				if !arch.MyRights.MayShare {
					addCheck("Archive ACL (mayCreateChild)", false, "warn", "已授予 mayCreateChild 但无 mayShare；建议关闭此项，改用规则表单内的「+ 新建并共享子目录...」创建")
				} else {
					addCheck("Archive ACL (mayCreateChild)", false, "pass", "允许自动创建 Archive 多级子文件夹")
				}
			} else {
				addCheck("Archive ACL (mayCreateChild)", false, "pass", "未授予 mayCreateChild（推荐：新建规则时可在页面内用原账号临时 API Key 创建并共享子目录）")
			}
		}
	} else {
		addCheck("Archive 根目录", false, "warn", "未在此账号下找到 Archive 目录")
	}

	// 2. Email/query
	queryFilter := map[string]any{}
	if p.ArchiveFound {
		queryFilter["inMailbox"] = p.ArchiveID
	}
	qState, sampleID, err := callProbeEmailQuery(ctx, client, acct.ID, queryFilter)
	if err != nil {
		addCheck("Email/query", true, "fail", formatProbeErr("jmapEmailQuery", err))
	} else {
		addCheck("Email/query", true, "pass", "允许查询邮件 ID")
	}

	// 3. Email/queryChanges (cannotCalculateChanges means method permission IS granted!)
	since := qState
	if since == "" {
		since = "0"
	}
	if err := callProbeEmailQueryChanges(ctx, client, acct.ID, queryFilter, since); err != nil && !errors.Is(err, ErrCannotCalculateChanges) && !errors.Is(err, ErrTooManyChanges) {
		addCheck("Email/queryChanges", true, "fail", formatProbeErr("jmapEmailQueryChanges", err))
	} else {
		addCheck("Email/queryChanges", true, "pass", "允许增量变更查询")
	}

	// 4. Email/get (STRICTLY ["from", "mailboxIds"])
	probeID := sampleID
	if probeID == "" {
		probeID = "__jmap_sorter_probe__"
	}
	if err := callProbeEmailGet(ctx, client, acct.ID, probeID); err != nil {
		addCheck("Email/get", true, "fail", formatProbeErr("jmapEmailGet", err))
	} else {
		addCheck("Email/get", true, "pass", "允许读取发件人与目录归属元数据")
	}

	// 5. Email/set update probe (non-destructive dummy ID — never touches any real email)
	if err := callProbeEmailSetUpdate(ctx, client, acct.ID); err != nil {
		addCheck("Email/set (update)", true, "fail", formatProbeErr("jmapEmailUpdate", err))
	} else {
		addCheck("Email/set (update)", true, "pass", "允许移动邮件（更新 mailboxIds）")
	}

	if archiveMB.ID != "" && archiveMB.MyRights == nil {
		addCheck("Mailbox/set (create)", false, "warn", "无法通过 myRights 预判建目录权限；在受限共享模式下可使用规则表单内的「+ 新建并共享子目录...」创建")
	}

	p.HasRequiredPerm = allOK && p.ArchiveFound
	if !p.ArchiveFound {
		p.HasRequiredPerm = false
	}
	return p
}

func formatProbeErr(permName string, err error) string {
	var me *MethodError
	if errors.As(err, &me) && (me.Type == "forbidden" || me.Type == "unauthorized") {
		return fmt.Sprintf("权限不足，缺少 %s（%s）", permName, me.Type)
	}
	return fmt.Sprintf("检测失败（需要 %s）：%v", permName, err)
}

func callMailboxGet(ctx context.Context, client *Client, accountID string) ([]Mailbox, error) {
	resps, err := client.call(ctx, [][]any{
		{"Mailbox/get", map[string]any{
			"accountId":  accountID,
			"properties": []string{"id", "name", "parentId", "role", "myRights"},
		}, "pm0"},
	})
	if err != nil {
		return nil, err
	}
	if len(resps) != 1 {
		return nil, errors.New("unexpected Mailbox/get response count")
	}
	if resps[0].Name == "error" {
		return nil, decodeMethodError("Mailbox/get", resps[0].Args)
	}
	var parsed struct {
		List []Mailbox `json:"list"`
	}
	if err := json.Unmarshal(resps[0].Args, &parsed); err != nil {
		return nil, err
	}
	return parsed.List, nil
}

func callProbeEmailQuery(ctx context.Context, client *Client, accountID string, filter map[string]any) (string, string, error) {
	resps, err := client.call(ctx, [][]any{
		{"Email/query", map[string]any{
			"accountId": accountID,
			"filter":    filter,
			"limit":     1,
		}, "pq0"},
	})
	if err != nil {
		return "", "", err
	}
	if len(resps) != 1 {
		return "", "", errors.New("unexpected Email/query response count")
	}
	if resps[0].Name == "error" {
		return "", "", decodeMethodError("Email/query", resps[0].Args)
	}
	var parsed struct {
		QueryState string   `json:"queryState"`
		IDs        []string `json:"ids"`
	}
	if err := json.Unmarshal(resps[0].Args, &parsed); err != nil {
		return "", "", err
	}
	var sample string
	if len(parsed.IDs) > 0 {
		sample = parsed.IDs[0]
	}
	return parsed.QueryState, sample, nil
}

func callProbeEmailQueryChanges(ctx context.Context, client *Client, accountID string, filter map[string]any, since string) error {
	resps, err := client.call(ctx, [][]any{
		{"Email/queryChanges", map[string]any{
			"accountId":       accountID,
			"filter":          filter,
			"sinceQueryState": since,
			"maxChanges":      1,
		}, "pqc0"},
	})
	if err != nil {
		return err
	}
	if len(resps) != 1 {
		return errors.New("unexpected Email/queryChanges response count")
	}
	if resps[0].Name == "error" {
		return decodeMethodError("Email/queryChanges", resps[0].Args)
	}
	return nil
}

func callProbeEmailGet(ctx context.Context, client *Client, accountID, id string) error {
	resps, err := client.call(ctx, [][]any{
		{"Email/get", map[string]any{
			"accountId":  accountID,
			"ids":        []string{id},
			"properties": []string{"from", "mailboxIds"},
		}, "pg0"},
	})
	if err != nil {
		return err
	}
	if len(resps) != 1 {
		return errors.New("unexpected Email/get response count")
	}
	if resps[0].Name == "error" {
		return decodeMethodError("Email/get", resps[0].Args)
	}
	return nil
}

func callProbeEmailSetUpdate(ctx context.Context, client *Client, accountID string) error {
	const probeID = "__jmap_sorter_probe__"
	resps, err := client.call(ctx, [][]any{
		{"Email/set", map[string]any{
			"accountId": accountID,
			"update": map[string]any{
				probeID: map[string]any{
					"mailboxIds/__jmap_sorter_probe__": true,
				},
			},
		}, "ps0"},
	})
	if err != nil {
		return err
	}
	if len(resps) != 1 {
		return errors.New("unexpected Email/set response count")
	}
	if resps[0].Name == "error" {
		return decodeMethodError("Email/set", resps[0].Args)
	}
	var parsed struct {
		NotUpdated map[string]struct {
			Type        string `json:"type"`
			Description string `json:"description"`
		} `json:"notUpdated"`
	}
	if err := json.Unmarshal(resps[0].Args, &parsed); err != nil {
		return err
	}
	if nu, ok := parsed.NotUpdated[probeID]; ok && (nu.Type == "forbidden" || nu.Type == "unauthorized") {
		return &MethodError{Method: "Email/set", Type: nu.Type, Description: nu.Description}
	}
	return nil
}
