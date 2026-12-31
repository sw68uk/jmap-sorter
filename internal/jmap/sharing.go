package jmap

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"sort"
	"strings"

	"github.com/sw68uk/jmap-sorter/internal/rules"
)

type CreateSharedResult struct {
	TargetPath        string `json:"targetPath"`
	ShareePrincipalID string `json:"shareePrincipalId"`
	CreatedCount      int    `json:"createdCount"`
	UpdatedShareCount int    `json:"updatedShareCount"`
}

// GetMailboxesWithSharing fetches mailboxes including their shareWith ACL map.
func (c *Client) GetMailboxesWithSharing(ctx context.Context) ([]Mailbox, error) {
	sess, err := c.ensureSession(ctx)
	if err != nil {
		return nil, err
	}

	resps, err := c.callWithUsing(ctx, []string{CapCore, CapMail, CapMailShare}, [][]any{
		{"Mailbox/get", map[string]any{
			"accountId":  sess.AccountID,
			"properties": []string{"id", "name", "parentId", "role", "myRights", "shareWith"},
		}, "m0"},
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
		return nil, fmt.Errorf("decode Mailbox/get: %w", err)
	}
	return parsed.List, nil
}

// GrantShareRights patches only shareWith/<shareePrincipalID> on mailboxID with read/add/remove item rights.
func (c *Client) GrantShareRights(ctx context.Context, mailboxID, shareePrincipalID string) error {
	sess, err := c.ensureSession(ctx)
	if err != nil {
		return err
	}
	if mailboxID == "" || shareePrincipalID == "" {
		return errors.New("mailboxID and shareePrincipalID are required")
	}

	patchKey := "shareWith/" + escapeJSONPointer(shareePrincipalID)
	resps, err := c.callWithUsing(ctx, []string{CapCore, CapMail, CapMailShare}, [][]any{
		{"Mailbox/set", map[string]any{
			"accountId": sess.AccountID,
			"update": map[string]any{
				mailboxID: map[string]any{
					patchKey: map[string]bool{
						"mayReadItems":   true,
						"mayAddItems":    true,
						"mayRemoveItems": true,
					},
				},
			},
		}, "ms0"},
	})
	if err != nil {
		return err
	}
	if len(resps) != 1 {
		return errors.New("unexpected Mailbox/set response count")
	}
	if resps[0].Name == "error" {
		return decodeMethodError("Mailbox/set", resps[0].Args)
	}

	var parsed struct {
		NotUpdated map[string]struct {
			Type        string `json:"type"`
			Description string `json:"description"`
		} `json:"notUpdated"`
	}
	if err := json.Unmarshal(resps[0].Args, &parsed); err != nil {
		return fmt.Errorf("decode Mailbox/set: %w", err)
	}
	if nu, ok := parsed.NotUpdated[mailboxID]; ok {
		return &MethodError{Method: "Mailbox/set", Type: nu.Type, Description: nu.Description}
	}
	return nil
}

// CreateAndShareArchivePath creates any missing segments under the owner's Archive and grants
// the service account read/add/remove rights on every segment in the path without touching other sharees.
func CreateAndShareArchivePath(
	ctx context.Context,
	sessionURL string,
	ownerAPIKey string,
	ownerAccountID string,
	servicePersonalID string,
	targetPath string,
	explicitShareeID string,
) (CreateSharedResult, error) {
	if strings.TrimSpace(ownerAPIKey) == "" {
		return CreateSharedResult{}, errors.New("请填写原账号（Owner）的临时 API Key")
	}
	segs := rules.TargetSegments(targetPath)
	if len(segs) == 0 {
		return CreateSharedResult{}, errors.New("目标子目录不能为空")
	}

	ownerClient := NewClient(sessionURL, ownerAccountID, AuthOptions{BearerToken: strings.TrimSpace(ownerAPIKey)})
	sess, err := ownerClient.Discover(ctx)
	if err != nil {
		return CreateSharedResult{}, fmt.Errorf("原账号 API Key 验证失败: %w", err)
	}
	if ownerAccountID != "" {
		foundAcct := false
		for _, a := range sess.Accounts {
			if a.ID == ownerAccountID {
				foundAcct = true
				break
			}
		}
		if !foundAcct {
			return CreateSharedResult{}, fmt.Errorf("该 API Key 无权访问目标账号 %q，请确认输入的是原主账号的 API Key", ownerAccountID)
		}
	}

	mboxes, err := ownerClient.GetMailboxesWithSharing(ctx)
	if err != nil {
		return CreateSharedResult{}, fmt.Errorf("读取原账号目录列表失败: %w", err)
	}
	archive, err := FindArchive(mboxes)
	if err != nil {
		return CreateSharedResult{}, fmt.Errorf("在原账号下未找到 Archive 根目录: %w", err)
	}

	shareeID, err := resolveShareePrincipal(archive, servicePersonalID, explicitShareeID)
	if err != nil {
		return CreateSharedResult{}, err
	}

	byKey := make(map[string]Mailbox, len(mboxes))
	for _, mb := range mboxes {
		byKey[mb.ParentID+"\x00"+mb.Name] = mb
	}

	res := CreateSharedResult{
		TargetPath:        targetPath,
		ShareePrincipalID: shareeID,
	}
	curParent := archive.ID

	for _, seg := range segs {
		key := curParent + "\x00" + seg
		if existing, ok := byKey[key]; ok {
			curParent = existing.ID
			if !hasSorterShareRights(existing.ShareWith[shareeID]) {
				if err := ownerClient.GrantShareRights(ctx, existing.ID, shareeID); err != nil {
					return res, fmt.Errorf("为已有目录 %q 授予共享权限失败: %w", seg, err)
				}
				res.UpdatedShareCount++
			}
			continue
		}

		created, err := ownerClient.CreateMailbox(ctx, curParent, seg)
		if err != nil {
			return res, fmt.Errorf("创建目录 %q 失败: %w", seg, err)
		}
		res.CreatedCount++
		if err := ownerClient.GrantShareRights(ctx, created.ID, shareeID); err != nil {
			return res, fmt.Errorf("目录 %q 已创建但授权共享失败: %w", seg, err)
		}
		res.UpdatedShareCount++
		curParent = created.ID
		byKey[key] = created
	}

	return res, nil
}

func resolveShareePrincipal(archive Mailbox, servicePersonalID, explicitShareeID string) (string, error) {
	explicitShareeID = strings.TrimSpace(explicitShareeID)
	if explicitShareeID != "" {
		return explicitShareeID, nil
	}
	if servicePersonalID != "" && archive.ShareWith != nil {
		if _, ok := archive.ShareWith[servicePersonalID]; ok {
			return servicePersonalID, nil
		}
	}
	if len(archive.ShareWith) == 1 {
		for k := range archive.ShareWith {
			return k, nil
		}
	}
	if servicePersonalID != "" && len(archive.ShareWith) == 0 {
		return servicePersonalID, nil
	}
	if len(archive.ShareWith) > 1 {
		keys := make([]string, 0, len(archive.ShareWith))
		for k := range archive.ShareWith {
			keys = append(keys, k)
		}
		sort.Strings(keys)
		return "", fmt.Errorf("Archive 共享给了多个 Principal（%s），请在界面中指定目标服务账号 Principal ID", strings.Join(keys, ", "))
	}
	return "", errors.New("无法自动识别服务账号 Principal ID，请先将 Archive 共享给服务账号或填写 Principal ID")
}

func hasSorterShareRights(r *MailboxRights) bool {
	if r == nil {
		return false
	}
	return r.MayReadItems && r.MayAddItems && r.MayRemoveItems
}
