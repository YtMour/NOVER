package api

import "testing"

func TestPermissionMatrixSeparatesTenantAndPlatformRoles(t *testing.T) {
	owner := permissionSet(operatorIdentity{Role: "OWNER", PlatformRole: "PLATFORM_OWNER"})
	if _, ok := owner[permissionProductPublish]; !ok {
		t.Fatal("owner should publish products")
	}
	if _, ok := owner[permissionSettingsManage]; !ok {
		t.Fatal("platform owner should manage settings")
	}
	if _, ok := owner[permissionSupportRead]; !ok {
		t.Fatal("owner should read support tickets")
	}
	if _, ok := owner[permissionSupportManage]; !ok {
		t.Fatal("owner should manage support tickets")
	}

	editor := permissionSet(operatorIdentity{Role: "EDITOR"})
	if _, ok := editor[permissionProductWrite]; !ok {
		t.Fatal("editor should edit product content")
	}
	if _, ok := editor[permissionProductPublish]; ok {
		t.Fatal("editor should not publish products")
	}
	if _, ok := editor[permissionApplicationRead]; ok {
		t.Fatal("tenant editor should not see platform applications")
	}
	if _, ok := editor[permissionSupportRead]; !ok {
		t.Fatal("editor should read support tickets")
	}
	if _, ok := editor[permissionSupportManage]; ok {
		t.Fatal("editor should not reply to or resolve support tickets")
	}

	auditor := permissionSet(operatorIdentity{Role: "ANALYST", PlatformRole: "PLATFORM_AUDITOR"})
	if _, ok := auditor[permissionSettingsRead]; !ok {
		t.Fatal("platform auditor should read settings")
	}
	if _, ok := auditor[permissionSettingsManage]; ok {
		t.Fatal("platform auditor should not manage settings")
	}
	if _, ok := auditor[permissionSupportRead]; !ok {
		t.Fatal("analyst should read support tickets")
	}
	if _, ok := auditor[permissionSupportManage]; ok {
		t.Fatal("analyst should not manage support tickets")
	}

	fulfillment := permissionSet(operatorIdentity{Role: "FULFILLMENT"})
	if _, ok := fulfillment[permissionSupportManage]; !ok {
		t.Fatal("fulfillment should manage support tickets")
	}

	// Platform roles never inherit tenant support permissions on their own.
	platformOnly := permissionSet(operatorIdentity{PlatformRole: "PLATFORM_OWNER"})
	if _, ok := platformOnly[permissionSupportRead]; ok {
		t.Fatal("platform owner should not read tenant support tickets without a tenant role")
	}
	if _, ok := platformOnly[permissionSupportManage]; ok {
		t.Fatal("platform owner should not manage tenant support tickets without a tenant role")
	}
}

func TestPermissionNamesKeepSupportOrder(t *testing.T) {
	names := permissionNames(operatorIdentity{Role: "FULFILLMENT"})
	readIndex, manageIndex := -1, -1
	for index, name := range names {
		switch name {
		case "support.read":
			readIndex = index
		case "support.manage":
			manageIndex = index
		}
	}
	if readIndex < 0 || manageIndex < 0 {
		t.Fatalf("permission names = %#v, want support.read and support.manage", names)
	}
	if readIndex > manageIndex {
		t.Fatalf("support.read must be listed before support.manage: %#v", names)
	}
	// The permissionNames order mirrors permissionSet contents; every entry is
	// unique so the console can rely on it for capability gating.
	seen := make(map[string]struct{}, len(names))
	for _, name := range names {
		if _, ok := seen[name]; ok {
			t.Fatalf("duplicate permission %q in %#v", name, names)
		}
		seen[name] = struct{}{}
	}
}

func TestPendingMembershipHasNoBusinessPermissions(t *testing.T) {
	permissions := permissionSet(operatorIdentity{Role: "OWNER", MembershipStatus: "PENDING"})
	if len(permissions) != 0 {
		t.Fatalf("pending membership permissions = %#v, want empty", permissions)
	}
}

func TestAllowedOriginMatchesExplicitListOnly(t *testing.T) {
	allowed := []string{"https://store.example.com", "https://console.example.com"}
	if !allowedOrigin(allowed, "https://console.example.com") {
		t.Fatal("configured console origin was rejected")
	}
	if allowedOrigin(allowed, "https://sub.console.example.com") {
		t.Fatal("unconfigured subdomain origin was accepted")
	}
}
