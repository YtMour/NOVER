package maintenance

import (
	"os"
	"path/filepath"
	"sort"
	"strings"
	"testing"
	"time"
)

func TestScanStorageFindsOnlyOldUnreferencedFiles(t *testing.T) {
	root := t.TempDir()
	now := time.Date(2026, 11, 19, 12, 0, 0, 0, time.UTC)
	old := now.Add(-48 * time.Hour)
	fresh := now.Add(-1 * time.Hour)

	writeFile(t, filepath.Join(root, "tenants", "tenant-a", "assets", "old-orphan.blob"), old)
	writeFile(t, filepath.Join(root, "tenants", "tenant-a", "assets", "old-referenced.blob"), old)
	writeFile(t, filepath.Join(root, "tenants", "tenant-a", "assets", "fresh-orphan.blob"), fresh)
	writeFile(t, filepath.Join(root, "tenants", "tenant-b", "product-images", "referenced.png"), old)
	if err := os.MkdirAll(filepath.Join(root, "tenants", "tenant-c", "assets"), 0o750); err != nil {
		t.Fatal(err)
	}

	referenced := map[string]struct{}{
		"tenants/tenant-a/assets/old-referenced.blob":    {},
		"tenants/tenant-b/product-images/referenced.png": {},
	}
	orphans, emptyDirs, err := scanStorage(root, referenced, now, 24*time.Hour)
	if err != nil {
		t.Fatalf("scanStorage() error = %v", err)
	}
	sort.Strings(orphans)
	if len(orphans) != 1 || orphans[0] != "tenants/tenant-a/assets/old-orphan.blob" {
		t.Fatalf("orphans = %v, want [tenants/tenant-a/assets/old-orphan.blob]", orphans)
	}
	foundEmpty := false
	for _, directory := range emptyDirs {
		if directory == "tenants/tenant-c/assets" {
			foundEmpty = true
		}
	}
	if !foundEmpty {
		t.Fatalf("emptyDirs = %v, want tenants/tenant-c/assets", emptyDirs)
	}
}

func TestDeleteOrphansRefusesEscapingPaths(t *testing.T) {
	root := t.TempDir()
	outside := filepath.Join(t.TempDir(), "outside.txt")
	writeFile(t, outside, time.Now().Add(-48*time.Hour))

	if _, err := safeJoin(root, "../outside.txt"); err == nil {
		t.Fatal("safeJoin accepted a traversal path")
	}
	if _, err := safeJoin(root, outside); err == nil {
		t.Fatal("safeJoin accepted an absolute path")
	}
	if _, err := os.Stat(outside); err != nil {
		t.Fatalf("outside file should be untouched: %v", err)
	}
}

func TestDeleteOrphansRemovesListedFiles(t *testing.T) {
	root := t.TempDir()
	writeFile(t, filepath.Join(root, "a.blob"), time.Now().Add(-48*time.Hour))
	writeFile(t, filepath.Join(root, "b.blob"), time.Now().Add(-48*time.Hour))

	if err := deleteOrphans(root, []string{"a.blob"}); err != nil {
		t.Fatalf("deleteOrphans() error = %v", err)
	}
	if _, err := os.Stat(filepath.Join(root, "a.blob")); !os.IsNotExist(err) {
		t.Fatal("a.blob was not deleted")
	}
	if _, err := os.Stat(filepath.Join(root, "b.blob")); err != nil {
		t.Fatal("b.blob should still exist")
	}
}

func TestScanStorageKeepsReferencedSupportAttachments(t *testing.T) {
	root := t.TempDir()
	now := time.Date(2026, 11, 30, 12, 0, 0, 0, time.UTC)
	old := now.Add(-48 * time.Hour)
	fresh := now.Add(-1 * time.Hour)

	referencedKey := "tenants/tenant-a/support/ticket-1/attachment-1"
	writeFile(t, filepath.Join(root, "tenants", "tenant-a", "support", "ticket-1", "attachment-1"), old)
	writeFile(t, filepath.Join(root, "tenants", "tenant-a", "support", "ticket-2", "attachment-2"), old)
	writeFile(t, filepath.Join(root, "tenants", "tenant-a", "support", "ticket-3", "attachment-3"), fresh)

	referenced := map[string]struct{}{referencedKey: {}}
	orphans, _, err := scanStorage(root, referenced, now, minOrphanFileAge)
	if err != nil {
		t.Fatalf("scanStorage() error = %v", err)
	}
	if len(orphans) != 1 || orphans[0] != "tenants/tenant-a/support/ticket-2/attachment-2" {
		t.Fatalf("orphans = %v, want only the unreferenced old attachment", orphans)
	}
	if !isSupportAttachmentKey(orphans[0]) {
		t.Fatalf("isSupportAttachmentKey(%q) = false", orphans[0])
	}
	if isSupportAttachmentKey("tenants/tenant-a/assets/asset-1.blob") {
		t.Fatal("asset keys must not be classified as support attachments")
	}
}

func TestRunStorageCleanupDryRunKeepsOrphanSupportAttachments(t *testing.T) {
	root := t.TempDir()
	now := time.Date(2026, 11, 30, 12, 0, 0, 0, time.UTC)
	oldOrphan := filepath.Join(root, "tenants", "tenant-a", "support", "ticket-2", "attachment-2")
	referenced := filepath.Join(root, "tenants", "tenant-a", "support", "ticket-1", "attachment-1")
	freshOrphan := filepath.Join(root, "tenants", "tenant-a", "support", "ticket-3", "attachment-3")
	writeFile(t, oldOrphan, now.Add(-48*time.Hour))
	writeFile(t, referenced, now.Add(-48*time.Hour))
	writeFile(t, freshOrphan, now.Add(-1*time.Hour))

	summary := Summary{DryRun: true}
	referencedKeys := map[string]struct{}{"tenants/tenant-a/support/ticket-1/attachment-1": {}}
	if err := runStorageCleanup(&summary, referencedKeys, Options{StorageDir: root}, now); err != nil {
		t.Fatalf("runStorageCleanup() error = %v", err)
	}
	if summary.OrphanFiles != 1 || summary.OrphanSupportAttachments != 1 {
		t.Fatalf("summary = %#v, want one orphan support attachment", summary)
	}
	for _, path := range []string{oldOrphan, referenced, freshOrphan} {
		if _, err := os.Stat(path); err != nil {
			t.Fatalf("dry run removed or lost %s: %v", path, err)
		}
	}
}

func TestRunStorageCleanupApplyDeletesOnlyOldOrphans(t *testing.T) {
	root := t.TempDir()
	now := time.Date(2026, 11, 30, 12, 0, 0, 0, time.UTC)
	oldOrphan := filepath.Join(root, "tenants", "tenant-a", "support", "ticket-2", "attachment-2")
	referenced := filepath.Join(root, "tenants", "tenant-a", "support", "ticket-1", "attachment-1")
	freshOrphan := filepath.Join(root, "tenants", "tenant-a", "support", "ticket-3", "attachment-3")
	writeFile(t, oldOrphan, now.Add(-48*time.Hour))
	writeFile(t, referenced, now.Add(-48*time.Hour))
	writeFile(t, freshOrphan, now.Add(-1*time.Hour))

	summary := Summary{}
	referencedKeys := map[string]struct{}{"tenants/tenant-a/support/ticket-1/attachment-1": {}}
	if err := runStorageCleanup(&summary, referencedKeys, Options{StorageDir: root, Apply: true}, now); err != nil {
		t.Fatalf("runStorageCleanup() error = %v", err)
	}
	if summary.OrphanFiles != 1 || summary.OrphanSupportAttachments != 1 {
		t.Fatalf("summary = %#v, want one removed orphan support attachment", summary)
	}
	if _, err := os.Stat(oldOrphan); !os.IsNotExist(err) {
		t.Fatalf("old orphan attachment was not removed: %v", err)
	}
	if _, err := os.Stat(referenced); err != nil {
		t.Fatalf("referenced attachment should be kept: %v", err)
	}
	if _, err := os.Stat(freshOrphan); err != nil {
		t.Fatalf("fresh orphan should be kept by the 24h rule: %v", err)
	}
}

func TestReferencedObjectKeyQueriesIncludeSupportAttachments(t *testing.T) {
	found := false
	for _, query := range referencedObjectKeyQueries {
		if !strings.Contains(query, "FROM assets") && !strings.Contains(query, "FROM product_images") && !strings.Contains(query, "support_ticket_attachments") {
			t.Fatalf("unexpected referenced-key query: %s", query)
		}
		if strings.Contains(query, "support_ticket_attachments") {
			found = true
			if !strings.Contains(query, "storage_key") {
				t.Fatalf("support attachment query must select storage_key: %s", query)
			}
		}
	}
	if !found {
		t.Fatalf("referencedObjectKeyQueries = %v, want a support_ticket_attachments query", referencedObjectKeyQueries)
	}
}

func TestNormalizeKey(t *testing.T) {
	if got := normalizeKey("\\tenants\\tenant-a\\assets\\file.blob"); got != "tenants/tenant-a/assets/file.blob" {
		t.Fatalf("normalizeKey() = %q", got)
	}
}

func writeFile(t *testing.T, path string, modified time.Time) {
	t.Helper()
	if err := os.MkdirAll(filepath.Dir(path), 0o750); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(path, []byte("fixture"), 0o640); err != nil {
		t.Fatal(err)
	}
	if err := os.Chtimes(path, modified, modified); err != nil {
		t.Fatal(err)
	}
}
