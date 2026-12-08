package api

import (
	"fmt"
	"strings"
	"testing"
	"time"
)

// TestParseBulkCodeRequest 锁定 POST /codes/bulk-action 的入参契约：
// 动作只接受 SUSPEND/RESUME/REVOKE/REFUND，id 数量 1-100，reason 只在退款时保留。
func TestParseBulkCodeRequest(t *testing.T) {
	hundred := make([]string, 0, 100)
	for i := 0; i < 100; i++ {
		hundred = append(hundred, fmt.Sprintf("code-%03d", i))
	}
	tests := []struct {
		name        string
		codeIDs     []string
		action      string
		reason      string
		wantIDs     []string
		wantAction  string
		wantReason  string
		wantErrCode string
	}{
		{name: "single code is accepted", codeIDs: []string{"code-a"}, action: "SUSPEND", wantIDs: []string{"code-a"}, wantAction: "SUSPEND"},
		{name: "action is upper-cased and trimmed", codeIDs: []string{"code-a"}, action: "  revoke ", wantIDs: []string{"code-a"}, wantAction: "REVOKE"},
		{name: "hundred ids are accepted", codeIDs: hundred, action: "REVOKE", wantIDs: hundred, wantAction: "REVOKE"},
		{name: "blanks are dropped", codeIDs: []string{" code-a ", "", "   ", "code-b"}, action: "SUSPEND", wantIDs: []string{"code-a", "code-b"}, wantAction: "SUSPEND"},
		{name: "duplicates keep first position", codeIDs: []string{"code-b", "code-a", "code-b"}, action: "SUSPEND", wantIDs: []string{"code-b", "code-a"}, wantAction: "SUSPEND"},
		{name: "refund keeps reason", codeIDs: []string{"code-a"}, action: "REFUND", reason: "  buyer asked  ", wantIDs: []string{"code-a"}, wantAction: "REFUND", wantReason: "buyer asked"},
		{name: "non refund drops reason", codeIDs: []string{"code-a"}, action: "SUSPEND", reason: "duplicate", wantIDs: []string{"code-a"}, wantAction: "SUSPEND"},
		{name: "empty list", codeIDs: nil, action: "SUSPEND", wantErrCode: "invalid_code_ids"},
		{name: "only blanks", codeIDs: []string{"", " "}, action: "SUSPEND", wantErrCode: "invalid_code_ids"},
		{name: "over the limit", codeIDs: append(append([]string{}, hundred...), "code-extra"), action: "SUSPEND", wantErrCode: "invalid_code_ids"},
		{name: "unknown action", codeIDs: []string{"code-a"}, action: "DELETE", wantErrCode: "invalid_action"},
		{name: "empty action", codeIDs: []string{"code-a"}, action: "", wantErrCode: "invalid_action"},
		{name: "reason too long", codeIDs: []string{"code-a"}, action: "REFUND", reason: strings.Repeat("字", 301), wantErrCode: "invalid_reason"},
	}
	for _, test := range tests {
		t.Run(test.name, func(t *testing.T) {
			request, errorCode, message := parseBulkCodeRequest(test.codeIDs, test.action, test.reason)
			if errorCode != test.wantErrCode {
				t.Fatalf("error code = %q (message %q), want %q", errorCode, message, test.wantErrCode)
			}
			if test.wantErrCode != "" {
				if message == "" {
					t.Fatal("rejected request must carry a user-facing message")
				}
				return
			}
			if request.action != test.wantAction {
				t.Fatalf("action = %q, want %q", request.action, test.wantAction)
			}
			if request.reason != test.wantReason {
				t.Fatalf("reason = %q, want %q", request.reason, test.wantReason)
			}
			if len(request.ids) != len(test.wantIDs) {
				t.Fatalf("ids = %v, want %v", request.ids, test.wantIDs)
			}
			for index, want := range test.wantIDs {
				if request.ids[index] != want {
					t.Fatalf("ids = %v, want %v", request.ids, test.wantIDs)
				}
			}
		})
	}
}

// TestPlanCodeAction 锁定单条动作状态机，批量接口复用同一份转移规则，
// 因此这里同时覆盖了 bulk-action 的合法性与冲突错误码。
func TestPlanCodeAction(t *testing.T) {
	tests := []struct {
		action          string
		status          string
		hasEntitlement  bool
		wantAllowed     bool
		wantErrCode     string
		wantCodeStatus  string
		wantEntitlement string
	}{
		{action: "SUSPEND", status: "ASSIGNED", wantAllowed: true, wantCodeStatus: "SUSPENDED", wantEntitlement: "SUSPENDED"},
		{action: "SUSPEND", status: "REDEEMED", hasEntitlement: true, wantAllowed: true, wantCodeStatus: "SUSPENDED", wantEntitlement: "SUSPENDED"},
		{action: "SUSPEND", status: "SUSPENDED", hasEntitlement: true, wantAllowed: true, wantCodeStatus: "SUSPENDED", wantEntitlement: "SUSPENDED"},
		{action: "SUSPEND", status: "REVOKED", wantErrCode: "code_not_changeable"},
		{action: "SUSPEND", status: "REFUNDED", wantErrCode: "code_not_changeable"},
		{action: "SUSPEND", status: "EXPIRED", wantErrCode: "code_not_changeable"},
		{action: "RESUME", status: "SUSPENDED", wantAllowed: true, wantCodeStatus: "ASSIGNED"},
		{action: "RESUME", status: "SUSPENDED", hasEntitlement: true, wantAllowed: true, wantCodeStatus: "REDEEMED", wantEntitlement: "ACTIVE"},
		{action: "RESUME", status: "ASSIGNED", wantErrCode: "code_not_suspended"},
		{action: "RESUME", status: "REDEEMED", hasEntitlement: true, wantErrCode: "code_not_suspended"},
		{action: "REVOKE", status: "ASSIGNED", wantAllowed: true, wantCodeStatus: "REVOKED", wantEntitlement: "REVOKED"},
		{action: "REVOKE", status: "SUSPENDED", hasEntitlement: true, wantAllowed: true, wantCodeStatus: "REVOKED", wantEntitlement: "REVOKED"},
		{action: "REVOKE", status: "REVOKED", wantErrCode: "code_not_changeable"},
		{action: "REVOKE", status: "REFUNDED", wantErrCode: "code_not_changeable"},
		{action: "REFUND", status: "ASSIGNED", wantAllowed: true, wantCodeStatus: "REFUNDED", wantEntitlement: "REVOKED"},
		{action: "REFUND", status: "REDEEMED", hasEntitlement: true, wantAllowed: true, wantCodeStatus: "REFUNDED", wantEntitlement: "REVOKED"},
		{action: "REFUND", status: "SUSPENDED", hasEntitlement: true, wantAllowed: true, wantCodeStatus: "REFUNDED", wantEntitlement: "REVOKED"},
		{action: "REFUND", status: "REFUNDED", wantErrCode: "code_not_refundable"},
		{action: "REFUND", status: "REVOKED", wantErrCode: "code_not_refundable"},
		{action: "REFUND", status: "EXPIRED", wantErrCode: "code_not_refundable"},
		{action: "ARCHIVE", status: "ASSIGNED", wantErrCode: "invalid_action"},
	}
	for _, test := range tests {
		t.Run(test.action+"_"+test.status, func(t *testing.T) {
			plan := planCodeAction(test.action, test.status, test.hasEntitlement)
			if plan.allowed != test.wantAllowed {
				t.Fatalf("allowed = %v, want %v", plan.allowed, test.wantAllowed)
			}
			if plan.errorCode != test.wantErrCode {
				t.Fatalf("error code = %q, want %q", plan.errorCode, test.wantErrCode)
			}
			if test.wantErrCode != "" && plan.message == "" {
				t.Fatal("rejected transition must carry a user-facing message")
			}
			if plan.codeStatus != test.wantCodeStatus {
				t.Fatalf("code status = %q, want %q", plan.codeStatus, test.wantCodeStatus)
			}
			if plan.entitlementStatus != test.wantEntitlement {
				t.Fatalf("entitlement status = %q, want %q", plan.entitlementStatus, test.wantEntitlement)
			}
		})
	}
}

// TestDecideBulkCodeAction 覆盖批量特有的取舍：不产生实际变化的动作、
// 已过期权益的恢复请求都记为跳过而不是整批失败。
func TestDecideBulkCodeAction(t *testing.T) {
	now := time.Date(2026, 12, 1, 12, 0, 0, 0, time.UTC)
	activeEntitlement := &codeEntitlementSnapshot{status: "SUSPENDED", validUntil: now.Add(48 * time.Hour)}
	expiredEntitlement := &codeEntitlementSnapshot{status: "SUSPENDED", validUntil: now.Add(-time.Hour)}
	revokedEntitlement := &codeEntitlementSnapshot{status: "REVOKED", validUntil: now.Add(48 * time.Hour)}
	tests := []struct {
		name        string
		action      string
		status      string
		entitlement *codeEntitlementSnapshot
		wantApply   bool
		wantReason  string
		wantStatus  string
	}{
		{name: "suspend assigned code", action: "SUSPEND", status: "ASSIGNED", wantApply: true, wantStatus: "SUSPENDED"},
		{name: "suspend already suspended code is skipped", action: "SUSPEND", status: "SUSPENDED", entitlement: activeEntitlement, wantReason: "This code already has that status."},
		{name: "suspend refunded code is skipped", action: "SUSPEND", status: "REFUNDED", wantReason: "This code can no longer be suspended."},
		{name: "resume suspended redeemable code", action: "RESUME", status: "SUSPENDED", entitlement: activeEntitlement, wantApply: true, wantStatus: "REDEEMED"},
		{name: "resume unredeemed suspended code", action: "RESUME", status: "SUSPENDED", wantApply: true, wantStatus: "ASSIGNED"},
		{name: "resume with closed delivery window is skipped", action: "RESUME", status: "SUSPENDED", entitlement: expiredEntitlement, wantReason: "This delivery period has ended or the entitlement is not suspended."},
		{name: "resume with revoked entitlement is skipped", action: "RESUME", status: "SUSPENDED", entitlement: revokedEntitlement, wantReason: "This delivery period has ended or the entitlement is not suspended."},
		{name: "resume active code is skipped", action: "RESUME", status: "REDEEMED", entitlement: activeEntitlement, wantReason: "Only a suspended code can be resumed."},
		{name: "revoke redeemed code", action: "REVOKE", status: "REDEEMED", entitlement: activeEntitlement, wantApply: true, wantStatus: "REVOKED"},
		{name: "revoke revoked code is skipped", action: "REVOKE", status: "REVOKED", wantReason: "This code has already been revoked."},
		{name: "refund redeemed code", action: "REFUND", status: "REDEEMED", entitlement: activeEntitlement, wantApply: true, wantStatus: "REFUNDED"},
		{name: "refund refunded code is skipped", action: "REFUND", status: "REFUNDED", wantReason: "This code has already been refunded."},
		{name: "refund expired code is skipped", action: "REFUND", status: "EXPIRED", wantReason: "This code can no longer be refunded."},
	}
	for _, test := range tests {
		t.Run(test.name, func(t *testing.T) {
			decision := decideBulkCodeAction(test.action, test.status, test.entitlement, now)
			if decision.skipReason != test.wantReason {
				t.Fatalf("skip reason = %q, want %q", decision.skipReason, test.wantReason)
			}
			if !test.wantApply {
				if decision.transition.allowed {
					t.Fatal("skipped code must not produce an applicable transition")
				}
				return
			}
			if !decision.transition.allowed {
				t.Fatal("decision should apply the transition")
			}
			if decision.transition.codeStatus != test.wantStatus {
				t.Fatalf("next code status = %q, want %q", decision.transition.codeStatus, test.wantStatus)
			}
		})
	}
}
